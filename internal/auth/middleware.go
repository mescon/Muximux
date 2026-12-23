package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"html"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"

	"golang.org/x/crypto/bcrypt"

	"github.com/mescon/muximux/v3/internal/logging"
)

// ContextKey is a type for context keys
type ContextKey string

const (
	// ContextKeyUser is the context key for the authenticated user
	ContextKeyUser ContextKey = "user"
	// ContextKeySession is the context key for the session
	ContextKeySession ContextKey = "session"
	// ContextKeyClientIP is the context key for the real client IP
	// (resolved from X-Forwarded-For / X-Real-IP when behind a trusted proxy).
	ContextKeyClientIP ContextKey = "client_ip"
	// ContextKeyClientScheme is the context key for the scheme the client
	// used to reach Muximux ("http" or "https"). Derived from r.TLS and,
	// when the request arrived from a trusted proxy, X-Forwarded-Proto.
	ContextKeyClientScheme ContextKey = "client_scheme"
)

// AuthMethod defines the authentication method
type AuthMethod string

const (
	AuthMethodNone        AuthMethod = "none"
	AuthMethodBuiltin     AuthMethod = "builtin"
	AuthMethodForwardAuth AuthMethod = "forward_auth"
	AuthMethodOIDC        AuthMethod = "oidc"
)

// AuthConfig holds authentication configuration
type AuthConfig struct {
	Method         AuthMethod
	TrustedProxies []string
	Headers        ForwardAuthHeaders
	// ForwardAuthAdminGroups names the upstream groups that elevate
	// a forward-auth user to admin. Empty -> the hardcoded default
	// (admin / admins / administrators, all case-insensitive).
	ForwardAuthAdminGroups []string
	BypassRules            []BypassRule
	APIKeyHash             string // bcrypt hash of API key
	BasePath               string // e.g. "/muximux" — prepended to login redirect
	// CloudflareAccess, when non-nil, makes forward auth require and
	// verify Cloudflare Access's Cf-Access-Jwt-Assertion token.
	CloudflareAccess *CloudflareAccessConfig
}

// ForwardAuthHeaders defines the header names for forward auth
type ForwardAuthHeaders struct {
	User   string // Default: Remote-User
	Email  string // Default: Remote-Email
	Groups string // Default: Remote-Groups
	Name   string // Default: Remote-Name
}

// BypassRule defines a rule for bypassing authentication
type BypassRule struct {
	Path          string
	Methods       []string
	RequireAPIKey bool
	AllowedIPs    []string
}

// authSnapshot is a point-in-time copy of config and trusted networks,
// captured once under the lock at the start of each request.
type authSnapshot struct {
	config      AuthConfig
	trustedNets []*net.IPNet
	// cfAccess verifies Cloudflare Access tokens; nil when not configured.
	cfAccess *cfAccessVerifier
}

// Middleware provides authentication middleware
type Middleware struct {
	snap         atomic.Pointer[authSnapshot]
	sessionStore *SessionStore
	userStore    *UserStore

	// onAPIKeyUpgrade, when set, is invoked after a successful API-key
	// verify that used a legacy (bcrypt) stored hash, so the stored hash
	// can be migrated to the fast sha256: form on first use -- closing the
	// unauthenticated bcrypt DoS window without waiting for a manual key
	// rotation. It is wired once at server setup (before serving) and read
	// on the request path; apiKeyUpgrading gates it so a burst of
	// concurrent legacy-key requests triggers at most one in-flight
	// migration rather than one persist per request.
	onAPIKeyUpgrade func(oldHash, newHash string)
	apiKeyUpgrading atomic.Bool

	// appRules holds the per-app auth_bypass rules, already resolved to
	// full /proxy/<slug>/ paths. They live apart from AuthConfig because
	// several places rebuild AuthConfig (auth method changes, setup,
	// restore) and none of them knows about apps; keeping the rules here
	// means none of those rebuilds can drop them.
	appRules atomic.Pointer[[]BypassRule]
}

