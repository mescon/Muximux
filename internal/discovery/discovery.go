package discovery

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mescon/muximux/v3/internal/config"
	"github.com/mescon/muximux/v3/internal/logging"
)

// Service is the entry point used by HTTP handlers and the (later)
// refresh poller. It owns the docker client, caches capability
// results to keep the /status endpoint cheap, and tracks the
// last-divergence state for the Settings banner.
//
// Service is constructed once per Server lifecycle and shared by the
// poller, the lifecycle handlers, and the status handler. When discovery
// config changes at runtime, Reconfigure rebuilds it IN PLACE (new client
// transport, reset caches) under s.mu, so the single shared pointer
// reflects the change everywhere without re-wiring each holder.
type Service struct {
	// reconfigureMu serializes Reconfigure calls end to end (including
	// the post-swap socket probe) so two concurrent config updates can't
	// interleave and leave socketWritable reflecting a client that is no
	// longer current. Distinct from mu: readers take mu (fast), never
	// this, so a slow probe under reconfigureMu doesn't block them.
	reconfigureMu sync.Mutex

	mu     sync.RWMutex
	cfg    config.DiscoveryDockerConfig
	client *Client // nil when discovery is disabled or NewClient failed
	// cfgGen increments on every Reconfigure. Long-running probes
	// (refreshStatus/Scan self-detect) capture it before their I/O and
	// discard their cache write-back if it changed underneath them, so a
	// probe against a now-replaced daemon can't stamp stale self-detect
	// onto the live Service.
	cfgGen uint64

	// swarmDegraded is the Swarm services condition last logged: "",
	// noteSwarmWorker or noteSwarmForbidden. It guards the WARN so a
	// worker node does not log on every scan and tick.
	swarmDegraded string

	// Capability cache. statusCacheTTL is short (30s) because the
	// /status endpoint is hit on every Settings page load and the
	// daemon ping is cheap but we still want to avoid hammering it.
	statusCache    StatusResult
	statusCachedAt time.Time

	// Self-detect cache. The container we're running in doesn't
	// change at runtime, so cache forever (until Service is rebuilt).
	selfInfo    *SelfInfo
	selfErr     error
	selfChecked bool

	// Refresh-state telemetry. Populated by the poller via
	// RecordRefreshTick / RecordDivergence. In-memory only - resets
	// on restart. The durable record of a divergence is the audit log
	// line emitted by the poller, captured in data/muximux.log.
	refreshMu            sync.Mutex
	divergences          int
	lastDivergenceAt     time.Time
	recoveredAt          time.Time
	lastRefreshSuccessAt time.Time

	// LastSeenAt tracks when each docker_key was last successfully
	// resolved against the daemon. Used to render "last refresh"
	// timestamps in the Currently-tracked panel. Keyed on docker key
	// (e.g. "label:sonarr-prod"). DELETE /track/{key} clears the
	// matching entry to keep the map bounded as operators track
	// and detach over time.
	lastSeenAt sync.Map // map[string]time.Time

	// missingSince records, per tracking key, when the poller first failed
	// to find its container. It dedupes the "not found" WARN to one line
	// per outage and is cleared on recovery, detach and prune.
	missingSince sync.Map // map[string]time.Time

	// dockerState is the poller-managed snapshot of every tracked
	// app's container state. Replaced wholesale by the poller each
	// tick; individual entries are updated by the lifecycle handlers
	// after a successful Start/Stop/Restart. Reads are RLocked behind
	// dockerStateMu.
	dockerStateMu sync.RWMutex
	dockerState   dockerStateCache

	// dockerStateSeq is a monotonic counter bumped on every manual
	// (lifecycle-handler) write to dockerState, and manualSeq records the
	// counter value at each app's last manual write. The poller captures
	// the counter when it snapshots the cache and hands it back at commit
	// time so its wholesale map replacement does not clobber a lifecycle
	// write that landed mid-tick (the write exists precisely to show fresh
	// post-action state before the next poll). Guarded by dockerStateMu.
	dockerStateSeq       uint64
	dockerStateManualSeq map[string]uint64

	// socketWritable is set by the capability probe at construction and
	// re-probed on every Reconfigure (reset to false first, so lifecycle
	// fails closed until the new probe succeeds). The lifecycle handlers
	// return 503 when this is false; the Settings tab surfaces "socket is
	// read-only" as a status line.
	socketWritable bool
}

const statusCacheTTL = 30 * time.Second