// SetAppBypassRules replaces the per-app auth_bypass rules. Call it at
// startup and whenever the app list changes. Each rule's Path must
// already be the full request path under the app's /proxy/<slug>/
// prefix; an empty Path would match every request.
func (m *Middleware) SetAppBypassRules(rules []BypassRule) {
	cp := append([]BypassRule(nil), rules...)
	m.appRules.Store(&cp)
}

// SetOnAPIKeyUpgrade wires the opportunistic legacy-hash migration hook.
// Call once during setup, before the middleware serves any request.
func (m *Middleware) SetOnAPIKeyUpgrade(fn func(oldHash, newHash string)) {
	m.onAPIKeyUpgrade = fn
}

// NewMiddleware creates a new auth middleware
func NewMiddleware(config *AuthConfig, sessionStore *SessionStore, userStore *UserStore) *Middleware {
	m := &Middleware{
		sessionStore: sessionStore,
		userStore:    userStore,
	}
	m.snap.Store(&authSnapshot{
		config:      *config,
		trustedNets: parseTrustedProxies(config.TrustedProxies),
		cfAccess:    newCFAccessVerifier(config.CloudflareAccess),
	})
	return m
}

// UpdateConfig replaces the auth configuration and re-parses trusted proxy networks.
func (m *Middleware) UpdateConfig(config *AuthConfig) {
	trustedNets := parseTrustedProxies(config.TrustedProxies)
	m.snap.Store(&authSnapshot{
		config:      *config,
		trustedNets: trustedNets,
		cfAccess:    newCFAccessVerifier(config.CloudflareAccess),
	})
	logging.Info("Auth config updated", "source", "auth", "method", string(config.Method))
}

// parseTrustedProxies converts a list of CIDR strings or IP addresses into
// net.IPNet entries. Invalid entries are logged and skipped so a
// misconfiguration is visible rather than silently widening or narrowing the
// trust boundary.
func parseTrustedProxies(proxies []string) []*net.IPNet {
	var nets []*net.IPNet
	for _, entry := range proxies {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		_, network, err := net.ParseCIDR(trimmed)
		if err != nil {
			ip := net.ParseIP(trimmed)
			if ip == nil {
				logging.Warn("Invalid trusted_proxy entry ignored", "source", "auth", "value", entry)
				continue
			}
			suffix := "/128"
			if ip.To4() != nil {
				suffix = "/32"
			}
			_, network, err = net.ParseCIDR(trimmed + suffix)
			if err != nil {
				logging.Warn("Invalid trusted_proxy entry ignored", "source", "auth", "value", entry, "error", err)
				continue
			}
		}
		if network != nil {
			nets = append(nets, network)
		}
	}
	return nets
}

// snapshot returns the current auth config snapshot (lock-free via atomic.Pointer).
func (m *Middleware) snapshot() *authSnapshot {
	return m.snap.Load()
}

// Config returns a copy of the auth configuration the middleware is
// currently enforcing.
func (m *Middleware) Config() AuthConfig {
	return m.snapshot().config
}

// Method returns the auth method the middleware is currently enforcing.
func (m *Middleware) Method() AuthMethod {
	return m.snapshot().config.Method
}

// ResolveClientIP returns middleware that stores the real client IP and the
// client-facing scheme (http/https) in the request context. It must be
// chained OUTSIDE the logging middleware so that log entries see the
// resolved IP instead of the proxy's address. Downstream code that needs to
// decide cookie Secure flags or build redirects should read the scheme from
// context rather than trusting X-Forwarded-Proto directly.
func (m *Middleware) ResolveClientIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snap := m.snapshot()
		ctx := r.Context()
		ctx = context.WithValue(ctx, ContextKeyClientIP, getClientIP(r, snap))
		ctx = context.WithValue(ctx, ContextKeyClientScheme, getClientScheme(r, snap))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireAuth returns middleware that requires authentication
func (m *Middleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snap := m.snapshot()

		// Check if auth is disabled — inject virtual admin so downstream
		// handlers (e.g. RequireRole) always find a user in context.
		if snap.config.Method == AuthMethodNone {
			virtualAdmin := &User{ID: "admin", Username: "admin", Role: RoleAdmin}
			ctx := context.WithValue(r.Context(), ContextKeyUser, virtualAdmin)
			ctx = logging.SetUser(ctx, virtualAdmin.Username)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// Check bypass rules — still attempt best-effort auth so that
		// bypassed endpoints (e.g. /api/auth/status) can see the user.
		if rule := m.matchedBypassRule(r, snap); rule != nil {
			logging.From(r.Context()).Debug("Auth bypassed", "source", "auth", "path", r.URL.Path)
			user, session := m.authenticateRequest(r, snap)
			// The key just proved the caller to Muximux; it is the
			// instance-wide key, so it must not travel on to a proxied
			// backend, which could replay it against every other path
			// that accepts it. proxy_headers can still set the
			// backend's own X-Api-Key.
			if rule.RequireAPIKey {
				r.Header.Del("X-Api-Key")
			}
			if user != nil {
				ctx := context.WithValue(r.Context(), ContextKeyUser, user)
				ctx = logging.SetUser(ctx, user.Username)
				if session != nil {
					ctx = context.WithValue(ctx, ContextKeySession, session)
					m.sessionStore.Refresh(session.ID)
				}
				next.ServeHTTP(w, r.WithContext(ctx))
			} else {
				next.ServeHTTP(w, r)
			}
			return
		}

		user, session := m.authenticateRequest(r, snap)
		if user == nil {
			logging.From(r.Context()).Debug("Unauthenticated request", "source", "auth", "path", r.URL.Path, "method", r.Method)
			handleUnauthenticated(w, r, snap)
			return
		}

		logging.From(r.Context()).Debug("Authenticated request", "source", "auth", "user", user.Username, "path", r.URL.Path)

		ctx := context.WithValue(r.Context(), ContextKeyUser, user)
		ctx = logging.SetUser(ctx, user.Username)
		if session != nil {
			ctx = context.WithValue(ctx, ContextKeySession, session)
			m.sessionStore.Refresh(session.ID)
		}

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// authenticateRequest attempts to authenticate the request using the snapshotted config.
func (m *Middleware) authenticateRequest(r *http.Request, snap *authSnapshot) (*User, *Session) {
	switch snap.config.Method {
	case AuthMethodBuiltin, AuthMethodOIDC:
		session := m.sessionStore.GetFromRequest(r)
		if session != nil {
			return m.userForSession(session), session
		}
		return nil, nil

	case AuthMethodForwardAuth:
		return authenticateForwardAuth(r, snap), nil

	default:
		return nil, nil
	}
}

// userForSession resolves the user a session acts as, with the role the
// user has now (a local user's role is read from the user store, not
// from the session).
func (m *Middleware) userForSession(session *Session) *User {
	// An OIDC session never resolves to a local account. Its ID is the
	// provider's username claim, so a provider user named like a local
	// user (a kept break-glass "admin", say) would otherwise sign in with
	// that account's role.
	if isOIDCSession(session) {
		return userFromSession(session)
	}
	if user := m.userStore.GetByID(session.UserID); user != nil {
		return user
	}
	// Session-only user, not in the config-based UserStore. Reconstruct
	// from session data.
	return userFromSession(session)
}

// UserForSession returns the user a session acts as, with the role and
// groups the user has now. The gateway gate uses it so that a demoted
// user loses access at once and not when the session expires.
func (m *Middleware) UserForSession(session *Session) *User {
	if session == nil {
		return nil
	}
	return m.userForSession(session)
}

// UserForSessionID returns the user a live session acts as, or nil when
// the session does not exist or has expired. The WebSocket hub uses it
// to re-derive a socket's role at registration.
func (m *Middleware) UserForSessionID(id string) *User {
	session := m.sessionStore.Get(id)
	if session == nil {
		return nil
	}
	return m.userForSession(session)
}

// userFromSession constructs a User from session data. This is used for
// session-only users (OIDC) that aren't persisted to the config-based UserStore.
// isOIDCSession reports whether s was created by an OIDC sign-in. Those
// sessions always record the token issuer; a local password login never
// does.
func isOIDCSession(s *Session) bool {
	iss, _ := s.Data["oidc_iss"].(string)
	return iss != ""
}

func userFromSession(s *Session) *User {
	u := &User{
		ID:       s.UserID,
		Username: s.Username,
		Role:     s.Role,
	}
	if email, ok := s.Data["email"].(string); ok {
		u.Email = email
	}
	if dn, ok := s.Data["display_name"].(string); ok {
		u.DisplayName = dn
	}
	// Groups can come back as either []string (in-memory case before
	// any serialization round-trip) or []interface{} (after JSON or
	// YAML decode); handle both shapes so OIDC's allowed_groups
	// filtering survives a session-store backend change.
	switch g := s.Data["groups"].(type) {
	case []string:
		u.Groups = append([]string(nil), g...)
	case []interface{}:
		out := make([]string, 0, len(g))
		for _, v := range g {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			u.Groups = out
		}
	}
	return u
}

// RequireRole returns middleware that requires a specific role
func (m *Middleware) RequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := GetUserFromContext(r.Context())
			if user == nil {
				logging.From(r.Context()).Warn("Access denied: no user in context", "source", "auth", "path", r.URL.Path)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}

			for _, role := range roles {
				if user.Role == role {
					next.ServeHTTP(w, r)
					return
				}
			}

			logging.From(r.Context()).Warn("Access denied: insufficient role", "source", "auth", "user", user.Username, "role", user.Role, "path", r.URL.Path)
			http.Error(w, "Forbidden", http.StatusForbidden)
		})
	}
}