// StatusResult is the body returned by GET /api/discovery/docker/status.
//
// The four-state UI gating ladder reads:
//
//	Configured == false                                                -> CTA mode ("Set up Docker discovery")
//	Configured && !Reachable                                           -> disabled with tooltip
//	Configured &&  Reachable && !StrategyOK                            -> disabled with tooltip
//	Configured &&  Reachable &&  StrategyOK                            -> active
//
// All boolean fields default to false; the JSON omitempty pattern is
// avoided so the frontend can rely on field presence.
type StatusResult struct {
	Configured bool                   `json:"configured"`                   // discovery.docker.enabled
	Reachable  bool                   `json:"reachable"`                    // last Ping succeeded
	StrategyOK bool                   `json:"strategy_ok"`                  // selfDetect succeeded for network strategies
	Endpoint   string                 `json:"endpoint,omitempty"`           // configured endpoint string
	APIVersion string                 `json:"api_version,omitempty"`        // from /version
	Strategy   config.NetworkStrategy `json:"strategy,omitempty"`           // configured network strategy
	SelfDetect string                 `json:"self_detect_method,omitempty"` // see SelfDetectMethod
	LastError  string                 `json:"last_error,omitempty"`         // human-readable cause when !Reachable

	// Refresh state surfaced for the Settings banner.
	Divergences          int    `json:"refresh_divergences,omitempty"`
	LastDivergenceAt     string `json:"last_divergence_at,omitempty"`
	RecoveredAt          string `json:"recovered_at,omitempty"`
	LastRefreshSuccessAt string `json:"last_refresh_at,omitempty"`

	// TLS hygiene warning (non-blocking). Surfaces e.g.
	// "client_key permissions are world-readable; chmod 600 recommended".
	TLSWarning string `json:"tls_warning,omitempty"`

	// Lifecycle gating surfaced for the Settings panel + Splash:
	//   socket_writable = result of the boot-time probe
	//   lifecycle_enabled = mirror of config.Discovery.Docker.LifecycleEnabled
	// Both are needed because the UI gating is the AND of the two.
	SocketWritable   bool `json:"socket_writable"`
	LifecycleEnabled bool `json:"lifecycle_enabled"`
}

// NewService constructs a Service from a discovery config. Always
// returns a non-nil *Service - even when the config is invalid or
// disabled - so callers don't need nil checks at every call site.
// When the client cannot be built, the error is captured in
// statusCache.LastError and surfaced via Status().
func NewService(cfg *config.DiscoveryDockerConfig) *Service {
	s := &Service{}
	if cfg != nil {
		s.Reconfigure(cfg)
	}
	return s
}

// Reconfigure rebuilds the service in place from a new discovery config.
// The single *Service is shared by the poller, the lifecycle handlers,
// and the status handler, so mutating in place -- rather than allocating
// a fresh Service and swapping only one holder's pointer -- makes a
// runtime config change (enable/disable discovery, or point at a
// different daemon) take effect everywhere without a restart.
//
// Safe to call concurrently with readers: the cfg/client swap happens
// under s.mu (readers take currentClient() / Scan() under the same
// lock), and the socket probe runs after the lock is released so no I/O
// is done while holding it.
func (s *Service) Reconfigure(cfg *config.DiscoveryDockerConfig) {
	// Serialize whole reconfigures so the final socketWritable probe
	// belongs to the final client (fixes a fail-open window under
	// concurrent admin config edits).
	s.reconfigureMu.Lock()
	defer s.reconfigureMu.Unlock()

	s.mu.Lock()
	s.cfgGen++
	s.cfg = *cfg
	s.client = nil
	// A different endpoint means a different (or no) "self" container and
	// a stale status; force both to re-resolve.
	s.selfChecked = false
	s.selfInfo = nil
	s.selfErr = nil
	// A new endpoint may be a manager; let the next degraded read log again.
	s.swarmDegraded = ""
	s.statusCache = StatusResult{}
	s.statusCachedAt = time.Time{}
	if cfg.Enabled && cfg.Endpoint != "" {
		if client, err := NewClient(cfg); err == nil {
			s.client = client
		} else {
			s.statusCache = StatusResult{
				Configured: true,
				Endpoint:   cfg.Endpoint,
				Strategy:   cfg.NetworkStrategy,
				LastError:  err.Error(),
			}
			s.statusCachedAt = time.Now()
		}
	}
	hasClient := s.client != nil
	s.mu.Unlock()

	// socketWritable lives under dockerStateMu; fail closed until the
	// probe re-runs against the new client.
	s.dockerStateMu.Lock()
	s.socketWritable = false
	s.dockerStateMu.Unlock()

	if hasClient {
		// Best-effort probe with a short timeout so a slow socket doesn't
		// block the caller. The lifecycle flag stays false until it
		// succeeds.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.ProbeSocket(ctx)
		cancel()
	}
}

// currentClient returns the active docker client under the read lock so a
// concurrent Reconfigure can swap it without racing readers. nil when
// discovery is disabled or the client failed to build.
func (s *Service) currentClient() *Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.client
}