func (m *Middleware) shouldBypass(r *http.Request, snap *authSnapshot) bool {
	return m.matchedBypassRule(r, snap) != nil
}

// matchedBypassRule returns the first built-in or per-app rule the
// request satisfies, or nil.
func (m *Middleware) matchedBypassRule(r *http.Request, snap *authSnapshot) *BypassRule {
	for i := range snap.config.BypassRules {
		if m.matchBypassRule(r, snap.config.BypassRules[i], snap) {
			return &snap.config.BypassRules[i]
		}
	}
	if rules := m.appRules.Load(); rules != nil {
		for i := range *rules {
			if m.matchBypassRule(r, (*rules)[i], snap) {
				return &(*rules)[i]
			}
		}
	}
	return nil
}

func (m *Middleware) matchBypassRule(r *http.Request, rule BypassRule, snap *authSnapshot) bool {
	// matchAPIKey is evaluated last because it carries a side effect (the
	// opportunistic legacy-hash migration). Gating it behind the pure
	// path/method/IP checks means the migration only fires for a request
	// that actually clears the whole rule -- not for a correct key
	// presented from a disallowed IP.
	return matchPath(r.URL.Path, rule) &&
		matchMethod(r.Method, rule) &&
		matchAllowedIPs(r, rule, snap) &&
		m.matchAPIKey(r, rule, snap)
}

func matchPath(requestPath string, rule BypassRule) bool {
	if rule.Path == "" {
		return true
	}
	if strings.HasSuffix(rule.Path, "*") {
		prefix := strings.TrimSuffix(rule.Path, "*")
		return strings.HasPrefix(requestPath, prefix)
	}
	return requestPath == rule.Path
}

func matchMethod(method string, rule BypassRule) bool {
	if len(rule.Methods) == 0 {
		return true
	}
	for _, m := range rule.Methods {
		if strings.EqualFold(method, m) {
			return true
		}
	}
	return false
}

// apiKeyHashPrefix marks the fast SHA-256 storage form of an API key.
const apiKeyHashPrefix = "sha256:"

// HashAPIKey returns the stored form of an API key. API keys are
// high-entropy random tokens (not human passwords), so a plain SHA-256 is
// as brute-force-resistant as bcrypt -- the key space is 2^256 -- without
// bcrypt's per-verify CPU cost. That cost was an unauthenticated CPU-
// amplification (DoS) vector on the API-key bypass path, since the compare
// runs before authentication on every request bearing an X-Api-Key.
func HashAPIKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return apiKeyHashPrefix + hex.EncodeToString(sum[:])
}