// snapshotCfg returns a copy of the current discovery config under the
// read lock. Callers use the returned value for the duration of a call so
// a concurrent Reconfigure can't tear a multi-field read. The struct is
// copied by value; its slice fields are only ever replaced wholesale (by
// Reconfigure), never mutated in place, so the shallow copy is safe.
func (s *Service) snapshotCfg() config.DiscoveryDockerConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Status returns the cached capability state, refreshing the cache
// from the daemon if it's stale. Cheap to call repeatedly.
func (s *Service) Status(ctx context.Context) StatusResult {
	r := s.status(ctx)
	// Stamp the lifecycle-gating fields on every return path so the
	// Settings panel + Splash can rely on their presence regardless of
	// reachability. socketWritable comes from the boot-time probe;
	// lifecycle_enabled mirrors config.
	r.SocketWritable = s.SocketWritable()
	r.LifecycleEnabled = s.snapshotCfg().LifecycleEnabled
	return r
}

// status computes the capability state, refreshing the cache from the
// daemon if it's stale. The lifecycle-gating fields are layered on by
// the exported Status wrapper.
func (s *Service) status(ctx context.Context) StatusResult {
	s.mu.RLock()
	cfg := s.cfg
	cached := s.statusCache
	cachedAt := s.statusCachedAt
	clientPresent := s.client != nil
	s.mu.RUnlock()

	if !cfg.Enabled {
		// Disabled - no client, no probe.
		return StatusResult{
			Configured: false,
			Endpoint:   cfg.Endpoint,
			Strategy:   cfg.NetworkStrategy,
		}
	}
	// Cache covers the expensive probes (ping, version, self-detect).
	// A missing client means NewService failed to build one; the cache
	// then holds the error to surface.
	r := cached
	if clientPresent && (time.Since(cachedAt) >= statusCacheTTL || cached.Endpoint == "") {
		r = s.refreshStatus(ctx)
	}
	// Divergence + refresh-success timestamps are cheap to read; stamp
	// them on every path so the banner transitions promptly inside the
	// cache window and stays up while the daemon is unreachable.
	s.fillRefreshTelemetry(&r)
	return r
}

// fillRefreshTelemetry stamps the live divergence + refresh-success
// fields onto the given StatusResult.
func (s *Service) fillRefreshTelemetry(r *StatusResult) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	r.Divergences = s.divergences
	r.LastDivergenceAt = ""
	r.RecoveredAt = ""
	r.LastRefreshSuccessAt = ""
	if !s.lastDivergenceAt.IsZero() {
		r.LastDivergenceAt = s.lastDivergenceAt.Format(time.RFC3339)
	}
	if !s.recoveredAt.IsZero() {
		r.RecoveredAt = s.recoveredAt.Format(time.RFC3339)
	}
	if !s.lastRefreshSuccessAt.IsZero() {
		r.LastRefreshSuccessAt = s.lastRefreshSuccessAt.Format(time.RFC3339)
	}
}

// RecordRefreshTickSuccess marks now as the most recent successful
// refresh. The poller calls this at the end of every clean tick.
func (s *Service) RecordRefreshTickSuccess() {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	s.lastRefreshSuccessAt = time.Now()
	if !s.lastDivergenceAt.IsZero() && s.recoveredAt.IsZero() {
		// First clean tick after a divergence - record recovery so
		// the banner can transition from active to recovered state.
		s.recoveredAt = time.Now()
	}
}

// RecordDivergence increments the in-memory counter and stamps the
// timestamp. Called by the poller when proxy.ApplyGatewaySites
// returns ErrDiverged.
func (s *Service) RecordDivergence() {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	s.divergences++
	s.lastDivergenceAt = time.Now()
	// New divergence wipes the recovered marker so the banner
	// transitions back to "active".
	s.recoveredAt = time.Time{}
}

// RecordSeen stamps a tracked key as last-resolved at now and clears its
// missing record. It reports whether the key was missing (a recovery).
func (s *Service) RecordSeen(key string) (recovered bool) {
	s.lastSeenAt.Store(key, time.Now())
	_, recovered = s.missingSince.LoadAndDelete(key)
	return recovered
}

// ForgetTrackedKey removes the LastSeenAt and missing entries for a
// detached key. Called from the DELETE /track handler to keep the maps
// bounded.
func (s *Service) ForgetTrackedKey(key string) {
	s.lastSeenAt.Delete(key)
	s.missingSince.Delete(key)
}

// MarkMissing records the key as missing since now if it is not already.
// It returns true only on the transition into missing.
func (s *Service) MarkMissing(key string) bool {
	_, loaded := s.missingSince.LoadOrStore(key, time.Now())
	return !loaded
}

// MissingSince returns when the key was first found missing, or zero when
// it is not missing.
func (s *Service) MissingSince(key string) time.Time {
	if v, ok := s.missingSince.Load(key); ok {
		if t, ok := v.(time.Time); ok {
			return t
		}
	}
	return time.Time{}
}

// RenameTrackedKey moves the lastSeen and missing records of oldKey to
// newKey; a record already present under newKey wins (it is newer).
// Callers invoke it only after a successful save.
func (s *Service) RenameTrackedKey(oldKey, newKey string) {
	if oldKey == newKey {
		return
	}
	if v, ok := s.lastSeenAt.LoadAndDelete(oldKey); ok {
		s.lastSeenAt.LoadOrStore(newKey, v)
	}
	if v, ok := s.missingSince.LoadAndDelete(oldKey); ok {
		s.missingSince.LoadOrStore(newKey, v)
	}
}

// pruneUntracked drops the last-seen and missing records of every key not
// in keep, so neither map can outgrow the tracked set.
func (s *Service) pruneUntracked(keep map[string]bool) {
	for _, m := range []*sync.Map{&s.lastSeenAt, &s.missingSince} {
		m.Range(func(k, _ any) bool {
			if key, ok := k.(string); ok && !keep[key] {
				m.Delete(key)
			}
			return true
		})
	}
}

// clearMissing drops the missing record of key, if any.
func (s *Service) clearMissing(key string) {
	s.missingSince.Delete(key)
}

// LastSeen returns the most recent time the given key was resolved,
// or zero if never seen.
func (s *Service) LastSeen(key string) time.Time {
	if v, ok := s.lastSeenAt.Load(key); ok {
		if t, ok := v.(time.Time); ok {
			return t
		}
	}
	return time.Time{}
}

// ListLiveContainers proxies to the underlying daemon client. Used by
// the Re-link probe handler so the handlers package can list
// containers without reaching for the unexported client field. The
// returned error is the daemon's, surfaced verbatim by the probe
// handler so the operator sees the actual cause inline.
func (s *Service) ListLiveContainers(ctx context.Context) ([]ContainerSummary, error) {
	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()
	if c == nil {
		return nil, errClientNotInitialised
	}
	return c.ListContainers(ctx, ListContainersOpts{All: false})
}

// ListNetworks returns the names of every Docker network the
// configured daemon exposes. Powers the network_filter autocomplete
// in the Settings UI so operators pick from real choices instead of
// guessing. Errors are passed through verbatim: if the daemon is
// unreachable the caller already surfaces that elsewhere via Status,
// and a silent empty list here would mask the actual root cause.
func (s *Service) ListNetworks(ctx context.Context) ([]string, error) {
	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()
	if c == nil {
		return nil, errClientNotInitialised
	}
	return c.ListNetworks(ctx)
}

// errClientNotInitialised is the static error returned by
// ListLiveContainers when the discovery service has no client yet
// (e.g., discovery is enabled but the configured endpoint failed to
// parse). Stable error so handlers can errors.Is-match without
// depending on the message text.
var errClientNotInitialised = errors.New("discovery client not initialised; check Settings → Discovery")

// refreshStatus does the actual probe + selfDetect + TLS-hygiene
// check, then caches the result.
func (s *Service) refreshStatus(ctx context.Context) StatusResult {
	s.mu.RLock()
	gen := s.cfgGen
	cfg := s.cfg
	client := s.client
	s.mu.RUnlock()

	r := StatusResult{
		Configured: true,
		Endpoint:   cfg.Endpoint,
		Strategy:   cfg.NetworkStrategy,
	}

	// TLS file hygiene runs even when the daemon is unreachable so
	// the operator gets the warning early.
	if w := tlsHygieneWarning(&cfg.TLS); w != "" {
		r.TLSWarning = w
	}

	// The client may have been cleared by a concurrent Reconfigure
	// between status()'s presence check and here.
	if client == nil {
		r.LastError = errClientNotInitialised.Error()
		s.cacheStatus(&r)
		return r
	}

	if err := client.Ping(ctx); err != nil {
		r.LastError = err.Error()
		s.cacheStatus(&r)
		return r
	}
	r.Reachable = true

	if v, err := client.Version(ctx); err == nil {
		r.APIVersion = v.APIVersion
	}

	// Strategy probe: only network-membership strategies need self-detect.
	switch cfg.NetworkStrategy {
	case config.StrategyContainerIP, config.StrategyContainerDNS:
		s.mu.RLock()
		checked := s.selfChecked
		info := s.selfInfo
		selfErr := s.selfErr
		s.mu.RUnlock()
		if !checked {
			info, selfErr = client.InspectSelf(ctx)
			s.mu.Lock()
			if s.cfgGen == gen { // config unchanged under us; safe to cache
				s.selfChecked = true
				s.selfInfo = info
				s.selfErr = selfErr
			}
			s.mu.Unlock()
		}
		switch {
		case selfErr == nil && info != nil:
			r.StrategyOK = true
			r.SelfDetect = string(info.Method)
		case cfg.NetworkFilter != "":
			// selfDetect failed but operator scoped via network_filter,
			// which substitutes for self-membership.
			r.StrategyOK = true
			r.SelfDetect = string(SelfDetectNone)
		default:
			r.StrategyOK = false
			r.SelfDetect = string(SelfDetectNone)
		}
	case config.StrategyHostPort, config.StrategyHostDockerInternal:
		// These strategies don't need self-detect.
		r.StrategyOK = true
	default:
		r.StrategyOK = false
		r.LastError = "unknown network_strategy: " + string(cfg.NetworkStrategy)
	}

	// Refresh-state telemetry (in-memory; resets on restart). Single
	// source of truth lives in fillRefreshTelemetry so a regression
	// like adding a field here but not on the cache-hit path can't
	// diverge the two callers.
	s.fillRefreshTelemetry(&r)

	s.cacheStatus(&r)
	return r
}