// VerifyAPIKey checks a presented key against the stored hash in constant
// time. It accepts the new sha256: form (fast) and a legacy bcrypt hash
// (backward compatible; slow).
//
// The legacy bool reports whether the match used the bcrypt path.
// matchAPIKey consumes it to opportunistically migrate a legacy bcrypt hash
// to the sha256: form on the first successful verify (via onAPIKeyUpgrade),
// so an existing install closes the unauthenticated bcrypt DoS window
// without waiting for a manual key rotation.
func VerifyAPIKey(provided, stored string) (ok bool, legacy bool) {
	if provided == "" || stored == "" {
		return false, false
	}
	if rest, isSHA := strings.CutPrefix(stored, apiKeyHashPrefix); isSHA {
		want, err := hex.DecodeString(rest)
		if err != nil {
			return false, false
		}
		got := sha256.Sum256([]byte(provided))
		return subtle.ConstantTimeCompare(got[:], want) == 1, false
	}
	// Legacy bcrypt hash.
	return bcrypt.CompareHashAndPassword([]byte(stored), []byte(provided)) == nil, true
}

func (m *Middleware) matchAPIKey(r *http.Request, rule BypassRule, snap *authSnapshot) bool {
	if !rule.RequireAPIKey {
		return true
	}
	provided := r.Header.Get("X-Api-Key")
	if provided == "" || snap.config.APIKeyHash == "" {
		return false
	}
	ok, legacy := VerifyAPIKey(provided, snap.config.APIKeyHash)
	if !ok {
		logging.From(r.Context()).Warn("API key authentication failed", "source", "audit", "path", r.URL.Path)
		return false
	}
	// Opportunistically migrate a legacy bcrypt hash to the fast sha256:
	// form on first successful use. The verify above proved `provided` is
	// the correct key, so sha256(provided) is a valid replacement. Pass
	// the old hash too so the persist can compare-and-swap and skip if the
	// stored hash changed (e.g. a concurrent rotation) since this verify.
	// Fire at most one migration at a time; the disk write runs off the
	// request goroutine so it never adds latency to the auth path.
	if legacy && m.onAPIKeyUpgrade != nil && m.apiKeyUpgrading.CompareAndSwap(false, true) {
		oldHash := snap.config.APIKeyHash
		newHash := HashAPIKey(provided)
		go func() {
			defer m.apiKeyUpgrading.Store(false)
			// net/http only recovers panics on its own serving
			// goroutines; a panic here would crash the process. Contain
			// it -- a failed migration must never take the server down.
			defer func() {
				if rec := recover(); rec != nil {
					logging.Error("API key auto-upgrade hook panicked", "source", "audit", "panic", rec)
				}
			}()
			m.onAPIKeyUpgrade(oldHash, newHash)
		}()
	}
	return true
}

func matchAllowedIPs(r *http.Request, rule BypassRule, snap *authSnapshot) bool {
	if len(rule.AllowedIPs) == 0 {
		return true
	}
	clientIP := getClientIP(r, snap)
	for _, allowed := range rule.AllowedIPs {
		if clientIP == allowed {
			return true
		}
		_, network, err := net.ParseCIDR(allowed)
		if err == nil && network.Contains(net.ParseIP(clientIP)) {
			return true
		}
	}
	return false
}

// forwardAuthRole returns RoleAdmin when one of groups is an admin group.
// Custom admin groups win over the default; an empty list keeps the old
// hardcoded set so existing deployments don't suddenly demote everyone.
// The compare is case-insensitive to match OIDC: Authelia, Authentik and
// others keep the operator's casing ("Admins", "ADMIN"), and a silently
// case-sensitive check was a common misconfiguration trap (findings.md M2).
func forwardAuthRole(groups, adminGroups []string) string {
	if len(adminGroups) == 0 {
		adminGroups = []string{"admin", "admins", "administrators"}
	}
	for _, g := range groups {
		for _, ag := range adminGroups {
			if strings.EqualFold(g, ag) {
				return RoleAdmin
			}
		}
	}
	return RoleUser
}