func (s *Service) cacheStatus(r *StatusResult) {
	s.mu.Lock()
	s.statusCache = *r
	s.statusCachedAt = time.Now()
	s.mu.Unlock()
}

// ScanResult is the body returned by GET /api/discovery/docker/scan.
//
// Two shapes:
//
//   - When the daemon is reachable and the strategy is satisfied,
//     Suggestions is populated and ScanBlocked is empty.
//   - When the strategy needs network membership (container_ip /
//     container_dns) and self-detect failed AND no NetworkFilter is
//     set, Suggestions is nil and ScanBlocked carries an actionable
//     message. The frontend renders that message inline rather than
//     showing an empty list.
type ScanResult struct {
	Suggestions []Suggestion `json:"suggestions,omitempty"`
	ScanBlocked string       `json:"scan_blocked,omitempty"`
	Error       string       `json:"error,omitempty"`
	// OptedOut counts containers with muximux.app.enabled=false.
	OptedOut int `json:"opted_out,omitempty"`
}

// Scan enumerates the daemon's running containers and produces a
// suggestion per container. Honors the discovery config's
// NetworkFilter (limits to containers attached to that docker
// network) and refuses to enumerate when network strategy + self-
// detect failure would expose containers across trust boundaries.
//
// dashboardDomain is read from the calling Server's configured
// server.tls.domain so the modal can prefill suggested gateway-site
// domains as "<container>.<dashboard-domain>" without us reaching
// into the wider config from inside this package.
func (s *Service) Scan(ctx context.Context, dashboardDomain string) ScanResult {
	cfg := s.snapshotCfg()
	if !cfg.Enabled {
		return ScanResult{ScanBlocked: "Docker discovery is disabled. Enable it in Settings → Discovery."}
	}
	client := s.currentClient()
	if client == nil {
		return ScanResult{Error: "discovery client not initialised; check Settings → Discovery"}
	}
	if blocked := s.scanGate(ctx, client, &cfg); blocked != "" {
		return ScanResult{ScanBlocked: blocked}
	}

	containers, err := listFilteredContainers(ctx, client, cfg.NetworkFilter)
	if err != nil {
		return ScanResult{Error: err.Error()}
	}

	note := s.enrichSwarm(ctx, client, containers)
	return scanFrom(&cfg, containers, note, dashboardDomain)
}

// listFilteredContainers lists the running containers, limited to the
// configured network_filter, and narrows each container's networks to the
// filtered one so a URL built from the list comes from that network. The
// scan and the poller tick both list through here so they see one view.
func listFilteredContainers(ctx context.Context, client *Client, networkFilter string) ([]ContainerSummary, error) {
	containers, err := client.ListContainers(ctx, ListContainersOpts{
		All:     false,
		Network: networkFilter,
	})
	if err != nil {
		return nil, err
	}
	restrictToNetwork(containers, networkFilter)
	return containers, nil
}

// restrictToNetwork drops every network but filter from the containers
// attached to it (the listing keeps only those). A container with a single
// network is left alone.
func restrictToNetwork(containers []ContainerSummary, filter string) {
	if filter == "" {
		return
	}
	for i := range containers {
		nets := containers[i].NetworkSettings.Networks
		if len(nets) < 2 {
			continue
		}
		if ep, ok := nets[filter]; ok {
			containers[i].NetworkSettings.Networks = map[string]ContainerNetwork{filter: ep}
		}
	}
}

// scanGate runs the strategy gating of a scan: container_ip /
// container_dns need either a successful self-detect OR an explicit
// network_filter. It returns the ScanBlocked message, "" when the scan may
// proceed.
func (s *Service) scanGate(ctx context.Context, client *Client, cfg *config.DiscoveryDockerConfig) string {
	// Strategy gating: container_ip / container_dns need either a
	// successful self-detect OR an explicit network_filter. Without
	// either, we'd be enumerating containers across every network
	// visible to the daemon - a scope we don't control.
	switch cfg.NetworkStrategy {
	case "", config.StrategyContainerIP, config.StrategyContainerDNS:
		if cfg.NetworkFilter == "" {
			s.mu.RLock()
			gen := s.cfgGen
			info := s.selfInfo
			selfErr := s.selfErr
			checked := s.selfChecked
			s.mu.RUnlock()
			if !checked {
				info, selfErr = client.InspectSelf(ctx)
				s.mu.Lock()
				if s.cfgGen == gen { // config unchanged under us; safe to cache
					s.selfChecked = true
					s.selfInfo = info
					s.selfErr = selfErr
				}
				s.mu.Unlock()
			}
			if selfErr != nil || info == nil {
				return ("Could not identify the container Muximux is running in. " +
					"This usually means: (1) cgroups v2 without a recognisable container ID in /proc/self/cgroup, " +
					"or (2) the container was started with --hostname overriding the default. " +
					"To proceed: set discovery.docker.network_filter to scope discovery to a specific docker network, " +
					"or switch network_strategy to host_port.")
			}
		}
	}
	return ""
}

// scanTick is the poller's scan: the same gate and suggestions as Scan, built
// from the tick's already listed and enriched container list so the daemon is
// not listed (nor /services read) a second time.
func (s *Service) scanTick(ctx context.Context, client *Client, cfg *config.DiscoveryDockerConfig, containers []ContainerSummary, note, dashboardDomain string) ScanResult {
	if blocked := s.scanGate(ctx, client, cfg); blocked != "" {
		return ScanResult{ScanBlocked: blocked}
	}
	return scanFrom(cfg, containers, note, dashboardDomain)
}

// scanFrom turns an already listed (filtered, Swarm-enriched) container list
// into a ScanResult. note is the Swarm note enrichSwarm returned.
func scanFrom(cfg *config.DiscoveryDockerConfig, containers []ContainerSummary, note, dashboardDomain string) ScanResult {
	out := ScanResult{Suggestions: make([]Suggestion, 0, len(containers))}
	for i := range containers {
		// Skip Muximux's own container - importing it would create
		// an iframe loop. Detected by image-name substring AND
		// container-name substring so the filter survives operator
		// prefix conventions ("homelab-muximux", "homelab_muximux",
		// custom image registries, etc.).
		if isLikelySelf(&containers[i]) {
			continue
		}
		sug := suggestForContainer(
			&containers[i],
			cfg.NetworkStrategy,
			cfg.HostIP,
			dashboardDomain,
		)
		if note != "" && swarmServiceName(&containers[i]) != "" {
			sug.Notes = append(sug.Notes, note)
		}
		sug.AutoImportSkip = autoImportSkipReason(&sug, cfg.RequireExplicitEnable)
		out.Suggestions = append(out.Suggestions, sug)
	}
	// Replicas of one service (or a scaled compose service) share a key;
	// eligibility is computed first so an importable replica wins.
	out.Suggestions = collapseDuplicateKeys(out.Suggestions)
	noteGroupLabelConflicts(out.Suggestions)
	for i := range out.Suggestions {
		sug := &out.Suggestions[i]
		if sug.AutoImportSkip != nil && sug.AutoImportSkip.Code == SkipDisabled {
			out.OptedOut++
		}
	}
	return out
}

// enrichSwarm sorts containers by PrimaryName, calls ListServices once when
// hasSwarmTasks, merges, and returns the note every swarm suggestion gets
// ("" when services were read). Logs a WARN on the transition into a
// degraded state and an INFO on recovery; another error is logged at Debug.
// The sort and the merge modify the caller's containers slice in place.
func (s *Service) enrichSwarm(ctx context.Context, client *Client, containers []ContainerSummary) (note string) {
	sort.SliceStable(containers, func(a, b int) bool {
		return containers[a].PrimaryName() < containers[b].PrimaryName()
	})
	if !hasSwarmTasks(containers) {
		return ""
	}
	services, err := client.ListServices(ctx)
	switch {
	case err == nil:
		mergeSwarmServices(containers, services)
		if s.setSwarmDegraded("") {
			logging.Info("Swarm services readable again", "source", "discovery")
		}
		return ""
	case errors.Is(err, ErrNotSwarmManager):
		note = noteSwarmWorker
	case errors.Is(err, ErrServicesForbidden):
		note = noteSwarmForbidden
	default:
		logging.Debug("Swarm services read failed; using task data only", "source", "discovery", "error", err.Error())
		return ""
	}
	if s.setSwarmDegraded(note) {
		logging.Warn("Swarm services unavailable; using task data only", "source", "discovery", "reason", note)
	}
	return note
}

// setSwarmDegraded records the Swarm services condition and reports
// whether it changed.
func (s *Service) setSwarmDegraded(state string) (changed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.swarmDegraded == state {
		return false
	}
	s.swarmDegraded = state
	return true
}

// isLikelySelf reports whether the container is plausibly a Muximux
// instance and should be excluded from the Discover suggestions list.
// We check both image and container name (case-insensitive) so the
// filter doesn't depend on whether the operator pulled the canonical
// ghcr.io/mescon/muximux image or built their own with a custom tag.
func isLikelySelf(c *ContainerSummary) bool {
	if strings.Contains(strings.ToLower(c.Image), "muximux") {
		return true
	}
	if strings.Contains(strings.ToLower(c.PrimaryName()), "muximux") {
		return true
	}
	return false
}