func authenticateForwardAuth(r *http.Request, snap *authSnapshot) *User {
	if !isFromTrustedProxy(r, snap) {
		logging.From(r.Context()).Warn("Forward auth request not from trusted proxy", "source", "auth", "client_ip", getClientIP(r, snap))
		return nil
	}

	userHeader := headerWithDefault(snap.config.Headers.User, "Remote-User")
	emailHeader := headerWithDefault(snap.config.Headers.Email, "Remote-Email")
	nameHeader := headerWithDefault(snap.config.Headers.Name, "Remote-Name")
	groupsHeader := headerWithDefault(snap.config.Headers.Groups, "Remote-Groups")

	username := r.Header.Get(userHeader)
	email := r.Header.Get(emailHeader)
	displayName := r.Header.Get(nameHeader)

	groups := r.Header.Get(groupsHeader)
	groupList := splitGroupsHeader(groups)

	// With Cloudflare Access verification on, the whole identity comes
	// from the signed token, never from a header a client could set:
	// Cloudflare passes request headers through, so a groups or name
	// header could otherwise grant admin or spoof a name.
	if snap.cfAccess != nil {
		id, err := snap.cfAccess.verify(r.Context(), r.Header.Get(cfAccessJWTHeader))
		if err != nil {
			logging.From(r.Context()).Warn("Cloudflare Access token rejected", "source", "auth", "error", err.Error(), "client_ip", getClientIP(r, snap))
			return nil
		}
		username, email, groupList = id.Email, id.Email, id.Groups
		displayName = id.Name
		if displayName == "" {
			displayName = id.Email
		}
	}
	if username == "" {
		return nil
	}

	role := forwardAuthRole(groupList, snap.config.ForwardAuthAdminGroups)

	return &User{
		ID:          username,
		Username:    username,
		Email:       email,
		DisplayName: displayName,
		Role:        role,
		Groups:      groupList,
	}
}

// splitGroupsHeader trims and splits a Remote-Groups header value
// (comma-separated) into a slice. Empty entries are dropped so the
// resulting slice contains only meaningful group names.
func splitGroupsHeader(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isFromTrustedProxy(r *http.Request, snap *authSnapshot) bool {
	if len(snap.trustedNets) == 0 {
		logging.From(r.Context()).Warn("Forward auth enabled but no trusted_proxies configured; rejecting request", "source", "auth")
		return false
	}
	return ipIsTrusted(getDirectIP(r), snap)
}

// ipIsTrusted reports whether the given IP string falls within any of the
// configured trusted-proxy networks. Used both for direct-hop checks and for
// walking the X-Forwarded-For chain.
func ipIsTrusted(ipStr string, snap *authSnapshot) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	for _, network := range snap.trustedNets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func getDirectIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// GetClientIP returns the real client IP for the given request,
// respecting X-Forwarded-For / X-Real-IP when the request arrives
// from a trusted proxy.
func (m *Middleware) GetClientIP(r *http.Request) string {
	return getClientIP(r, m.snapshot())
}

// getClientIP resolves the real client IP by walking X-Forwarded-For from
// right to left, skipping hops that are themselves trusted proxies. The
// first untrusted hop is the real client. This prevents an attacker from
// forging their own IP by prepending values to X-Forwarded-For; the leftmost
// (attacker-controlled) entry is only returned when every upstream hop is
// inside the configured trusted_proxies set, which is the expected layout.
func getClientIP(r *http.Request, snap *authSnapshot) string {
	direct := getDirectIP(r)
	if !ipIsTrusted(direct, snap) {
		return direct
	}

	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := strings.TrimSpace(parts[i])
			if ip == "" {
				continue
			}
			if !ipIsTrusted(ip, snap) {
				return ip
			}
		}
		// Every XFF hop is a trusted proxy; the leftmost hop is the
		// closest thing we have to the originator.
		for _, part := range parts {
			if ip := strings.TrimSpace(part); ip != "" {
				return ip
			}
		}
	}

	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}

	return direct
}