// tlsHygieneWarning reads file modes for the configured client_key
// and returns a non-empty warning string when the key is world-readable.
// Other file errors (missing, unparseable) surface via NewClient and
// land in LastError; this function is just for the soft "fix your
// chmod" prompt.
func tlsHygieneWarning(t *config.DiscoveryTLSConfig) string {
	if t == nil {
		return ""
	}
	if !t.Enabled || t.ClientKey == "" {
		return ""
	}
	info, err := os.Stat(t.ClientKey)
	if err != nil {
		return "" // surface the real error elsewhere
	}
	if mode := info.Mode().Perm(); mode&0o044 != 0 {
		return "client_key permissions are world- or group-readable (mode " + mode.String() + "); chmod 600 recommended"
	}
	return ""
}

// DockerStateForApp returns the cached state for the given app name.
// ok is false when the app is not tracked or the poller has not yet
// inspected it.
func (s *Service) DockerStateForApp(name string) (DockerState, bool) {
	s.dockerStateMu.RLock()
	defer s.dockerStateMu.RUnlock()
	st, ok := s.dockerState[name]
	return st, ok
}

// SetDockerStateForApp inserts or replaces a single entry. The
// lifecycle handlers call this after a successful action so the
// /api/discovery/docker-state endpoint serves fresh data before the
// next poll tick.
func (s *Service) SetDockerStateForApp(name string, st *DockerState) {
	s.dockerStateMu.Lock()
	defer s.dockerStateMu.Unlock()
	if s.dockerState == nil {
		s.dockerState = make(dockerStateCache)
	}
	if s.dockerStateManualSeq == nil {
		s.dockerStateManualSeq = make(map[string]uint64)
	}
	s.dockerStateSeq++
	s.dockerState[name] = *st
	s.dockerStateManualSeq[name] = s.dockerStateSeq
}

// snapshotDockerStateForPoll returns a defensive copy of the current cache
// together with the manual-write sequence counter at snapshot time. The
// poller pairs it with commitPolledDockerState so a lifecycle write that
// lands while the tick is inspecting containers is not lost.
func (s *Service) snapshotDockerStateForPoll() (dockerStateCache, uint64) {
	s.dockerStateMu.RLock()
	defer s.dockerStateMu.RUnlock()
	out := make(dockerStateCache, len(s.dockerState))
	for k, v := range s.dockerState {
		out[k] = v
	}
	return out, s.dockerStateSeq
}

// commitPolledDockerState replaces the cache with the poller's freshly
// built map, but preserves any entry a lifecycle handler wrote after the
// poll snapshot was taken (manualSeq > sinceSeq). Without this guard the
// wholesale replacement would clobber a Start/Stop/Restart result that
// landed mid-tick, blinking the status pill back to its pre-action state
// until the next poll. Vanished apps (absent from next and not freshly
// written) are still pruned. sinceSeq is the counter returned by
// snapshotDockerStateForPoll at the start of the tick.
func (s *Service) commitPolledDockerState(next dockerStateCache, sinceSeq uint64) {
	s.dockerStateMu.Lock()
	defer s.dockerStateMu.Unlock()
	// Preserve fresher lifecycle writes: for any app still tracked (present
	// in next) whose last manual write happened after the snapshot, keep
	// the current entry instead of the poll's possibly-staler read.
	for name, seq := range s.dockerStateManualSeq {
		if seq <= sinceSeq {
			continue
		}
		if _, tracked := next[name]; tracked {
			if cur, ok := s.dockerState[name]; ok {
				next[name] = cur
			}
		}
	}
	// Carry forward manual-seq stamps only for apps that survive in the new
	// cache, so the map does not grow without bound as apps come and go.
	prunedSeq := make(map[string]uint64, len(s.dockerStateManualSeq))
	for name, seq := range s.dockerStateManualSeq {
		if _, ok := next[name]; ok {
			prunedSeq[name] = seq
		}
	}
	s.dockerState = next
	s.dockerStateManualSeq = prunedSeq
}

// SetDockerStateCache replaces the entire cache atomically. Retained for
// tests and non-poll callers that intentionally want a wholesale reset;
// the poller uses snapshotDockerStateForPoll + commitPolledDockerState so
// it does not clobber concurrent lifecycle writes. The manual-write
// stamps are cleared too: a wholesale reset means "forget prior manual
// tracking", so no orphaned stamp can over-preserve a later commit.
func (s *Service) SetDockerStateCache(next dockerStateCache) {
	s.dockerStateMu.Lock()
	defer s.dockerStateMu.Unlock()
	s.dockerState = next
	s.dockerStateManualSeq = nil
}