// getClientScheme returns "https" if the client reached Muximux over TLS,
// either directly or via a trusted proxy that reported it with
// X-Forwarded-Proto. Returns "http" otherwise. An X-Forwarded-Proto header
// from an untrusted direct caller is ignored.
func getClientScheme(r *http.Request, snap *authSnapshot) string {
	if r.TLS != nil {
		return "https"
	}
	if ipIsTrusted(getDirectIP(r), snap) {
		if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
			if strings.EqualFold(xfp, "https") {
				return "https"
			}
			return "http"
		}
	}
	return "http"
}

// ClientSchemeFromContext returns the scheme the client used to reach
// Muximux ("http" or "https") as resolved by ResolveClientIP middleware.
// Returns an empty string when the middleware has not run.
func ClientSchemeFromContext(ctx context.Context) string {
	scheme, _ := ctx.Value(ContextKeyClientScheme).(string)
	return scheme
}

func handleUnauthenticated(w http.ResponseWriter, r *http.Request, snap *authSnapshot) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if isFrameNavigation(r) {
		writeSessionEndedFrame(w, snap.config.BasePath)
		return
	}

	http.Redirect(w, r, snap.config.BasePath+"/login", http.StatusFound)
}

// isFrameNavigation reports whether r loads a document into an iframe
// (an embedded app's page, typically under /proxy/<slug>/). Browsers set
// Sec-Fetch-Dest on every request; older ones that do not fall back to
// the redirect.
func isFrameNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "iframe", "frame":
		return true
	}
	return false
}

// sessionEndedScript tells the dashboard (the frame's parent, which is
// on this same origin) that the session is gone, so it can sign in
// again in the top-level window. The target origin keeps the message
// from reaching a parent on any other origin.
const sessionEndedScript = `try{window.parent.postMessage({type:"muximux:auth-required"},location.origin)}catch(e){}`

// sessionEndedScriptCSP is the script's CSP hash source.
var sessionEndedScriptCSP = func() string {
	sum := sha256.Sum256([]byte(sessionEndedScript))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

// writeSessionEndedFrame answers a frame navigation that has no valid
// session. Redirecting to /login would load the login page (and with
// auto_redirect the identity provider) inside the app's frame, where
// passkeys and many providers do not work. This page instead asks the
// dashboard to sign in again at the top level, and offers a link for
// the case where the frame is not inside the dashboard.
func writeSessionEndedFrame(w http.ResponseWriter, basePath string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src "+sessionEndedScriptCSP+"; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
	w.WriteHeader(http.StatusUnauthorized)
	home := html.EscapeString(basePath + "/")
	_, _ = io.WriteString(w, `<!doctype html><html><head><meta charset="utf-8"><title>Session ended</title>`+
		`<meta name="viewport" content="width=device-width, initial-scale=1">`+
		`<style>body{font:15px/1.5 system-ui,sans-serif;margin:0;display:flex;align-items:center;justify-content:center;min-height:100vh;color:#888;background:transparent}a{color:inherit}</style>`+
		`</head><body><p>Your Muximux session has ended. <a href="`+home+`" target="_top">Sign in again</a></p>`+
		`<script>`+sessionEndedScript+`</script></body></html>`)
}

// GetUserFromContext extracts the user from request context
func GetUserFromContext(ctx context.Context) *User {
	user, _ := ctx.Value(ContextKeyUser).(*User)
	return user
}

// WithUserContext returns a copy of ctx carrying the given user under
// ContextKeyUser. It mirrors what the auth middleware does when it
// resolves a request's user, exposed so handlers and tests can build a
// request context without going through the full middleware chain.
func WithUserContext(ctx context.Context, user *User) context.Context {
	return context.WithValue(ctx, ContextKeyUser, user)
}

// GetSessionFromContext extracts the session from request context
func GetSessionFromContext(ctx context.Context) *Session {
	session, _ := ctx.Value(ContextKeySession).(*Session)
	return session
}

func headerWithDefault(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