// DockerStateSnapshot returns a defensive copy of the current cache
// for callers (handlers, tests) that want to range over the map
// without holding the lock.
func (s *Service) DockerStateSnapshot() map[string]DockerState {
	s.dockerStateMu.RLock()
	defer s.dockerStateMu.RUnlock()
	out := make(map[string]DockerState, len(s.dockerState))
	for k, v := range s.dockerState {
		out[k] = v
	}
	return out
}

// SocketWritable reports whether the daemon socket accepts writes.
// Set once at Service startup; static across the Service's lifetime.
// Read under dockerStateMu so it pairs with ProbeSocket's locked
// write - the probe is also exposed publicly, so a concurrent reader
// and a re-probe must not race.
func (s *Service) SocketWritable() bool {
	s.dockerStateMu.RLock()
	defer s.dockerStateMu.RUnlock()
	return s.socketWritable
}

// ProbeSocket runs the writability probe and stores the result. Safe
// to call multiple times; the last call wins. The poller does NOT
// re-probe between ticks because the answer is static across the
// Service's lifetime; a config edit that changes the endpoint
// rebuilds the Service entirely.
func (s *Service) ProbeSocket(ctx context.Context) {
	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()
	if c == nil {
		return
	}
	writable := c.IsSocketWritable(ctx)
	s.dockerStateMu.Lock()
	s.socketWritable = writable
	s.dockerStateMu.Unlock()
}

// SetSocketWritableForTest is a unit-test hook used by handler tests
// to stamp the writability flag without running the full TCP probe.
// Not exported to other packages at runtime.
func (s *Service) SetSocketWritableForTest(v bool) {
	s.dockerStateMu.Lock()
	s.socketWritable = v
	s.dockerStateMu.Unlock()
}

// ResolveContainerID looks up the live container ID for a tracking
// key like "label:sonarr-prod" or "name:/sonarr". Returns ok=false
// when the tracker key is malformed or no running container matches.
// Used by the lifecycle handlers to translate App.DockerKey into the
// id the Docker engine API needs.
func (s *Service) ResolveContainerID(ctx context.Context, key string) (string, bool) {
	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()
	if c == nil {
		return "", false
	}
	tk, err := ParseTrackingKey(key)
	if err != nil {
		// A malformed docker_key is a config error, not a missing
		// container; log it so the operator isn't misled by the
		// caller's generic "container not found".
		logging.Warn("Cannot resolve container: malformed tracking key",
			"source", "discovery", "key", key, "error", err.Error())
		return "", false
	}
	containers, err := c.ListContainers(ctx, ListContainersOpts{All: true})
	if err != nil {
		// Daemon unreachable / listing failed. Distinct from a genuine
		// no-match; log the cause so a transient daemon outage isn't
		// silently reported to the operator as a deleted container.
		logging.Warn("Cannot resolve container: ListContainers failed",
			"source", "discovery", "key", key, "error", err.Error())
		return "", false
	}
	matched := tk.FindContainer(containers)
	if matched == nil {
		return "", false
	}
	return matched.ID, true
}

// InspectContainerState fetches and parses just the runtime state of a
// single container. The lifecycle handlers call this immediately after
// a successful start/stop/restart so the response body and the
// WebSocket broadcast carry the post-action state without waiting for
// the next poll tick. Delegates to the client; returns an error when no
// Docker client is configured.
func (s *Service) InspectContainerState(ctx context.Context, id string) (DockerState, error) {
	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()
	if c == nil {
		return DockerState{}, errClientNotInitialised
	}
	return c.InspectContainerState(ctx, id)
}

// StartContainerOp returns a closure suitable for the lifecycle
// handler's dockerOp dependency. The closure reads the live client
// under the Service lock so a Service rebuild (config edit) is picked
// up, and returns an error when no Docker client is configured
// (discovery disabled) so the handler surfaces a 502 rather than
// panicking.
func (s *Service) StartContainerOp() func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error {
		s.mu.RLock()
		c := s.client
		s.mu.RUnlock()
		if c == nil {
			return errClientNotInitialised
		}
		return c.StartContainer(ctx, id)
	}
}

// StopContainerOp returns a closure that calls StopContainer with the
// given graceful-shutdown timeout. server.go pins this at 10s when
// wiring SetDockerLifecycleDeps.
func (s *Service) StopContainerOp(timeoutSec int) func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error {
		s.mu.RLock()
		c := s.client
		s.mu.RUnlock()
		if c == nil {
			return errClientNotInitialised
		}
		return c.StopContainer(ctx, id, timeoutSec)
	}
}

// RestartContainerOp returns a closure that calls RestartContainer with
// the given graceful-shutdown timeout.
func (s *Service) RestartContainerOp(timeoutSec int) func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error {
		s.mu.RLock()
		c := s.client
		s.mu.RUnlock()
		if c == nil {
			return errClientNotInitialised
		}
		return c.RestartContainer(ctx, id, timeoutSec)
	}
}
