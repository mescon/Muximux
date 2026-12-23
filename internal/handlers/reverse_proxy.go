package handlers

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mescon/muximux/v3/internal/auth"
	"github.com/mescon/muximux/v3/internal/config"
	"github.com/mescon/muximux/v3/internal/logging"
)

// Pre-compiled regex patterns for response content rewriting.
// These are compiled once at package init, not per-request.
//
// The rewriter works on plain text. It cannot know whether a match is
// markup, script, or text that a user of the proxied app wrote and the
// app escaped. So every rewrite obeys one rule: it only INSERTS text made
// of letters, digits and "/-_?{}:" (the proxy prefix, "data-muximux-",
// "Off", "1?{}:"), or replaces the target host or path with the proxy
// prefix. It never removes or changes a quotation mark, an angle bracket,
// a backslash or white space, and it never inserts right after "<". With
// that rule a rewrite can change what a URL or an attribute is called,
// but not where a string, an attribute or a tag ends
// (GHSA-65r7-gcq8-2fqw). Keep to it when adding a pattern;
// TestRewriterKeepsDocumentStructure checks it.
var (
	// integrity/crossorigin attributes are renamed, not removed: group 1
	// is the white space or quote before the name, group 2 the name up
	// to the opening quote of its value.
	integrityPattern = regexp.MustCompile(`([\s"'])((?:integrity|crossorigin)\s*=\s*["'])`)
	// `x.integrity = y.sriHashes[` : the property is renamed.
	dynamicSriPattern = regexp.MustCompile(`(\w\.integrity)(\s*=\s*\w+\.sriHashes\[)`)
	// `x.sriHashes = {` : an empty table is put in front of the real one.
	sriHashesPattern    = regexp.MustCompile(`(\w\.sriHashes\s*=\s*)(\{)`)
	srcsetPattern       = regexp.MustCompile(`(srcset\s*=\s*["'])([^"']+)(["'])`)
	rootPathAttrPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9-]*\s*=\s*["'])/([a-zA-Z0-9_][^"']*)`)
	// rawTextBlockPattern matches an inline <script>/<style> block as
	// three groups: opening tag, inner content, closing tag. The inner
	// content is JS/CSS, not HTML, so HTML-attribute path rewriting must
	// skip it (the opening tag -- e.g. `src="/app.js"` -- is still HTML
	// and IS rewritten).
	rawTextBlockPattern = regexp.MustCompile(`(?is)(<(?:script|style)\b[^>]*>)(.*?)(</(?:script|style)>)`)
	rootPathUrlPattern  = regexp.MustCompile(`(url\s*\(\s*["']?)/([a-zA-Z0-9_-][^"')]*["']?\s*\))`)
	baseHrefPattern     = regexp.MustCompile(`(<base[^>]*href\s*=\s*["'])([^"']*)(["'])`)
	// An empty base path: the name, ":" or "=", and a pair of equal quotes
	// with nothing between them. The prefix goes between the quotes.
	urlBaseEmptyPattern = regexp.MustCompile(`"?(?:urlBase|basePath|baseUrl|baseHref)"?\s*[:=]\s*(?:""|'')`)
	imageSetPattern     = regexp.MustCompile(`(image-set\s*\()([^)]+)(\))`)
	imageSetPathPattern = regexp.MustCompile(`(["'])/([a-zA-Z0-9_-][^"']*)(["'])`)
	cssImportPattern    = regexp.MustCompile(`(@import\s+["'])(/[^"']+)(["'])`)
	cssImportUrlPattern = regexp.MustCompile(`(@import\s+url\s*\(\s*["']?)(/[^"')]+)(["']?\s*\))`)
	svgHrefPattern      = regexp.MustCompile(`(<(?:use|image)[^>]*(?:href|xlink:href)\s*=\s*["'])(/[^"'#]+)(#[^"']*)?(['"])`)
	// Meta refresh: <meta http-equiv="refresh" content="5;url=/path">
	metaRefreshPattern = regexp.MustCompile(`(?i)(content\s*=\s*["'][^"']*;\s*url\s*=\s*['"]?)(/[^"'\s>]+)`)
	// Meta CSP: <meta http-equiv="Content-Security-Policy" content="...">
	// Disabled so the injected interceptor script is not blocked by nonce
	// requirements. The http-equiv attribute (group 2) is renamed.
	metaCSPPattern = regexp.MustCompile(`(?i)(<meta\s[^>]*?)(http-equiv\s*=\s*["']Content-Security-Policy(?:-Report-Only)?["'])`)

	// ES module import/export patterns for rewriting module specifiers.
	// Dynamic import(): import('/path') — browser module loader, not interceptable by fetch patches.
	esDynImportPattern = regexp.MustCompile(`(import\s*\(\s*['"])(/[^"']+)(['"])`)
	// Static import/export with from: import { x } from '/path' or export * from '/path'
	esStaticImportPattern = regexp.MustCompile(`((?:import|export)\b[^;]*?\bfrom\s*['"])(/[^"']+)(['"])`)
	// Side-effect import: import '/polyfill.js'
	esSideEffectPattern = regexp.MustCompile(`(\bimport\s+['"])(/[^"']+)(['"])`)
	linkPathPattern     = regexp.MustCompile(`<(/[^>]+)>`)

	// Byte version of the proxy path prefix for zero-copy comparisons
	proxyPathPrefixB = []byte(proxyPathPrefix)

	// Content types that should be rewritten (static list)
	rewriteTypes = []string{
		"text/html",
		"text/css",
		"text/javascript",
		"application/javascript",
		"application/x-javascript",
		"application/json",
		"text/xml",
		"application/xml",
		"application/xhtml",
	}
)

// ReverseProxyOptions holds optional configuration for NewReverseProxyHandler.
// It exists as a struct so additional options can be added without breaking
// the handler's constructor signature.
type ReverseProxyOptions struct {
	// SessionCookieName, when set, is stripped from outgoing Cookie headers
	// on every proxied request (HTTP and WebSocket). Prevents leaking the
	// Muximux session identifier to backend operators.
	SessionCookieName string
}

// ReverseProxyHandler handles reverse proxy requests on the main server
type ReverseProxyHandler struct {
	mu                sync.RWMutex
	routes            map[string]*proxyRoute
	timeout           time.Duration
	sessionCookieName string
}

type proxyRoute struct {
	name              string
	slug              string
	proxyPrefix       string
	targetURL         *url.URL
	targetPath        string
	skipTLSVerify     bool
	timeout           time.Duration
	proxy             *httputil.ReverseProxy
	rewriter          *contentRewriter
	customHeaders     map[string]string
	sessionCookieName string
	// forwardedHeaders mirrors AppConfig.ForwardedOrDefault(). Backends
	// behind a reverse proxy that distrusts X-Forwarded-* answer 400 when
	// they receive them, so operators need a per-app opt-out.
	forwardedHeaders bool

	// Access controls mirrored from the source AppConfig. ServeHTTP
	// enforces both before forwarding so a non-admin user who has
	// guessed (or learned) the slug of an admin-only app cannot
	// reach it via /proxy/{slug}/. The pre-Phase-6 build only
	// filtered apps in sanitizeApps, which gates the UI but not the
	// data path - the actual proxy was wide open. (codebase review C1)
	minRole       string
	allowedGroups []string
	// access is the app's roles/users list, enforced the same way.
	access config.AppAccessConfig
}

// contentRewriter handles URL rewriting in response content
type contentRewriter struct {
	proxyPrefix string
	targetPath  string // e.g., "/admin" - gets stripped and replaced with proxyPrefix
	targetHost  string

	// Pre-allocated byte slices for zero-copy rewriting
	proxyPrefixB []byte
	targetPathB  []byte
	targetHostB  []byte

	// Pre-built replacement templates for non-callback regex operations
	attrRepl []byte // "${1}" + proxyPrefix + "${2}"
	urlRepl  []byte // "${1}" + proxyPrefix + "${2}"
	jsRepl   []byte // "${1}" + proxyPrefix + "${2}${3}"

	// Pre-compiled patterns that depend on targetHost/targetPath
	hostPattern *regexp.Regexp // nil when targetHost is empty
	attrPattern *regexp.Regexp // nil when targetPath is empty
	urlPattern  *regexp.Regexp // nil when targetPath is empty
	jsPattern   *regexp.Regexp // nil when targetPath is empty
}

func newContentRewriter(proxyPrefix, targetPath, targetHost string) *contentRewriter {
	rw := &contentRewriter{
		proxyPrefix:  proxyPrefix,
		targetPath:   strings.TrimSuffix(targetPath, "/"),
		targetHost:   targetHost,
		proxyPrefixB: []byte(proxyPrefix),
		targetHostB:  []byte(targetHost),
	}
	rw.targetPathB = []byte(rw.targetPath)

	// Pre-compile dynamic patterns at route creation, not per-request
	if targetHost != "" {
		rw.hostPattern = regexp.MustCompile(`https?://` + regexp.QuoteMeta(targetHost) + `(/[^"'\s>)]*)`)
	}
	tp := rw.targetPath
	if tp != "" {
		escaped := regexp.QuoteMeta(tp)
		rw.attrPattern = regexp.MustCompile(`((?:href|src|action|poster|srcset|content|data-[a-zA-Z0-9-]+)\s*=\s*["'])` + escaped + `([/"']|[^"']*["'])`)
		rw.urlPattern = regexp.MustCompile(`(url\s*\(\s*["']?)` + escaped + `([^"')]*["']?\s*\))`)
		rw.jsPattern = regexp.MustCompile(`(["'])` + escaped + `(/[^"']*)(["'])`)
		rw.attrRepl = []byte("${1}" + proxyPrefix + "${2}")
		rw.urlRepl = []byte("${1}" + proxyPrefix + "${2}")
		rw.jsRepl = []byte("${1}" + proxyPrefix + "${2}${3}")
	}

	return rw
}

// spliceAt creates a new []byte with insert spliced at position pos.
func spliceAt(src []byte, pos int, insert []byte) []byte {
	out := make([]byte, len(src)+len(insert))
	copy(out, src[:pos])
	copy(out[pos:], insert)
	copy(out[pos+len(insert):], src[pos:])
	return out
}

func (r *contentRewriter) rewrite(content []byte) []byte {
	content = r.stripMetaCSP(content)
	content = r.stripIntegrity(content)
	content = r.rewriteAbsoluteURLs(content)
	content = r.rewriteTargetPaths(content)
	content = r.rewriteSrcset(content)
	content = r.rewriteRootPaths(content)
	content = r.rewriteURLBase(content)
	// JSON path rewriting ("key": "/path") is intentionally NOT applied to HTML.
	// SSR frameworks (Nuxt 3, Next.js, SvelteKit) embed route/data payloads in
	// inline <script> tags. Rewriting paths in these payloads corrupts hydration
	// state and causes the client-side router to navigate to non-existent routes
	// (e.g. "/proxy/slug/recipe/123" instead of "/recipe/123") → 404.
	// The runtime interceptor handles outgoing API calls from these paths.
	content = r.rewriteImageSet(content)
	content = r.rewriteCSSImports(content)
	content = r.rewriteSVGHrefs(content)
	content = r.rewriteMetaRefresh(content)
	content = r.rewriteModuleImports(content)
	content = r.rewriteImportMap(content)
	return content
}

// importMapPattern matches an inline <script type="importmap"> block. Nuxt 4.5
// boots through one ({"imports":{"#entry":"/_nuxt/<hash>.js"}}), loading the
// entry with import("#entry"), so the browser's module loader resolves the
// bare specifier from this map without ever consulting the runtime
// interceptor.
var importMapPattern = regexp.MustCompile(`(?is)(<script[^>]*\btype\s*=\s*["']importmap["'][^>]*>)(.*?)(</script>)`)

// rewriteImportMap prefixes root-relative module URLs inside import maps.
// This is the one place JSON in HTML is rewritten on purpose: an import map
// holds nothing but module URLs for the browser's loader, which bypasses
// fetch/XHR interception, so leaving "/_nuxt/entry.js" unprefixed sends the
// request to the dashboard's own origin and the app never starts. Relative
// and bare specifiers are left alone; a map that does not parse is returned
// untouched rather than risk corrupting it.
//
// The JSON is not encoded again: the prefix is inserted after the opening
// quote of each value, and every other byte of the map stays as it was.
func (r *contentRewriter) rewriteImportMap(content []byte) []byte {
	if !bytes.Contains(bytes.ToLower(content), []byte("importmap")) {
		return content
	}
	return importMapPattern.ReplaceAllFunc(content, func(match []byte) []byte {
		loc := importMapPattern.FindSubmatchIndex(match)
		if loc == nil {
			return match
		}
		bodyStart, bodyEnd := loc[4], loc[5]
		inserts, ok := r.importMapInserts(match[bodyStart:bodyEnd])
		if !ok || len(inserts) == 0 {
			return match
		}
		out := make([]byte, 0, len(match)+len(inserts)*len(r.proxyPrefixB))
		last := 0
		for _, pos := range inserts {
			out = append(out, match[last:bodyStart+pos]...)
			out = append(out, r.proxyPrefixB...)
			last = bodyStart + pos
		}
		return append(out, match[last:]...)
	})
}

// importMapInserts returns, in ascending order, the offsets in an import
// map's JSON where the proxy prefix belongs: just after the opening quote
// of each root-relative value of "imports" and of each scope in "scopes".
// ok is false when the JSON is not an import map this code understands;
// the caller then leaves it alone.
func (r *contentRewriter) importMapInserts(body []byte) (inserts []int, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if !expectDelim(dec, '{') {
		return nil, false
	}
	for dec.More() {
		key, isKey := nextString(dec)
		if !isKey {
			return nil, false
		}
		switch key {
		case "imports":
			if !r.specifierMapInserts(dec, body, &inserts) {
				return nil, false
			}
		case "scopes":
			if !expectDelim(dec, '{') {
				return nil, false
			}
			for dec.More() {
				if _, isKey := nextString(dec); !isKey {
					return nil, false
				}
				if !r.specifierMapInserts(dec, body, &inserts) {
					return nil, false
				}
			}
			if !expectDelim(dec, '}') {
				return nil, false
			}
		default:
			// "integrity" and anything a later spec adds: skip the value.
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, false
			}
		}
	}
	if !expectDelim(dec, '}') {
		return nil, false
	}
	// Anything after the map means this is not one JSON document.
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return inserts, true
}

// specifierMapInserts reads one {"specifier": "url", ...} object from dec
// and appends the insert offset of each root-relative URL. It reports false
// when the object is not a specifier map.
func (r *contentRewriter) specifierMapInserts(dec *json.Decoder, body []byte, inserts *[]int) bool {
	if !expectDelim(dec, '{') {
		return false
	}
	for dec.More() {
		if _, isKey := nextString(dec); !isKey {
			return false
		}
		// Read the value whole, whatever it is, so the decoder stays in
		// step. Only a string is an address; a browser ignores any other
		// value and keeps the rest of the map, and so does this code.
		before := int(dec.InputOffset())
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false
		}
		var v string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &v) != nil {
			continue
		}
		if !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") ||
			strings.HasPrefix(v, r.proxyPrefix+"/") || v == r.proxyPrefix {
			continue
		}
		// The value starts at the first quote after the key: between
		// them JSON allows only white space and the colon.
		quote := bytes.IndexByte(body[before:int(dec.InputOffset())], '"')
		if quote < 0 {
			return false
		}
		*inserts = append(*inserts, before+quote+1)
	}
	return expectDelim(dec, '}')
}

// expectDelim reads the next JSON token and reports whether it is delim.
func expectDelim(dec *json.Decoder, delim json.Delim) bool {
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	d, ok := tok.(json.Delim)
	return ok && d == delim
}

// nextString reads the next JSON token and returns it when it is a string.
func nextString(dec *json.Decoder) (string, bool) {
	tok, err := dec.Token()
	if err != nil {
		return "", false
	}
	v, ok := tok.(string)
	return v, ok
}

// rewriteScript performs URL rewriting for JavaScript/JSON content.
// It only applies safe rewrites (absolute URLs, target paths, SRI stripping,
// base path config values, and ES module imports). General root-relative path
// rewriting is skipped because the injected runtime interceptor handles those,
// and statically rewriting paths in JS source corrupts URLs meant for
// third-party servers (e.g. plex.tv). ES module imports are an exception
// because the browser's module loader bypasses fetch/XHR interception.
func (r *contentRewriter) rewriteScript(content []byte) []byte {
	content = r.stripDynamicSRI(content)
	content = r.rewriteAbsoluteURLs(content)
	content = r.rewriteTargetPaths(content)
	content = r.rewriteURLBase(content)
	content = r.rewriteModuleImports(content)
	return content
}

// Replacement templates for the patterns that rename instead of remove.
var (
	renameAttrRepl   = []byte("${1}data-muximux-${2}")
	dynamicSriRepl   = []byte("${1}Off${2}")
	sriHashesOffRepl = []byte("${1}1?{}:${2}")
)

// stripIntegrity disables HTML integrity/crossorigin attributes (we modify
// content, which breaks SRI hashes) and neutralises dynamic SRI in webpack
// loaders. An attribute is renamed to data-muximux-<name>, which the
// browser ignores; nothing is removed. HTML only -- the attribute pattern
// false-matches these words inside minified JS string literals, so the JS
// path uses stripDynamicSRI instead.
func (r *contentRewriter) stripIntegrity(result []byte) []byte {
	result = integrityPattern.ReplaceAll(result, renameAttrRepl)
	return r.stripDynamicSRI(result)
}

// stripDynamicSRI neutralises webpack's runtime SRI (the dynamic
// `x.integrity = y.sriHashes[z]` assignment and the `sriHashes` table) without
// touching HTML integrity/crossorigin attributes. The attribute form is an
// HTML construct; in JavaScript those words only appear inside string literals
// (e.g. Bazarr builds the CSS selector `'[crossorigin="' + a + '"]'`), where
// stripping them corrupts the script. Safe for JS and JSON. (#371)
//
// Both are done by insertion: the assignment becomes
// `x.integrityOff = y.sriHashes[z]` (a property nothing reads), and the
// table becomes `x.sriHashes = 1?{}:{...}` (an empty table).
func (r *contentRewriter) stripDynamicSRI(result []byte) []byte {
	result = dynamicSriPattern.ReplaceAll(result, dynamicSriRepl)
	result = sriHashesPattern.ReplaceAll(result, sriHashesOffRepl)
	return result
}

// stripMetaCSP disables <meta http-equiv="Content-Security-Policy" ...> tags
// by renaming http-equiv to data-muximux-http-equiv.
// The proxy already strips the CSP response header (to allow iframe embedding),
// but some apps (Nuxt/Mealie) embed CSP in a meta tag with a nonce. This blocks
// the injected interceptor script, so we strip these meta tags too.
func (r *contentRewriter) stripMetaCSP(result []byte) []byte {
	return metaCSPPattern.ReplaceAll(result, renameAttrRepl)
}

// rewriteAbsoluteURLs rewrites absolute URLs containing the target host.
// e.g., http://192.0.2.100/admin/foo -> /proxy/slug/foo
func (r *contentRewriter) rewriteAbsoluteURLs(result []byte) []byte {
	if r.hostPattern == nil {
		return result
	}
	return r.hostPattern.ReplaceAllFunc(result, func(match []byte) []byte {
		idx := bytes.Index(match, r.targetHostB)
		path := match[idx+len(r.targetHostB):]
		if len(r.targetPathB) > 0 && bytes.HasPrefix(path, r.targetPathB) {
			path = bytes.TrimPrefix(path, r.targetPathB)
		}
		if len(path) == 0 {
			path = []byte("/")
		}
		out := make([]byte, 0, len(r.proxyPrefixB)+len(path))
		out = append(out, r.proxyPrefixB...)
		out = append(out, path...)
		return out
	})
}

// rewriteTargetPaths rewrites paths that start with the target path.
// e.g., /admin/foo -> /proxy/slug/foo
func (r *contentRewriter) rewriteTargetPaths(result []byte) []byte {
	if r.attrPattern == nil {
		return result
	}

	// HTML attributes: href, src, action, data-*, poster, srcset, content (for meta refresh)
	result = r.attrPattern.ReplaceAll(result, r.attrRepl)
	// CSS url()
	result = r.urlPattern.ReplaceAll(result, r.urlRepl)
	// JavaScript string literals
	result = r.jsPattern.ReplaceAll(result, r.jsRepl)

	return result
}

// rewriteSrcset handles srcset attributes which contain multiple comma-separated paths.
// srcset="/sm.jpg 1x, /lg.jpg 2x" -> srcset="/proxy/app/sm.jpg 1x, /proxy/app/lg.jpg 2x"
func (r *contentRewriter) rewriteSrcset(result []byte) []byte {
	return srcsetPattern.ReplaceAllFunc(result, func(match []byte) []byte {
		loc := srcsetPattern.FindSubmatchIndex(match)
		if loc == nil {
			return match
		}
		// Walk the comma-separated candidates of the value (group 2) and
		// put the prefix in front of each one that starts with "/". White
		// space stays exactly as it is.
		valStart, valEnd := loc[4], loc[5]
		out := make([]byte, 0, len(match)+len(r.proxyPrefixB)*2)
		last := 0
		for partStart := valStart; partStart < valEnd; {
			partEnd := partStart
			for partEnd < valEnd && match[partEnd] != ',' {
				partEnd++
			}
			first := partStart
			for first < partEnd && isASCIISpace(match[first]) {
				first++
			}
			if first < partEnd && match[first] == '/' && !bytes.HasPrefix(match[first:partEnd], proxyPathPrefixB) {
				out = append(out, match[last:first]...)
				out = append(out, r.proxyPrefixB...)
				last = first
			}
			partStart = partEnd + 1
		}
		if last == 0 {
			return match
		}
		return append(out, match[last:]...)
	})
}

func isASCIISpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

// rewriteRootPaths rewrites root-relative paths (/) that don't start with /proxy/,
// including attribute values, CSS url(), and <base href="..."> tags.
func (r *contentRewriter) rewriteRootPaths(result []byte) []byte {
	result = r.rewriteRootPathAttrs(result)
	result = r.rewriteRootPathURLFunc(result)
	result = r.rewriteBaseHref(result)
	return result
}

// rewriteRootPathAttrs rewrites attribute values starting with / but not /proxy/,
// skipping srcset (handled separately).
func (r *contentRewriter) rewriteRootPathAttrs(result []byte) []byte {
	// The attribute pattern is an HTML construct; running it over inline
	// <script>/<style> content false-matches JS/CSS assignments like
	// `var apiBase="/api"` (the #371 class). Apply it only outside those
	// blocks; the opening tag (e.g. a root-relative script src) is still
	// rewritten.
	return applyOutsideRawText(result, func(seg []byte) []byte {
		return rootPathAttrPattern.ReplaceAllFunc(seg, func(match []byte) []byte {
			if bytes.Contains(match, proxyPathPrefixB) {
				return match
			}
			if bytes.HasPrefix(bytes.ToLower(match), []byte("srcset")) {
				return match
			}
			quoteIdx := bytes.LastIndex(match, []byte(`"`))
			if quoteIdx == -1 {
				quoteIdx = bytes.LastIndex(match, []byte(`'`))
			}
			if quoteIdx == -1 {
				return match
			}
			return spliceAt(match, quoteIdx+1, r.proxyPrefixB)
		})
	})
}

// applyOutsideRawText applies fn to the parts of an HTML document outside
// inline <script>/<style> content. The block's opening tag is included in
// the fn-processed region (so a root-relative script src is still
// rewritten); only the raw JS/CSS body between the tags is left untouched.
func applyOutsideRawText(content []byte, fn func([]byte) []byte) []byte {
	locs := rawTextBlockPattern.FindAllSubmatchIndex(content, -1)
	if len(locs) == 0 {
		return fn(content)
	}
	out := make([]byte, 0, len(content))
	last := 0
	for _, loc := range locs {
		// loc indices: [full0,full1, g1s,g1e, g2s,g2e, g3s,g3e].
		// Process up to and including the opening tag (g1e); leave the
		// inner content (g2) verbatim.
		out = append(out, fn(content[last:loc[3]])...)
		out = append(out, content[loc[3]:loc[5]]...)
		last = loc[5]
	}
	out = append(out, fn(content[last:])...)
	return out
}

// rewriteRootPathURLFunc rewrites CSS url() values with root-relative paths.
func (r *contentRewriter) rewriteRootPathURLFunc(result []byte) []byte {
	return rootPathUrlPattern.ReplaceAllFunc(result, func(match []byte) []byte {
		if bytes.Contains(match, proxyPathPrefixB) {
			return match
		}
		idx := bytes.IndexByte(match, '/')
		if idx == -1 {
			return match
		}
		return spliceAt(match, idx, r.proxyPrefixB)
	})
}

// rewriteBaseHref rewrites <base href="..."> tags to use the proxy prefix.
func (r *contentRewriter) rewriteBaseHref(result []byte) []byte {
	return baseHrefPattern.ReplaceAllFunc(result, func(match []byte) []byte {
		loc := baseHrefPattern.FindSubmatchIndex(match)
		if loc == nil {
			return match
		}
		// Group 2 is the href value; the pattern keeps quotes out of it.
		hrefStart, hrefEnd := loc[4], loc[5]
		href := match[hrefStart:hrefEnd]

		var newHref []byte
		switch {
		case len(r.targetPathB) > 0 && bytes.HasPrefix(href, r.targetPathB):
			remainder := bytes.TrimPrefix(href, r.targetPathB)
			newHref = make([]byte, 0, len(r.proxyPrefixB)+len(remainder))
			newHref = append(newHref, r.proxyPrefixB...)
			newHref = append(newHref, remainder...)
		case len(href) > 0 && href[0] == '/' && !bytes.HasPrefix(href, proxyPathPrefixB):
			newHref = make([]byte, 0, len(r.proxyPrefixB)+len(href))
			newHref = append(newHref, r.proxyPrefixB...)
			newHref = append(newHref, href...)
		default:
			return match
		}

		out := make([]byte, 0, len(match)+len(newHref))
		out = append(out, match[:hrefStart]...)
		out = append(out, newHref...)
		out = append(out, match[hrefEnd:]...)
		return out
	})
}

// rewriteURLBase rewrites JavaScript/JSON base path patterns for SPAs (e.g., Sonarr/Radarr).
// Handles empty base path strings like urlBase or basePath set to blank values.
// Skips matches that are part of a larger identifier (e.g. _baseHref,
// this._baseHref) by inspecting the byte just before each match.
//
// Uses FindAllSubmatchIndex so we get match positions for free,
// avoiding a per-match bytes.Index full-body scan that turned the
// rewrite O(n*m) on bundles with many matches.
func (r *contentRewriter) rewriteURLBase(result []byte) []byte {
	indices := urlBaseEmptyPattern.FindAllIndex(result, -1)
	if len(indices) == 0 {
		return result
	}
	out := make([]byte, 0, len(result))
	lastEnd := 0
	for _, idx := range indices {
		start, end := idx[0], idx[1]
		// Identifier-boundary check: if the byte immediately before
		// the match is a word char or dot, the matched name is the
		// tail of a longer identifier and must NOT be rewritten.
		if start > 0 {
			prev := result[start-1]
			if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') ||
				(prev >= '0' && prev <= '9') || prev == '_' || prev == '.' {
				out = append(out, result[lastEnd:end]...)
				lastEnd = end
				continue
			}
		}
		// The match ends with a pair of quotes; the prefix goes
		// between them. Nothing else changes.
		out = append(out, result[lastEnd:end-1]...)
		out = append(out, r.proxyPrefixB...)
		lastEnd = end - 1
	}
	out = append(out, result[lastEnd:]...)
	return out
}

// rewriteImageSet rewrites CSS image-set() functions.
func (r *contentRewriter) rewriteImageSet(result []byte) []byte {
	return imageSetPattern.ReplaceAllFunc(result, func(match []byte) []byte {
		return imageSetPathPattern.ReplaceAllFunc(match, func(inner []byte) []byte {
			if bytes.Contains(inner, proxyPathPrefixB) {
				return inner
			}
			// After the opening quote, before the "/".
			return spliceAt(inner, 1, r.proxyPrefixB)
		})
	})
}

// rewriteModuleImports rewrites ES module import/export specifiers so the
// browser's module loader fetches chunks through the proxy. Unlike fetch/XHR,
// module imports (static and dynamic) use the browser's internal loader which
// cannot be intercepted by the runtime script. Without this rewrite, code-split
// chunks (e.g. Nuxt lazy routes) would be fetched from the wrong origin.
func (r *contentRewriter) rewriteModuleImports(content []byte) []byte {
	// Static: import { x } from '/path', export * from '/path'
	content = r.prefixPathGroup(content, esStaticImportPattern)
	// Side-effect: import '/polyfill.js'
	content = r.prefixPathGroup(content, esSideEffectPattern)
	// Dynamic: import('/chunk.js')
	content = r.prefixPathGroup(content, esDynImportPattern)
	return content
}

// prefixPathGroup puts the proxy prefix in front of capture group 2 of
// every match of re. Each pattern used with it holds its root-relative
// path in that group. The position comes from the pattern, never from a
// search for "/" or a quote inside the match, which can find an earlier
// one. A match that already holds a proxy path is left alone.
func (r *contentRewriter) prefixPathGroup(content []byte, re *regexp.Regexp) []byte {
	return re.ReplaceAllFunc(content, func(match []byte) []byte {
		if bytes.Contains(match, proxyPathPrefixB) {
			return match
		}
		loc := re.FindSubmatchIndex(match)
		if len(loc) < 6 || loc[4] < 0 {
			return match
		}
		return spliceAt(match, loc[4], r.proxyPrefixB)
	})
}

// rewriteCSSImports rewrites CSS @import statements, both direct and url() forms.
func (r *contentRewriter) rewriteCSSImports(result []byte) []byte {
	// @import "/styles.css" or @import '/styles.css'
	result = r.prefixPathGroup(result, cssImportPattern)
	// @import url("/styles.css") or @import url('/styles.css')
	return r.prefixPathGroup(result, cssImportUrlPattern)
}

// rewriteSVGHrefs rewrites SVG use/image href and xlink:href attributes.
func (r *contentRewriter) rewriteSVGHrefs(result []byte) []byte {
	return r.prefixPathGroup(result, svgHrefPattern)
}

// rewriteMetaRefresh rewrites URLs in <meta http-equiv="refresh" content="5;url=/path">.
// The Refresh response header is handled separately by rewriteLocationHeaders; this
// catches the equivalent <meta> tag in HTML where the URL is embedded in the content
// attribute value after ";url=".
func (r *contentRewriter) rewriteMetaRefresh(result []byte) []byte {
	return r.prefixPathGroup(result, metaRefreshPattern)
}

// rewriteCookie rewrites Set-Cookie attributes for proxy compatibility:
// - Path: rewritten to use the proxy prefix
// - Domain: stripped (cookie defaults to proxy host)
// - Secure: stripped when frontend is HTTP
// - SameSite: Strict downgraded to Lax (Strict is too restrictive through proxy)
func (r *contentRewriter) rewriteCookie(setCookie string, secure bool) string {
	parts := strings.Split(setCookie, ";")
	filtered := parts[:0] // reuse backing array
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		lower := strings.ToLower(trimmed)

		// Strip Domain — cookie should default to the proxy host
		if strings.HasPrefix(lower, "domain=") {
			continue
		}

		// Strip Secure when frontend is HTTP
		if lower == "secure" && !secure {
			continue
		}

		// Downgrade SameSite=Strict to Lax
		if strings.HasPrefix(lower, "samesite=") {
			if strings.EqualFold(trimmed[9:], "Strict") {
				filtered = append(filtered, " SameSite=Lax")
				continue
			}
			filtered = append(filtered, part)
			continue
		}

		// Rewrite Path (existing logic)
		if strings.HasPrefix(lower, "path=") {
			path := trimmed[5:]
			if r.targetPath != "" && strings.HasPrefix(path, r.targetPath) {
				path = r.proxyPrefix + strings.TrimPrefix(path, r.targetPath)
				if path == r.proxyPrefix {
					path = r.proxyPrefix + "/"
				}
			} else if strings.HasPrefix(path, "/") && !strings.HasPrefix(path, r.proxyPrefix) {
				path = r.proxyPrefix + path
			}
			filtered = append(filtered, " Path="+path)
			continue
		}

		filtered = append(filtered, part)
	}
	return strings.Join(filtered, ";")
}

// NewReverseProxyHandler creates a new reverse proxy handler.
// proxyTimeout is the global timeout for proxied HTTP requests (e.g. "30s").
// Optional ReverseProxyOptions control cross-cutting behavior such as
// stripping the Muximux session cookie from outgoing requests.
func NewReverseProxyHandler(apps []config.AppConfig, proxyTimeout string, opts ...ReverseProxyOptions) *ReverseProxyHandler {
	timeout, err := time.ParseDuration(proxyTimeout)
	if err != nil || timeout <= 0 {
		timeout = 30 * time.Second
	}

	var opt ReverseProxyOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	h := &ReverseProxyHandler{
		routes:            make(map[string]*proxyRoute),
		timeout:           timeout,
		sessionCookieName: opt.SessionCookieName,
	}
	h.RebuildRoutes(apps)
	return h
}

// RebuildRoutes rebuilds proxy routes from the current app config.
// This is called after config changes to pick up new/changed/removed proxy apps.
func (h *ReverseProxyHandler) RebuildRoutes(apps []config.AppConfig) {
	h.mu.RLock()
	cookieName := h.sessionCookieName
	h.mu.RUnlock()

	newRoutes := make(map[string]*proxyRoute)
	for i := range apps {
		if !apps[i].Proxy || !apps[i].Enabled {
			continue
		}
		route := buildSingleProxyRoute(&apps[i], h.timeout, cookieName)
		if route != nil {
			newRoutes[route.slug] = route
		}
	}

	h.mu.Lock()
	h.routes = newRoutes
	h.mu.Unlock()

	slugs := make([]string, 0, len(newRoutes))
	for slug := range newRoutes {
		slugs = append(slugs, slug)
	}
	logging.Info("Proxy routes rebuilt", "source", "proxy", "routes", slugs)
}

// buildSingleProxyRoute creates a proxyRoute for a single app config.
// Returns nil if the app URL is invalid or already uses a proxy path.
// sessionCookieName, when non-empty, is the Muximux session cookie name that
// must be stripped from outgoing Cookie headers before forwarding.
func buildSingleProxyRoute(app *config.AppConfig, timeout time.Duration, sessionCookieName string) *proxyRoute {
	targetURL, err := url.Parse(app.URL)
	if err != nil {
		return nil
	}

	// Skip apps that already use a proxy path (to avoid loops)
	if strings.HasPrefix(app.URL, proxyPathPrefix) {
		return nil
	}

	slug := Slugify(app.Name)
	proxyPrefix := proxyPathPrefix + slug
	targetPath := targetURL.Path
	if targetPath == "" {
		targetPath = "/"
	}

	// Per-app TLS verification: nil (default) = skip, explicit false = verify
	skipTLS := app.ProxySkipTLSVerify == nil || *app.ProxySkipTLSVerify

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: skipTLS, //nolint:gosec // configurable per-app
		},
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true, // we handle content encoding in rewriteResponseBody
	}

	rewriter := newContentRewriter(proxyPrefix, targetPath, targetURL.Host)

	appName := app.Name
	forwarded := app.ForwardedOrDefault()
	director := buildDirector(proxyPrefix, targetPath, targetURL, app.ProxyHeaders, sessionCookieName, forwarded)
	proxy := &httputil.ReverseProxy{
		// Rewrite rather than Director: with Director, ReverseProxy appended
		// the client IP to X-Forwarded-For itself after setProxyHeaders had
		// already done so, so backends saw the address twice, and it did so
		// even with forwarded_headers off, so that option never actually
		// withheld the header. Rewrite hands us an outbound request with the
		// inbound X-Forwarded-* removed and adds nothing on its own. When
		// forwarding is on we carry the inbound chain back over first, so
		// setProxyHeaders appends exactly once and an upstream proxy's
		// X-Forwarded-Proto survives; when it is off, nothing is sent.
		Rewrite: func(pr *httputil.ProxyRequest) {
			if forwarded {
				for _, h := range []string{headerXForwardedFor, "X-Forwarded-Host", "X-Forwarded-Proto"} {
					if v := pr.In.Header.Get(h); v != "" {
						pr.Out.Header.Set(h, v)
					}
				}
			}
			director(pr.Out)
		},
		ModifyResponse: createModifyResponse(proxyPrefix, targetPath, rewriter), //nolint:bodyclose // response body managed by httputil.ReverseProxy
		Transport:      transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// httputil.ReverseProxy's default ErrorHandler is net/http's
			// "Bad Gateway" with no log line. Emit a structured audit
			// entry so an operator can correlate 502s with the backend
			// that produced them (findings.md H15).
			logging.From(r.Context()).Warn("Reverse proxy error",
				"source", "proxy",
				"app", appName,
				"target", targetURL.String(),
				"path", r.URL.Path,
				"error", err,
			)
			respondError(w, r, http.StatusBadGateway, errBadGateway)
		},
	}

	return &proxyRoute{
		name:              app.Name,
		slug:              slug,
		proxyPrefix:       proxyPrefix,
		targetURL:         targetURL,
		targetPath:        targetPath,
		skipTLSVerify:     skipTLS,
		timeout:           timeout,
		proxy:             proxy,
		rewriter:          rewriter,
		customHeaders:     app.ProxyHeaders,
		sessionCookieName: sessionCookieName,
		forwardedHeaders:  app.ForwardedOrDefault(),
		minRole:           app.MinRole,
		allowedGroups:     append([]string(nil), app.AllowedGroups...),
		access: config.AppAccessConfig{
			Roles: append([]string(nil), app.Access.Roles...),
			Users: append([]string(nil), app.Access.Users...),
		},
	}
}

// buildDirector creates the Director function for a reverse proxy that rewrites
// incoming request paths from the proxy prefix to the backend target.
// customHeaders are injected into every proxied request. sessionCookieName,
// when non-empty, is removed from the outgoing Cookie header so the Muximux
// session identifier is never leaked to the backend.
// expandHeaderValue substitutes the supported identity variables in a
// custom proxy-header value with the authenticated user's details, so an
// operator can forward identity to a backend (e.g. `X-Forwarded-User:
// ${user}`). Supported: ${user} (username), ${role}, ${email},
// ${display_name}, ${groups} (comma-joined). An unauthenticated request
// (auth.method=none) expands them to empty. Substituted values are
// stripped of CR/LF/NUL so a crafted IdP claim can't inject a header or
// smuggle a request. Unknown ${vars} are left untouched (a visible typo,
// not a silent empty). The backend must only trust these headers from
// Muximux.
func expandHeaderValue(value string, user *auth.User) string {
	if !strings.Contains(value, "${") {
		return value
	}
	// Map each canonical placeholder name to the user's value. Keyed by the
	// same config.IdentityPlaceholders list the config loader reserves from
	// env expansion, so the set the proxy substitutes cannot drift from the
	// set config protects. A nil user (auth.method=none) leaves the map
	// empty, so every placeholder expands to "".
	vals := map[string]string{}
	if user != nil {
		vals["user"] = sanitizeHeaderValue(user.Username)
		vals["role"] = sanitizeHeaderValue(user.Role)
		vals["email"] = sanitizeHeaderValue(user.Email)
		vals["display_name"] = sanitizeHeaderValue(user.DisplayName)
		vals["groups"] = sanitizeHeaderValue(strings.Join(user.Groups, ","))
	}
	args := make([]string, 0, len(config.IdentityPlaceholders)*2)
	for _, name := range config.IdentityPlaceholders {
		args = append(args, "${"+name+"}", vals[name])
	}
	return strings.NewReplacer(args...).Replace(value)
}

// sanitizeHeaderValue strips characters that would let a value break out
// of its header (CR/LF) or terminate the field (NUL).
func sanitizeHeaderValue(v string) string {
	if !strings.ContainsAny(v, "\r\n\x00") {
		return v
	}
	return strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(v)
}

// refererFromDashboard reports whether a request's Referer comes from
// the dashboard's own origin. Browsers say so directly in Sec-Fetch-Site.
// Without that header (older browsers, scripts) the Referer's host must
// match the Host the request was sent to, or X-Forwarded-Host when a
// reverse proxy in front of Muximux rewrote Host. A cross-site page cannot
// set either header on a request it makes.
func refererFromDashboard(req *http.Request, referer, dashboardHost string) bool {
	switch req.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
		return true
	case "":
		// fall through to the host check
	default: // same-site, cross-site, none
		return false
	}
	u, err := url.Parse(referer)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, dashboardHost) {
		return true
	}
	if fwd := strings.TrimSpace(strings.Split(req.Header.Get("X-Forwarded-Host"), ",")[0]); fwd != "" {
		return strings.EqualFold(u.Host, fwd)
	}
	return false
}

func buildDirector(proxyPrefix, targetPath string, targetURL *url.URL, customHeaders map[string]string, sessionCookieName string, forwardedHeaders bool) func(*http.Request) {
	// Precompute whether any custom-header value uses an identity
	// template, so the common (static-header) path never touches the
	// request context.
	customHeadersTemplated := false
	for _, v := range customHeaders {
		if strings.Contains(v, "${") {
			customHeadersTemplated = true
			break
		}
	}

	return func(req *http.Request) {
		// The Host the browser addressed, before it is pointed at the
		// backend below.
		dashboardHost := req.Host

		req.URL.Path = resolveBackendRequestPath(stripProxyPrefix(req.URL.Path, proxyPrefix), targetPath)
		req.URL.Scheme = targetURL.Scheme
		req.URL.Host = targetURL.Host

		if forwardedHeaders {
			setProxyHeaders(req)
		}
		stripSessionCookie(req, sessionCookieName)
		// A proxied app is same-origin with the dashboard, so cookie mitigations
		// for cross-site framing (SameSite=None, Partitioned) are unnecessary and
		// counterproductive: Mealie 3.25 sends this hint from any frame and then
		// asks Starlette for a partitioned cookie, which its Python 3.12 image
		// cannot produce, so every login from a frame over HTTPS answered 500.
		// Without the hint it issues an ordinary SameSite=Lax cookie, which is
		// exactly right for a first-party frame.
		req.Header.Del("X-Mealie-Embedded")

		// Inject per-app custom headers (e.g., Authorization, X-Api-Key).
		// Values may reference the authenticated user via ${user}/${role}/
		// ${email}/${display_name}/${groups} to forward identity to the
		// backend (proxy-auth pattern). The user is fetched once, only when
		// a template is actually used.
		var hdrUser *auth.User
		if customHeadersTemplated {
			hdrUser = auth.GetUserFromContext(req.Context())
		}
		for k, v := range customHeaders {
			req.Header.Set(k, expandHeaderValue(v, hdrUser))
		}

		req.Host = targetURL.Host
		req.Header.Set("Accept-Encoding", "gzip, identity")

		// Strip the Origin header entirely. The proxy makes a server-to-server
		// request where CORS is irrelevant, and backends with no CORS config
		// (e.g. Spring Security) reject ANY request bearing an Origin header
		// with 403 — regardless of method. CSRF protection for frameworks that
		// check Origin (Django, Rails, .NET) is covered by the Referer header,
		// which is rewritten below to match the backend host.
		req.Header.Del("Origin")
		if referer := req.Header.Get("Referer"); referer != "" {
			// Only a Referer from the dashboard itself is rewritten. One
			// from another site is dropped: rewritten, it would carry the
			// backend's own host and pass the backend's Referer-based
			// CSRF check for a cross-site request.
			if !refererFromDashboard(req, referer, dashboardHost) {
				req.Header.Del("Referer")
			} else if u, err := url.Parse(referer); err == nil {
				u.Scheme = targetURL.Scheme
				u.Host = targetURL.Host
				u.Path = strings.TrimPrefix(u.Path, proxyPrefix)
				if u.Path == "" {
					u.Path = "/"
				}
				u.Path = resolveBackendRequestPath(u.Path, targetPath)
				req.Header.Set("Referer", u.String())
			}
		}
	}
}

// documentDir returns the directory portion of a document path, with a
// trailing slash, suitable for a <base href>. "/" and "/docs/" both yield
// "/docs/"-style results: "/docs/page.html" -> "/docs/", "/" -> "/".
func documentDir(docPath string) string {
	if docPath == "" {
		return "/"
	}
	return docPath[:strings.LastIndexByte(docPath, '/')+1]
}

// proxyFacingDocPath recovers the proxy-facing request path of a proxied
// document from its backend response. At ModifyResponse time resp.Request.URL
// holds the backend path (target-prefixed), so for a subpath-mounted app the
// target prefix is stripped back off to get the path the browser requested
// under /proxy/{slug}. Returns "/" when the path is empty or the request is
// absent.
func proxyFacingDocPath(resp *http.Response, targetPath string) string {
	if resp == nil || resp.Request == nil || resp.Request.URL == nil {
		return "/"
	}
	p := resp.Request.URL.Path
	if trimmed := strings.TrimSuffix(targetPath, "/"); trimmed != "" {
		p = strings.TrimPrefix(p, trimmed)
	}
	if p == "" {
		return "/"
	}
	return p
}

// resolveBackendRequestPath joins the request path with the target path.
// When the app is mounted at a subpath (targetPath != "/"), its entire tree
// - including its own /api routes - lives under that prefix, so every path is
// prefixed. A root-mounted app (targetPath "" or "/") is returned unchanged.
func resolveBackendRequestPath(reqPath, targetPath string) string {
	trimmedTargetPath := strings.TrimSuffix(targetPath, "/")
	if trimmedTargetPath == "" {
		return reqPath
	}

	if strings.HasPrefix(reqPath, "/") {
		return trimmedTargetPath + reqPath
	}
	return trimmedTargetPath + "/" + reqPath
}

func createModifyResponse(proxyPrefix, targetPath string, rewriter *contentRewriter) func(*http.Response) error {
	return func(resp *http.Response) error {
		// Remove headers that prevent iframe embedding or restrict features inside it
		resp.Header.Del("X-Frame-Options")
		resp.Header.Del("Content-Security-Policy")
		resp.Header.Del("Permissions-Policy")

		rewriteLocationHeaders(resp, proxyPrefix, targetPath, rewriter.targetHost)
		rewriteCookieHeaders(resp, rewriter)
		rewriteLinkHeaders(resp, proxyPrefix)

		return rewriteResponseBody(resp, rewriter)
	}
}

// rewriteLocationHeaders rewrites Location, Content-Location, and Refresh headers
// so that redirects point through the proxy path.
func rewriteLocationHeaders(resp *http.Response, proxyPrefix, targetPath, targetHost string) {
	if location := resp.Header.Get("Location"); location != "" {
		location = rewriteLocation(location, proxyPrefix, targetPath, targetHost)
		resp.Header.Set("Location", location)
	}

	if contentLoc := resp.Header.Get("Content-Location"); contentLoc != "" {
		contentLoc = rewriteLocation(contentLoc, proxyPrefix, targetPath, targetHost)
		resp.Header.Set("Content-Location", contentLoc)
	}

	if refresh := resp.Header.Get("Refresh"); refresh != "" {
		if idx := strings.Index(strings.ToLower(refresh), "url="); idx != -1 {
			urlPart := strings.TrimSpace(refresh[idx+4:])
			urlPart = rewriteLocation(urlPart, proxyPrefix, targetPath, targetHost)
			resp.Header.Set("Refresh", refresh[:idx+4]+urlPart)
		}
	}
}

// rewriteCookieHeaders rewrites Set-Cookie attributes for proxy compatibility.
func rewriteCookieHeaders(resp *http.Response, rewriter *contentRewriter) {
	cookies := resp.Header.Values(headerSetCookie)
	if len(cookies) == 0 {
		return
	}

	// Determine if the frontend connection is secure (HTTPS). The client
	// scheme is stamped into the request context by ResolveClientIP, which
	// is the only path that validates X-Forwarded-Proto against the set of
	// trusted proxies. Falling back to X-Forwarded-Proto here would let a
	// direct-HTTP client set Secure=true on proxied cookies just by sending
	// the header, locking the cookies out of their own browser.
	secure := false
	if resp.Request != nil {
		switch {
		case resp.Request.TLS != nil:
			secure = true
		case auth.ClientSchemeFromContext(resp.Request.Context()) == "https":
			secure = true
		}
	}

	resp.Header.Del(headerSetCookie)
	for _, cookie := range cookies {
		rewritten := rewriter.rewriteCookie(cookie, secure)
		resp.Header.Add(headerSetCookie, rewritten)
	}
}

// rewriteLinkHeaders rewrites Link headers (preload, prefetch) to use the proxy prefix.
func rewriteLinkHeaders(resp *http.Response, proxyPrefix string) {
	linkHeaders := resp.Header.Values("Link")
	if len(linkHeaders) == 0 {
		return
	}
	resp.Header.Del("Link")
	for _, link := range linkHeaders {
		rewritten := linkPathPattern.ReplaceAllStringFunc(link, func(match string) string {
			if strings.Contains(match, proxyPathPrefix) {
				return match
			}
			path := match[1 : len(match)-1]
			return "<" + proxyPrefix + path + ">"
		})
		resp.Header.Add("Link", rewritten)
	}
}

// interceptorScript returns a <script> tag that patches fetch, XMLHttpRequest,
// WebSocket, EventSource, and DOM element property setters to rewrite root-relative
// URLs through the proxy prefix. Property setters (img.src, etc.) provide synchronous
// rewriting so the browser never sees the wrong URL, preserving normal event chains
// and animations. A MutationObserver serves as fallback for innerHTML/parser cases.
// It also overrides window.parent and window.top to point back to the iframe's own
// window, so proxied apps cannot detect they are embedded and their libraries
// (e.g. MooTools/MochaUI) do not call methods on the Muximux host window.
func (r *contentRewriter) interceptorScript() []byte {
	// The proxy prefix is derived from slugified app names (alphanumeric + hyphens),
	// so it's safe to embed directly in a JavaScript string literal.
	return []byte(`<script data-muximux-proxy>(function(){` +
		// P must be declared first — used by the window isolation check below.
		`var P="` + r.proxyPrefix + `";` +
		// Isolate window.parent/top so the proxied app thinks it is top-level,
		// preventing crashes when libraries (e.g. MochaUI) call methods on the
		// Muximux host window. However, if the parent is WITHIN the same proxy
		// app (e.g. qBittorrent's download dialog in a MochaUI sub-iframe),
		// keep window.parent intact so internal parent-child communication works.
		// window.top is always overridden to prevent any frame from reaching the
		// Muximux host.
		`try{if(window.parent!==window){` +
		`var _ip=false;` +
		`try{_ip=window.parent.location.pathname.indexOf(P)===0}catch(e){}` +
		`if(_ip){` +
		// Parent is within same proxy app — keep window.parent, override only window.top
		`try{if(window.top!==window.parent)Object.defineProperty(window,"top",{value:window.parent,configurable:true})}` +
		`catch(e){Object.defineProperty(window,"top",{value:window.parent,configurable:true})}` +
		`}else{` +
		// Parent is the Muximux host (or cross-origin) — isolate completely
		`Object.defineProperty(window,"parent",{value:window,configurable:true});` +
		`Object.defineProperty(window,"top",{value:window,configurable:true})}` +
		`}}catch(e){}` +
		// Save history API originals before any patching — used for initial strip,
		// pushState/replaceState overrides, and the popstate listener.
		`var _hps=history.pushState,_hrs=history.replaceState;` +
		// Try to override Location.prototype getters so SPA code sees clean
		// paths (without the proxy prefix) at all times. If the pathname getter
		// patch succeeds (_pG=true), the replaceState strip and popstate handler
		// become unnecessary: the actual URL keeps the proxy prefix (correct for
		// server reload) while getters transparently strip it.
		`var _pG=false;` +
		`try{var _pD=Object.getOwnPropertyDescriptor(Location.prototype,"pathname");` +
		`if(_pD&&_pD.get&&_pD.configurable){Object.defineProperty(Location.prototype,"pathname",` +
		`{get:function(){var v=_pD.get.call(this);if(v===P)return"/";` +
		`if(v.indexOf(P+"/")===0)return v.slice(P.length);return v},` +
		`set:_pD.set,enumerable:_pD.enumerable,configurable:true});_pG=true}}catch(e){}` +
		// Override href getter to return URL without proxy prefix, and setter
		// to add the prefix (best-effort — non-configurable in some browsers).
		`try{var _hD=Object.getOwnPropertyDescriptor(Location.prototype,"href");` +
		`if(_hD&&_hD.get&&_hD.configurable){Object.defineProperty(Location.prototype,"href",` +
		`{get:function(){var v=_hD.get.call(this);` +
		`var pn=_pD?_pD.get.call(this):"";` +
		`if(pn===P)return v.replace(P,"/");` +
		`if(pn.indexOf(P+"/")===0)return v.replace(P,"");` +
		`return v},` +
		`set:function(v){_hD.set.call(this,R(""+v))},` +
		`enumerable:_hD.enumerable,configurable:true})}}catch(e){}` +
		// Override toString to match the patched href getter.
		`Location.prototype.toString=function(){return this.href};` +
		// Override document.URL and document.documentURI to match patched href,
		// so frameworks reading these see the clean URL too.
		`try{var _dU=Object.getOwnPropertyDescriptor(Document.prototype,"URL");` +
		`if(_dU&&_dU.get&&_dU.configurable){Object.defineProperty(Document.prototype,"URL",` +
		`{get:function(){return location.href},enumerable:_dU.enumerable,configurable:true})}}catch(e){}` +
		`try{var _dI=Object.getOwnPropertyDescriptor(Document.prototype,"documentURI");` +
		`if(_dI&&_dI.get&&_dI.configurable){Object.defineProperty(Document.prototype,"documentURI",` +
		`{get:function(){return location.href},enumerable:_dI.enumerable,configurable:true})}}catch(e){}` +
		// Fallback: strip the proxy prefix from the initial URL via replaceState.
		// Skipped when getter patches succeeded (_pG=true) since those
		// transparently strip the prefix on every read.
		`if(!_pG){var _il=location.pathname;` +
		`if(_il===P||_il.indexOf(P+"/")===0){` +
		`_hrs.call(history,history.state,"",(_il.slice(P.length)||"/")+location.search+location.hash)}}` +
		// R(u) rewrites root-relative, relative, and same-origin absolute URLs
		// to go through the proxy. Protocol-relative URLs (//host) and scheme
		// URIs (data:, javascript:, mailto:, etc.) are left untouched.
		`function R(u){` +
		`if(u instanceof URL)u=u.href;` +
		`if(typeof u!=="string")return u;` +
		// Muximux's own Appearance API is the one root path a proxied app
		// means to reach on Muximux, not on its backend (see apps.md >
		// Appearance API). Leave it, and its same-origin absolute form,
		// alone.
		`if(u==="/api/appearance"||u.indexOf("/api/appearance?")===0)return u;` +
		`try{var _ap=new URL(u);if(_ap.host===location.host&&_ap.pathname==="/api/appearance")return u}catch(e){}` +
		`if(u[0]==="/"&&u[1]!=="/"&&!u.startsWith(P+"/")&&u!==P)return P+u;` +
		`try{var p=new URL(u);if(p.host===location.host&&!p.pathname.startsWith(P+"/")&&p.pathname!==P){p.pathname=P+p.pathname;return p.href}}catch(e){}` +
		`if(u&&u[0]!=="#"&&u[0]!=="?"&&u[0]!=="/"&&u.indexOf(":")===-1)return P+"/"+u;` +
		`return u}` +
		// Patch history.pushState/replaceState to add the proxy prefix so that
		// "Reload frame" requests the correct /proxy/slug/... URL from the server.
		// When Location getters can't be patched (Chrome — non-configurable), the
		// proxy prefix added by R() makes location.pathname return the prefixed path.
		// Framework routers (Vue Router, React Router) that read location.pathname
		// during initialization would then fail to match routes ("Page not found").
		// Fix: immediately re-strip the prefix after each pushState/replaceState
		// so the URL the app reads back is always clean. The guard stays on for
		// the life of the document: an earlier version switched it off at the
		// window load event and restored the prefix, on the assumption that
		// routers only navigate during init. Apps whose first navigation waits
		// on a network round trip (an auth check, a config fetch) navigate
		// after load; React Router reads window.location back after its own
		// replaceState, saw /proxy/slug/login, matched no route and redirected
		// again, growing ?next= until the URL was megabytes (Dispatcharr).
		// The cost is that the address at rest lacks the prefix, so a full
		// document load of the frame (browser reload, history traversal to an
		// evicted entry, a navigation the patches below cannot intercept)
		// reaches the Muximux shell instead of the proxy. The shell detects
		// that case from the iframe's window.name and bounces the frame back to
		// /proxy/slug/<path>; see web/src/lib/frameRescue.ts.
		`var _sR=!_pG,_skip=false;` +
		`function _S(){var p=location.pathname;` +
		`if(p===P||p.indexOf(P+"/")===0){` +
		`_skip=true;_hrs.call(history,history.state,"",(p.slice(P.length)||"/")+location.search+location.hash);_skip=false}}` +
		`history.pushState=function(s,t,u){if(u!=null)u=R(""+u);var r=_hps.call(this,s,t,u);if(_sR)_S();return r};` +
		`history.replaceState=function(s,t,u){if(u!=null)u=R(""+u);var r=_hrs.call(this,s,t,u);if(_sR)_S();return r};` +
		// On back/forward, strip the prefix before the SPA's popstate handler
		// reads location.pathname. Skipped when getter patches succeeded (_pG)
		// since the pathname getter already strips transparently.
		`if(!_pG){window.addEventListener("popstate",function(){` +
		`var p=location.pathname;` +
		`if(p===P||p.indexOf(P+"/")===0){` +
		`_skip=true;_hrs.call(history,history.state,"",(p.slice(P.length)||"/")+location.search+location.hash);_skip=false}` +
		`},true)}` +
		// Patch location.assign/replace so programmatic navigation goes through
		// the proxy. The originals are read from the instance: assign, replace
		// and reload are unforgeable own properties of location in every
		// engine, so Location.prototype.assign is undefined and the prototype
		// patch below is only reached where an engine exposes them there.
		`var _la=location.assign;` +
		`Location.prototype.assign=function(u){return _la.call(this,R(u))};` +
		`var _lr=location.replace;` +
		`Location.prototype.replace=function(u){return _lr.call(this,R(u))};` +
		// When the href setter can't be patched (Chrome — non-configurable),
		// location.href = "/path" navigates without the proxy prefix.
		// Use the Navigation API (Chrome 102+) to intercept and redirect these.
		// Skipped when getter patches succeeded (_pG) since the setter patch
		// also succeeded and handles this. Skips form submissions (e.formData)
		// to avoid turning POSTs into GETs. The _skip flag prevents this handler
		// from interfering with our own internal replaceState calls (_S and
		// popstate handler) which strip the proxy prefix — the Navigation API
		// fires synchronously during replaceState and would otherwise block the
		// URL change via preventDefault.
		// Same-document navigations (pushState/replaceState/hash changes) are
		// left alone: the shim's own strip calls are among them, and redirecting
		// one would turn it into a real navigation and loop. Only cross-document
		// loads (location.href, reload, link clicks) are redirected. Reloads
		// keep replace semantics so the frame's history does not gain an entry.
		// Since the address at rest has no prefix, an in-frame reload takes
		// this path.
		`if(!_pG&&window.navigation){window.navigation.addEventListener("navigate",function(e){` +
		`if(_skip||e.destination.sameDocument||!e.canIntercept||!e.cancelable||e.formData)return;` +
		`try{var u=new URL(e.destination.url);` +
		`if(u.host===location.host&&!u.pathname.startsWith(P+"/")&&u.pathname!==P){` +
		`e.preventDefault();var rep=e.navigationType==="reload"||e.navigationType==="replace";` +
		`(rep?_lr:_la).call(location,P+u.pathname+u.search+u.hash)}}catch(ex){}})}` +
		// Patch window.open so popups/new-tab navigations go through the proxy
		`var _wo=window.open;` +
		`window.open=function(u){var a=[].slice.call(arguments);if(typeof a[0]==="string")a[0]=R(a[0]);return _wo.apply(this,a)};` +
		// Patch navigator.sendBeacon so analytics/logging requests are proxied
		`var _sb=navigator.sendBeacon;` +
		`if(_sb){navigator.sendBeacon=function(u,d){return _sb.call(this,R(u),d)}}` +
		// Patch fetch() — handle string URLs, Request objects, and URL objects
		`var _F=window.fetch;` +
		`window.fetch=function(i,o){` +
		`if(typeof i==="string")i=R(i);` +
		`else if(i instanceof URL)i=R(i.href);` +
		`else if(i instanceof Request){var n=R(i.url);if(n!==i.url)i=new Request(n,i)}` +
		`return _F.call(this,i,o)};` +
		// Patch XMLHttpRequest.open()
		`var _X=XMLHttpRequest.prototype.open;` +
		`XMLHttpRequest.prototype.open=function(){var a=[].slice.call(arguments);a[1]=R(a[1]);return _X.apply(this,a)};` +
		// Patch WebSocket constructor
		`var _W=window.WebSocket;` +
		`window.WebSocket=function(u,p){return p!==void 0?new _W(R(u),p):new _W(R(u))};` +
		`window.WebSocket.prototype=_W.prototype;` +
		`window.WebSocket.CONNECTING=_W.CONNECTING;window.WebSocket.OPEN=_W.OPEN;` +
		`window.WebSocket.CLOSING=_W.CLOSING;window.WebSocket.CLOSED=_W.CLOSED;` +
		// Patch EventSource constructor
		`var _E=window.EventSource;` +
		`if(_E){window.EventSource=function(u,c){return new _E(R(u),c)};` +
		`window.EventSource.prototype=_E.prototype;` +
		`window.EventSource.CONNECTING=_E.CONNECTING;window.EventSource.OPEN=_E.OPEN;window.EventSource.CLOSED=_E.CLOSED}` +
		// Block service worker registration from proxied apps — their SWs would
		// register under Muximux's origin and intercept unrelated requests.
		`if(navigator.serviceWorker){` +
		`navigator.serviceWorker.register=function(){return Promise.resolve()};` +
		`try{navigator.serviceWorker.getRegistrations().then(function(r){r.forEach(function(reg){` +
		`if(reg.scope.indexOf(P)!==-1)reg.unregister()})})}catch(e){}}` +
		// Patch Worker/SharedWorker constructors so worker scripts load through the
		// proxy. Without this, new Worker('/worker.js') loads from the Muximux origin.
		// Workers do not run this interceptor: the proxy prepends the worker
		// prelude to worker scripts it serves (Sec-Fetch-Dest: worker), but a
		// worker started from a blob: URL never passes through the proxy. Read
		// the blob's source (a synchronous same-document read of local data)
		// and start the worker from a new blob with the prelude in front,
		// restating "use strict" when the source's directive prologue has it
		// (_us, the same scanner the proxy uses server-side). Any failure
		// (revoked blob, unexpected status) falls back to the original blob,
		// and a replacement blob whose worker failed to start is revoked.
		// SharedWorker blobs are left alone: a fresh blob URL per construction
		// would stop instances sharing one worker.
		`var WP=` + r.workerPreludeJSLiteral() + `;` +
		`var _us=` + jsUseStrictScanner + `;` +
		`var _Wk=window.Worker;` +
		`if(_Wk){var _wb=function(u,o){var b;try{var x=new XMLHttpRequest();_X.call(x,"GET",u,false);x.send();` +
		`if(x.status!==200)return null;var s=x.responseText;` +
		`var d=_us(s)?'"use strict";':"";` +
		`b=URL.createObjectURL(new Blob([d,WP,"\n",s],{type:"text/javascript"}));` +
		`var w=o!==void 0?new _Wk(b,o):new _Wk(b);setTimeout(function(){URL.revokeObjectURL(b)},60000);return w}` +
		`catch(e){if(b)URL.revokeObjectURL(b);return null}};` +
		`window.Worker=function(u,o){if(u instanceof URL)u=u.href;` +
		`if(typeof u==="string"){if(u.slice(0,5)==="blob:"){var w=_wb(u,o);if(w)return w}else u=R(u)}` +
		`return o!==void 0?new _Wk(u,o):new _Wk(u)};` +
		`window.Worker.prototype=_Wk.prototype}` +
		`var _SW=window.SharedWorker;` +
		`if(_SW){window.SharedWorker=function(u,o){` +
		`if(typeof u==="string")u=R(u);else if(u instanceof URL)u=R(u.href);` +
		`return o!==void 0?new _SW(u,o):new _SW(u)};` +
		`window.SharedWorker.prototype=_SW.prototype}` +
		// Patch Audio constructor so new Audio('/sound.mp3') loads through the proxy.
		// The HTMLMediaElement.src setter (via W) catches audio.src = url, but the
		// constructor argument bypasses it.
		`var _Au=window.Audio;` +
		`if(_Au){window.Audio=function(u){return typeof u==="string"?new _Au(R(u)):new _Au};` +
		`window.Audio.prototype=_Au.prototype}` +
		// Shim the Notifications API so proxied apps can show notifications
		// despite the browser's cross-origin iframe restriction. Calls are
		// forwarded to Muximux via postMessage; Muximux's notification bridge
		// shows the notification under its top-level origin. Requires
		// allow_notifications: true on the app config. Apps that use the
		// standard new Notification(title, {body}) API work without code changes.
		//
		// Permission state is synced from the top-level Muximux window via a
		// postMessage handshake rather than hardcoded to "granted". The shim
		// starts at "default", queries the parent on load, and forwards any
		// requestPermission() call to the parent so the real browser prompt
		// shows up at Muximux's top-level origin.
		`try{` +
		`var _fakePerm="default";var _permResolvers=[];` +
		`var _fakeN=function(t,o){` +
		`o=o||{};` +
		`window.parent.postMessage({type:"muximux:notify",title:t,body:o.body,tag:o.tag},"*");` +
		`this.title=t;this.body=o.body||"";this.tag=o.tag||"";` +
		`this.close=function(){};this.addEventListener=function(){};this.removeEventListener=function(){};` +
		`};` +
		`Object.defineProperty(_fakeN,"permission",{get:function(){return _fakePerm},configurable:true});` +
		`_fakeN.requestPermission=function(cb){` +
		`var p=new Promise(function(r){_permResolvers.push(r)});` +
		`window.parent.postMessage({type:"muximux:notify-request-permission"},"*");` +
		`if(typeof cb==="function")p.then(cb);return p};` +
		`_fakeN.maxActions=0;` +
		`window.addEventListener("message",function(e){` +
		`if(!e.data||e.data.type!=="muximux:notify-permission")return;` +
		`if(e.source!==window.parent)return;` +
		`var p=e.data.permission;` +
		`if(p==="granted"||p==="denied"||p==="default"){` +
		`_fakePerm=p;` +
		`while(_permResolvers.length){var r=_permResolvers.shift();try{r(p)}catch(err){}}}});` +
		`Object.defineProperty(window,"Notification",{value:_fakeN,writable:true,configurable:true});` +
		`window.parent.postMessage({type:"muximux:notify-query-permission"},"*")` +
		`}catch(e){}` +
		// Namespace localStorage and sessionStorage so each proxied app gets
		// isolated storage, preventing key collisions across apps sharing the
		// same origin. Keys are prefixed with the proxy path (e.g.
		// "/proxy/mealie::token"). Uses ES6 Proxy when available so property
		// access syntax (localStorage["key"] = val) also works.
		`var _ls=window.localStorage,_ss=window.sessionStorage;` +
		`function NS(s){` +
		`var px=P+"::";` +
		`var m={` +
		`getItem:function(k){return s.getItem(px+k)},` +
		`setItem:function(k,v){s.setItem(px+k,""+v)},` +
		`removeItem:function(k){s.removeItem(px+k)},` +
		`clear:function(){var r=[];for(var i=0;i<s.length;i++){var k=s.key(i);` +
		`if(k&&k.indexOf(px)===0)r.push(k)}for(var j=0;j<r.length;j++)s.removeItem(r[j])},` +
		`key:function(n){var c=0;for(var i=0;i<s.length;i++){var k=s.key(i);` +
		`if(k&&k.indexOf(px)===0){if(c===n)return k.slice(px.length);c++}}return null}};` +
		`if(typeof Proxy==="undefined")return m;` +
		`return new Proxy(m,{` +
		`get:function(t,p){` +
		`if(p==="length"){var c=0;for(var i=0;i<s.length;i++)if((s.key(i)||"").indexOf(px)===0)c++;return c}` +
		`if(p in t)return t[p];` +
		`if(typeof p!=="string")return void 0;` +
		`return s.getItem(px+p)},` +
		`set:function(t,p,v){s.setItem(px+p,""+v);return true},` +
		`deleteProperty:function(t,p){s.removeItem(px+p);return true},` +
		`has:function(t,p){return p==="length"||p in t||s.getItem(px+p)!==null},` +
		`ownKeys:function(){var r=[];for(var i=0;i<s.length;i++){var k=s.key(i);` +
		`if(k&&k.indexOf(px)===0)r.push(k.slice(px.length))}return r},` +
		`getOwnPropertyDescriptor:function(t,p){` +
		`var v=s.getItem(px+p);if(v!==null)return{value:v,writable:true,enumerable:true,configurable:true};` +
		`return void 0}` +
		`})}` +
		`try{Object.defineProperty(window,"localStorage",{value:NS(_ls),configurable:true})}catch(e){}` +
		`try{Object.defineProperty(window,"sessionStorage",{value:NS(_ss),configurable:true})}catch(e){}` +
		// Property setter overrides for synchronous URL rewriting on DOM elements.
		// When an SPA sets img.src = "/photo/...", the setter intercepts it and
		// rewrites the URL BEFORE the browser starts loading, preserving the normal
		// load event chain and any animations (e.g. opacity fade-in).
		`function W(C,a){` +
		`var d=Object.getOwnPropertyDescriptor(C.prototype,a);` +
		`if(!d||!d.set)return;` +
		`Object.defineProperty(C.prototype,a,{get:d.get,set:function(v){d.set.call(this,R(v))},enumerable:d.enumerable,configurable:d.configurable})}` +
		`W(HTMLImageElement,"src");W(HTMLScriptElement,"src");W(HTMLSourceElement,"src");W(HTMLMediaElement,"src");W(HTMLVideoElement,"poster");` +
		`W(HTMLIFrameElement,"src");W(HTMLLinkElement,"href");W(HTMLAnchorElement,"href");W(HTMLBaseElement,"href");W(HTMLFormElement,"action");` +
		`W(HTMLObjectElement,"data");W(HTMLButtonElement,"formAction");W(HTMLInputElement,"formAction");` +
		// srcset property setter — parses comma-separated "url descriptor" pairs
		// and rewrites each URL via R(). W() can't handle this because srcset
		// contains multiple URLs, not a single value.
		`var _srs=Object.getOwnPropertyDescriptor(HTMLImageElement.prototype,"srcset");` +
		`if(_srs&&_srs.set){Object.defineProperty(HTMLImageElement.prototype,"srcset",` +
		`{get:_srs.get,set:function(v){if(typeof v==="string"){` +
		`var ps=v.split(","),c=false;` +
		`for(var i=0;i<ps.length;i++){var t=ps[i].trim();if(!t)continue;` +
		`var sp=t.indexOf(" "),u=sp>0?t.substring(0,sp):t,rest=sp>0?t.substring(sp):"";` +
		`var n=R(u);if(n!==u){ps[i]=(i?" ":"")+n+rest;c=true}}` +
		`if(c)v=ps.join(",")}` +
		`_srs.set.call(this,v)},enumerable:_srs.enumerable,configurable:true})}` +
		// MutationObserver as fallback for elements created via innerHTML/parser
		// where property setters don't fire. Only rewrites if URL isn't already prefixed.
		`var urlAttrs={"src":1,"poster":1,"href":1,"action":1,"data":1,"formaction":1};` +
		// Patch setAttribute so that libraries using el.setAttribute("src", url)
		// (instead of el.src = url) get synchronous URL rewriting. Without this,
		// only the MutationObserver catches setAttribute calls — but it fires
		// asynchronously, too late for <script> elements that start loading the
		// moment they're added to the DOM. This fixes MooTools/qBittorrent.
		`var _sA=Element.prototype.setAttribute;` +
		`Element.prototype.setAttribute=function(n,v){` +
		`if(urlAttrs[n.toLowerCase()]&&typeof v==="string")v=R(v);` +
		`return _sA.call(this,n,v)};` +
		// Patch CSSStyleSheet.insertRule to rewrite url() references in CSS rules.
		// CSS-in-JS libraries (styled-components, emotion) use insertRule to inject
		// styles with background-image, @font-face src, etc.
		`var _iR=CSSStyleSheet.prototype.insertRule;` +
		`CSSStyleSheet.prototype.insertRule=function(){` +
		`var a=[].slice.call(arguments);` +
		`if(typeof a[0]==="string")a[0]=a[0].replace(/url\(\s*(['"]?)([^)'"]+)\1\s*\)/g,` +
		`function(_,q,u){return"url("+q+R(u)+q+")"});` +
		`return _iR.apply(this,a)};` +
		// Patch insertAdjacentHTML for synchronous URL fixing. The original
		// inserts HTML into the DOM, then we immediately fixEl() the parent's
		// new children. This closes the same async gap as the setAttribute patch:
		// <script> elements start loading the moment they enter the DOM.
		`var _iAH=Element.prototype.insertAdjacentHTML;` +
		`Element.prototype.insertAdjacentHTML=function(pos,html){` +
		`_iAH.call(this,pos,html);` +
		`var lp=pos.toLowerCase(),t=lp==="beforebegin"||lp==="afterend"?this.parentElement:this;` +
		`if(t)fixEl(t)};` +
		`function fixAttr(el,a){var v=el.getAttribute(a);if(v){var n=R(v);if(n!==v)el.setAttribute(a,n)}}` +
		// fixSrcset rewrites each URL in a srcset attribute (comma-separated "url descriptor" pairs)
		`function fixSrcset(el){` +
		`var v=el.getAttribute("srcset");if(!v)return;` +
		`var changed=false,parts=v.split(",");` +
		`for(var i=0;i<parts.length;i++){var t=parts[i].trim();if(!t)continue;` +
		`var sp=t.indexOf(" "),url=sp>0?t.substring(0,sp):t,rest=sp>0?t.substring(sp):"";` +
		`var n=R(url);if(n!==url){parts[i]=(i?" ":"")+n+rest;changed=true}}` +
		`if(changed)el.setAttribute("srcset",parts.join(","))}` +
		`function fixEl(el){` +
		`if(el.nodeType!==1)return;` +
		`for(var a in urlAttrs){if(el.hasAttribute&&el.hasAttribute(a))fixAttr(el,a)}` +
		`if(el.hasAttribute&&el.hasAttribute("srcset"))fixSrcset(el);` +
		`var ch=el.querySelectorAll("[src],[poster],[href],[srcset],[action],[data],[formaction]");` +
		`for(var i=0;i<ch.length;i++){for(var a in urlAttrs){if(ch[i].hasAttribute(a))fixAttr(ch[i],a)}` +
		`if(ch[i].hasAttribute("srcset"))fixSrcset(ch[i])}}` +
		`new MutationObserver(function(muts){` +
		`for(var i=0;i<muts.length;i++){var m=muts[i];` +
		`if(m.type==="childList"){for(var j=0;j<m.addedNodes.length;j++)fixEl(m.addedNodes[j])}` +
		`else if(m.type==="attributes"){if(urlAttrs[m.attributeName])fixAttr(m.target,m.attributeName);` +
		`else if(m.attributeName==="srcset")fixSrcset(m.target)}}` +
		`}).observe(document,{childList:true,subtree:true,attributes:true,attributeFilter:["src","poster","href","srcset","action","data","formaction"]});` +
		// Chrome may freeze document.timeline in iframes, leaving Web Animations
		// (like Plex's opacity fade-in) stuck indefinitely. Periodic scan detects
		// loaded images with opacity stuck at 0, cancels their frozen animations,
		// and forces them visible. Self-disables after 30s to avoid unnecessary work.
		`var fixT=0;` +
		`var fixI=setInterval(function(){` +
		`fixT+=200;` +
		`var imgs=document.querySelectorAll("img");` +
		`for(var i=0;i<imgs.length;i++){var t=imgs[i];` +
		`if(t.complete&&t.naturalWidth>0&&t.style.opacity==="0"){` +
		`if(t.getAnimations){var a=t.getAnimations();for(var j=0;j<a.length;j++)a[j].cancel()}` +
		`t.style.opacity="1"}}` +
		`if(fixT>=30000)clearInterval(fixI)` +
		`},200);` +
		`})()</script>`)
}

// injectInterceptor injects the runtime URL interceptor script into an HTML document,
// right after the opening <head> tag so it runs before any other scripts.
// It only injects into a document-level <head> — not one that appears inside a
// <script> block (e.g., an HTML string in a JS template literal). Injecting into
// script-embedded <head> corrupts the JavaScript: the interceptor's regex
// backreferences (\1) become illegal octal escapes inside template strings.
//
// When the document has no <base> tag, a <base href="/proxy/slug/"> is injected
// before the interceptor script. On Chrome, Location.prototype.pathname is
// non-configurable so the interceptor must strip the proxy prefix from the URL
// via replaceState (_S). Without <base>, relative resource URLs (css/style.css,
// scripts/app.js) resolve against the stripped "/" instead of the proxy prefix,
// causing 404s for apps like qBittorrent that use relative paths throughout.
// docPath is the proxy-facing request path of the document being served
// (after the /proxy/{slug} prefix is stripped, before the backend target path
// is applied), e.g. "/" or "/docs/page.html". It anchors the injected <base>
// at the document's own directory so relative assets on non-root pages resolve
// correctly even after the interceptor strips the proxy prefix from the URL.
func (r *contentRewriter) injectInterceptor(content []byte, docPath string) []byte {
	// <head> always lives at the top of valid HTML (and the spec requires
	// <base> to live inside <head> too), so a 4KB window covers every
	// real document. A page that buries <head> past 4KB is returned
	// unmodified.
	const headSearchBound = 4096
	bound := len(content)
	if bound > headSearchBound {
		bound = headSearchBound
	}
	// ASCII only: bytes.ToLower can change the length of non-ASCII text
	// (and of invalid UTF-8), and insertPos must be an offset in content.
	lower := asciiLower(content[:bound])
	insertPos := headInsertPos(lower)
	if insertPos < 0 {
		return content
	}
	// Inject <base> tag if the document doesn't already have one.
	// This anchors relative URL resolution so that apps using relative
	// paths (href="css/style.css") load correctly even after _S() strips
	// the proxy prefix from the document URL. The base is anchored at the
	// document's own directory (not the proxy root) so relative assets on
	// non-root pages resolve under the right directory rather than the
	// proxy root.
	// docPath is derived from the request URL path, so it is
	// attacker-influenced; HTML-escape the href value so a path containing
	// a quote or angle bracket cannot break out of the attribute and inject
	// markup. Proxied content shares the Muximux origin, so an unescaped
	// path here would be reflected XSS.
	var baseTag []byte
	if !bytes.Contains(lower, []byte("<base ")) && !bytes.Contains(lower, []byte("<base>")) {
		baseTag = []byte(`<base href="` + html.EscapeString(r.proxyPrefix+documentDir(docPath)) + `">`)
	}

	return bytes.Join([][]byte{content[:insertPos], baseTag, r.interceptorScript(), content[insertPos:]}, nil)
}

// asciiLower returns a copy of b with A-Z in lower case. Every other byte
// stays as it is, so an offset in the copy is the same offset in b.
func asciiLower(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

// headInsertPos returns the offset just after the document's <head> start
// tag, or -1 when the document does not open with one. lower is the
// lowercased start of the document.
//
// It reads the document from its first byte and accepts only what may
// come before <head>: white space, comments, the doctype, an XML
// declaration, the <html> start tag, <meta> and <link> tags, and complete
// <script>, <style> and <title> elements. It
// stops at anything else. A search for the text "<head" would also find
// it inside an attribute value or in text, and a script inserted there
// ends that attribute and turns the rest of it into markup.
func headInsertPos(lower []byte) int {
	i := 0
	if bytes.HasPrefix(lower, []byte("\xef\xbb\xbf")) {
		i = 3
	}
	for i < len(lower) {
		rest := lower[i:]
		switch {
		case isASCIISpace(rest[0]):
			i++
		case bytes.HasPrefix(rest, []byte("<!--")):
			end := bytes.Index(rest[4:], []byte("-->"))
			if end < 0 {
				return -1
			}
			i += 4 + end + 3
		case bytes.HasPrefix(rest, []byte("<!")), bytes.HasPrefix(rest, []byte("<?")):
			end := bytes.IndexByte(rest, '>')
			if end < 0 {
				return -1
			}
			i += end + 1
		case hasTagName(rest, "html"):
			end := tagEnd(rest)
			if end < 0 {
				return -1
			}
			i += end
		case hasTagName(rest, "head"):
			end := tagEnd(rest)
			if end < 0 {
				return -1
			}
			return i + end
		case hasTagName(rest, "meta"), hasTagName(rest, "link"):
			// Metadata before the head tag. The parser has opened the
			// head already; the page still means its own tag.
			end := tagEnd(rest)
			if end < 0 {
				return -1
			}
			i += end
		case hasTagName(rest, "script"), hasTagName(rest, "style"), hasTagName(rest, "title"):
			end := rawTextBlockEnd(rest)
			if end < 0 {
				return -1
			}
			i += end
		default:
			return -1
		}
	}
	return -1
}

// rawTextBlockEnd returns the offset just after the end tag of the script,
// style or title element at the start of b, or -1.
//
// A script that holds "<!--" and then "<script" may be in the state where
// its first "</script>" does not end it. This code does not follow those
// states; it gives up, and the page gets no interceptor.
func rawTextBlockEnd(b []byte) int {
	open := tagEnd(b)
	if open < 0 {
		return -1
	}
	name := b[1:]
	for n, c := range name {
		if c == '>' || c == '/' || isASCIISpace(c) {
			name = name[:n]
			break
		}
	}
	// The end tag is "</name" followed by white space, "/" or ">", so
	// "</stylesheet" does not end a style element.
	endTag := append([]byte("</"), name...)
	closing := -1
	for from := open; ; {
		at := bytes.Index(b[from:], endTag)
		if at < 0 {
			return -1
		}
		after := from + at + len(endTag)
		if after < len(b) && (b[after] == '>' || b[after] == '/' || isASCIISpace(b[after])) {
			closing = from + at
			break
		}
		from = after
	}
	body := b[open:closing]
	if comment := bytes.Index(body, []byte("<!--")); comment >= 0 && bytes.Contains(body[comment:], []byte("<script")) {
		return -1
	}
	// Like a start tag, an end tag ends at the first ">" outside quotes.
	closeEnd := tagEnd(b[closing:])
	if closeEnd < 0 {
		return -1
	}
	return closing + closeEnd
}

// hasTagName reports whether b starts with the start tag <name: the name
// followed by white space, "/" or ">", so "<head" does not match "<header".
func hasTagName(b []byte, name string) bool {
	if len(b) < len(name)+2 || b[0] != '<' || !bytes.HasPrefix(b[1:], []byte(name)) {
		return false
	}
	c := b[len(name)+1]
	return c == '>' || c == '/' || isASCIISpace(c)
}

// tagEnd returns the offset just after the ">" that ends the tag at the
// start of b, or -1. A ">" inside a quoted attribute value does not end
// the tag.
func tagEnd(b []byte) int {
	var quote byte
	for i := 1; i < len(b); i++ {
		c := b[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i + 1
		}
	}
	return -1
}

// maxRewriteSize is the maximum response body size (50 MB) that will be buffered
// for URL rewriting. Text responses larger than this stream through unmodified to
// avoid excessive memory use. In practice, HTML/CSS/JS are rarely this large.
// A var (not const) only so tests can lower it without allocating 50 MB.
var maxRewriteSize int64 = 50 * 1024 * 1024

// maxPooledBodyBufSize caps which read buffers go back into the
// pool. Without this, a single oversized response (e.g. a big
// Sonarr/Radarr bundle) would leave a multi-megabyte buffer
// permanently parked in the pool, hogging memory for every
// subsequent small request that picks it up. Standard pattern;
// net/http applies the same trick internally.
const maxPooledBodyBufSize = 1 << 20 // 1 MiB

// bodyReadBufPool reuses the read-into buffer in
// rewriteResponseBody. The buffer is only used to slurp the
// upstream body so the rewriter can scan it; the rewriter
// produces an independent []byte that escapes to the response, so
// returning the buffer to the pool after rewriting is safe and
// doesn't risk data races with the bytes.Reader wrapper that
// ships to the client.
var bodyReadBufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// rewriteResponseBody reads, decompresses (if gzipped), rewrites, and replaces the
// response body for content types that need URL rewriting (HTML, CSS, JS, JSON, XML).
// Binary content types and responses exceeding maxRewriteSize are streamed through
// without buffering.
type encodingKind int

const (
	encodingIdentity encodingKind = iota // no encoding / "identity": rewrite as plaintext
	encodingGzip                         // a single gzip layer: decompress then rewrite
	encodingOther                        // anything else, or layered: forward untouched
)

// contentEncodingKind classifies a Content-Encoding header for rewriting.
// Comparison is case-insensitive and by the whole value, not a substring:
// a layered/multi-value encoding like "gzip, br" is encodingOther because
// it is not a single gzip layer we can safely decode.
func contentEncodingKind(ce string) encodingKind {
	ce = strings.TrimSpace(ce)
	if ce == "" || strings.EqualFold(ce, "identity") {
		return encodingIdentity
	}
	// "x-gzip" is a legacy alias for gzip with an identical wire format, so
	// gzip.NewReader decodes it. Treat it as gzip so an old backend that
	// still emits it gets its HTML decompressed and path-rewritten rather
	// than forwarded un-rewritten. Note "x-compress"/"compress" (LZW) is a
	// different format Go cannot decode, so it stays encodingOther.
	if strings.EqualFold(ce, "gzip") || strings.EqualFold(ce, "x-gzip") {
		return encodingGzip
	}
	return encodingOther
}

func rewriteResponseBody(resp *http.Response, rewriter *contentRewriter) error {
	contentType := resp.Header.Get(headerContentType)
	if !shouldRewriteContent(contentType) {
		return nil
	}

	// Skip rewriting for responses that declare a size larger than the limit.
	if resp.ContentLength > maxRewriteSize {
		return nil
	}

	// A non-gzip Content-Encoding (br, deflate, zstd, ...) can't be decoded
	// here. Rewriting would run the regexes over compressed bytes (a no-op)
	// and then strip the Content-Encoding header off a still-compressed
	// body -- garbage to the browser. We only ask backends for `gzip,
	// identity`, but one that ignores Accept-Encoding could still send
	// another; forward it untouched rather than corrupt it.
	//
	// The check is by exact (case-insensitive) encoding, not a substring:
	// a layered/multi-value encoding like "gzip, br" is NOT a single gzip
	// layer and must be forwarded untouched, not fed to gzip.NewReader.
	ceKind := contentEncodingKind(resp.Header.Get(headerContentEncoding))
	if ceKind == encodingOther {
		return nil
	}

	orig := resp.Body
	var reader io.Reader = orig
	isGzipped := ceKind == encodingGzip

	// When gzipped, tee the compressed bytes as we decompress. If the
	// decompressed body turns out to exceed the rewrite limit we forward
	// the ORIGINAL compressed stream verbatim: the compressed bytes the
	// gzip reader already consumed live in compressedSeen, the rest stays
	// unread in orig, and the two concatenate to the exact original stream.
	var compressedSeen *bytes.Buffer
	if isGzipped {
		compressedSeen = &bytes.Buffer{}
		gzReader, err := gzip.NewReader(io.TeeReader(orig, compressedSeen))
		if err != nil {
			// Surface decode failures so ReverseProxy's ErrorHandler can
			// return a clean 502 rather than forwarding a partially-
			// consumed body as "success" (findings.md H15).
			return fmt.Errorf("proxy: gzip open: %w", err)
		}
		reader = gzReader
		defer gzReader.Close()
	}

	// Cap the decompressed size so an upstream sending an enormous
	// Content-Encoding: gzip payload cannot expand into multi-GB of
	// allocated memory and OOM the process (findings.md H16). The +1 lets
	// us distinguish "exactly at the limit" from "definitely over".
	limited := io.LimitReader(reader, maxRewriteSize+1)

	// Read upstream body into a pooled buffer. The rewriter produces
	// an independent []byte (every rewrite path allocates fresh), so
	// once we've finished rewriting we can release the buffer back
	// to the pool without aliasing risk. orig is NOT closed yet: on the
	// over-limit path below we still need to forward its unread remainder.
	buf := bodyReadBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if _, err := buf.ReadFrom(limited); err != nil {
		bodyReadBufPool.Put(buf)
		return fmt.Errorf("proxy: read body: %w", err)
	}
	body := buf.Bytes()

	// releaseBuf returns the read buffer to the pool when safe.
	// "Safe" means after any retained body slices have been copied
	// out. Capped to maxPooledBodyBufSize so a single oversized
	// response doesn't park megabytes in the pool indefinitely.
	releaseBuf := func() {
		if buf.Cap() <= maxPooledBodyBufSize {
			bodyReadBufPool.Put(buf)
		}
	}

	// Over the rewrite limit (chunked/gzipped responses whose full size
	// isn't known up front from Content-Length). Forward the WHOLE
	// original stream unmodified rather than truncating it to the first
	// maxRewriteSize bytes. The prefix already read is spliced back in
	// front of orig's unread remainder; headers (Content-Encoding,
	// Content-Length) are left untouched so the framing stays valid.
	if int64(len(body)) > maxRewriteSize {
		var prefix []byte
		if isGzipped {
			prefix = make([]byte, compressedSeen.Len())
			copy(prefix, compressedSeen.Bytes())
		} else {
			prefix = make([]byte, len(body))
			copy(prefix, body)
		}
		releaseBuf()
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(prefix), orig), orig}
		return nil
	}

	// Under the limit: the buffer holds the entire body, so the original
	// upstream reader can be closed now.
	orig.Close()

	lowerContentType := strings.ToLower(contentType)
	isHTML := strings.Contains(lowerContentType, "text/html")

	// Only HTML and CSS need full static path rewriting — they're rendered directly
	// by the browser. All other content types (JS, JSON, XML) are consumed
	// programmatically by the SPA; rewriting paths in API data causes double-prefixing
	// when the SPA embeds those paths in new URLs (e.g. Plex photo transcode).
	// The runtime interceptor handles outgoing requests for those content types.
	var rewritten []byte
	if isHTML || strings.Contains(lowerContentType, "text/css") {
		rewritten = rewriter.rewrite(body)
	} else {
		rewritten = rewriter.rewriteScript(body)
		if strings.Contains(lowerContentType, "javascript") {
			// The same script URL can be loaded as a page script and as a
			// worker; only the worker copy gets the prelude, so caches must
			// keep the two apart.
			resp.Header.Add("Vary", "Sec-Fetch-Dest")
			if isWorkerScriptRequest(resp.Request) {
				rewritten = rewriter.prependWorkerPrelude(rewritten)
			}
		}
	}

	// Inject runtime URL interceptor for HTML responses so SPAs that construct
	// API URLs dynamically (fetch, XHR, WebSocket) route through the proxy.
	if isHTML {
		rewritten = rewriter.injectInterceptor(rewritten, proxyFacingDocPath(resp, rewriter.targetPath))
	}

	// Rewriter allocates fresh slices, so `rewritten` doesn't alias
	// the pooled buffer - safe to release now.
	releaseBuf()

	resp.Body = io.NopCloser(bytes.NewReader(rewritten))
	resp.ContentLength = int64(len(rewritten))
	resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
	resp.Header.Del(headerContentEncoding)

	// Strip caching validators — the body was modified by URL rewriting
	// and/or interceptor injection, so the original ETag and Last-Modified
	// no longer describe this response. Without this, browsers cache the
	// rewritten body keyed to the original ETag and get false 304s.
	resp.Header.Del("ETag")
	resp.Header.Del("Last-Modified")

	return nil
}

func rewriteLocation(location, proxyPrefix, targetPath, targetHost string) string {
	// Handle absolute URLs pointing to the target server
	// e.g., http://192.0.2.10:32400/web/index.html -> /proxy/plex/index.html
	location = resolveAbsoluteLocation(location, targetHost)

	// Skip if already rewritten or not a path
	if !strings.HasPrefix(location, "/") || strings.HasPrefix(location, proxyPathPrefix) {
		return location
	}

	return rewritePathWithTarget(location, proxyPrefix, targetPath)
}

// resolveAbsoluteLocation converts an absolute URL to a path if it points to the target host.
// Returns the original location unchanged if it's not an absolute URL or points to a different host.
func resolveAbsoluteLocation(location, targetHost string) string {
	if !strings.HasPrefix(location, "http://") && !strings.HasPrefix(location, "https://") {
		return location
	}
	parsed, err := url.Parse(location)
	if err != nil {
		return location
	}
	if parsed.Host != targetHost {
		return location
	}
	result := parsed.Path
	if parsed.RawQuery != "" {
		result += "?" + parsed.RawQuery
	}
	return result
}

// rewritePathWithTarget rewrites a root-relative path, stripping the target path prefix
// if present and prepending the proxy prefix.
func rewritePathWithTarget(location, proxyPrefix, targetPath string) string {
	trimmedTarget := strings.TrimSuffix(targetPath, "/")
	if trimmedTarget != "" && strings.HasPrefix(location, trimmedTarget) {
		remaining := strings.TrimPrefix(location, trimmedTarget)
		if remaining == "" {
			remaining = "/"
		}
		return proxyPrefix + remaining
	}
	return proxyPrefix + location
}

func shouldRewriteContent(contentType string) bool {
	contentType = strings.ToLower(contentType)
	for _, t := range rewriteTypes {
		if strings.Contains(contentType, t) {
			return true
		}
	}
	return false
}

// isWebSocketUpgrade returns true if the request is a WebSocket upgrade.
// The Connection header can be comma-separated (e.g. "keep-alive, Upgrade"),
// so we check whether "upgrade" appears anywhere in it, not as an exact match.
func isWebSocketUpgrade(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") &&
		strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// resolveBackendPath translates a proxy request path to the backend path,
// applying the same logic as the Director (strip prefix, double-prefix, api bypass).
func (route *proxyRoute) resolveBackendPath(reqPath string) string {
	return resolveBackendRequestPath(stripProxyPrefix(reqPath, route.proxyPrefix), route.targetPath)
}

// stripProxyPrefix removes the /proxy/{slug} prefix from a request path,
// and a second copy of it for SPAs that build URLs as urlBase + endpoint
// (double prefixing). Each strip happens only at a segment boundary: the
// prefix must be the whole path or be followed by '/'. Stripping a bare
// string prefix turned "/proxy/app/proxy/app../x" into "../x", a dot
// segment that the router's dot-segment guard never saw and that the
// backend then resolved above the app's base path.
func stripProxyPrefix(reqPath, proxyPrefix string) string {
	strip := func(p string) string {
		if p == proxyPrefix {
			return "/"
		}
		if strings.HasPrefix(p, proxyPrefix+"/") {
			return p[len(proxyPrefix):]
		}
		return p
	}
	p := strip(strip(reqPath))
	if p == "" {
		return "/"
	}
	return p
}

// stripSessionCookie removes the named cookie from the outgoing Cookie
// header. Backends must never see the Muximux session identifier: the
// cookie is valid on the Muximux origin with admin privileges and any
// operator of (or attacker between Muximux and) the backend would
// otherwise gain equivalent access.
func stripSessionCookie(r *http.Request, name string) {
	cookies := r.Cookies()
	if len(cookies) == 0 {
		return
	}
	filtered := make([]*http.Cookie, 0, len(cookies))
	for _, c := range cookies {
		// The OIDC binding cookie is Muximux's own too. It is scoped to
		// the sign-in routes, but a browser may still hold one with a
		// wider path; a proxied app must never see it.
		if (name != "" && c.Name == name) || c.Name == auth.OIDCBindingCookie {
			continue
		}
		filtered = append(filtered, c)
	}
	if len(filtered) == len(cookies) {
		return
	}
	if len(filtered) == 0 {
		r.Header.Del("Cookie")
		return
	}
	parts := make([]string, 0, len(filtered))
	for _, c := range filtered {
		parts = append(parts, c.Name+"="+c.Value)
	}
	r.Header.Set("Cookie", strings.Join(parts, "; "))
}

// setProxyHeaders adds standard proxy forwarding headers (X-Forwarded-For,
// X-Forwarded-Host, X-Forwarded-Proto, X-Real-IP) to the request.
func setProxyHeaders(r *http.Request) {
	clientIP := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		clientIP = host
	}

	// X-Forwarded-For: Client IP (append to existing if present)
	if prior := r.Header.Get(headerXForwardedFor); prior != "" {
		r.Header.Set(headerXForwardedFor, prior+", "+clientIP)
	} else {
		r.Header.Set(headerXForwardedFor, clientIP)
	}

	// X-Forwarded-Host: Original host requested by client
	if r.Header.Get("X-Forwarded-Host") == "" {
		r.Header.Set("X-Forwarded-Host", r.Host)
	}

	// X-Forwarded-Proto: Original protocol
	proto := "http"
	if r.TLS != nil {
		proto = "https"
	}
	if r.Header.Get("X-Forwarded-Proto") == "" {
		r.Header.Set("X-Forwarded-Proto", proto)
	}

	// X-Real-IP: Original client IP (commonly used by nginx)
	if r.Header.Get("X-Real-IP") == "" {
		r.Header.Set("X-Real-IP", clientIP)
	}
}

// dialBackend establishes a TCP connection (plain or TLS) to the backend.
// The WebSocket path used bare net.Dial / tls.Dial before, which hangs
// indefinitely on a dropped SYN-ACK and blocks the hijacked client
// connection right along with it (findings.md H17). Use the route's
// configured proxy timeout as both the connect and TLS handshake
// deadline.
func (route *proxyRoute) dialBackend() (net.Conn, error) {
	targetHost := route.targetURL.Host
	scheme := route.targetURL.Scheme

	timeout := route.timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	if scheme == "https" {
		host := targetHost
		if h, _, splitErr := net.SplitHostPort(targetHost); splitErr == nil {
			host = h
		}
		dialer := &net.Dialer{Timeout: timeout}
		tlsDialer := tls.Dialer{
			NetDialer: dialer,
			Config: &tls.Config{
				ServerName:         host,
				InsecureSkipVerify: route.skipTLSVerify, //nolint:gosec // configurable per-app
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return tlsDialer.DialContext(ctx, "tcp", targetHost)
	}

	// If no port in host, default to 80
	dialHost := targetHost
	if _, _, splitErr := net.SplitHostPort(targetHost); splitErr != nil {
		dialHost = targetHost + ":80"
	}
	return net.DialTimeout("tcp", dialHost, timeout)
}

// buildUpgradeRequest constructs the raw HTTP upgrade request to send to the
// backend. It mirrors the HTTP Director's header policy: the Muximux session
// cookie is stripped from the outgoing Cookie header, and per-app
// ProxyHeaders are injected so backends that expect header-based
// authentication on WebSocket upgrades see the same credentials they see on
// ordinary HTTP requests.
func (route *proxyRoute) buildUpgradeRequest(r *http.Request, backendPath, targetHost string) []byte {
	stripSessionCookie(r, route.sessionCookieName)
	for k, v := range route.customHeaders {
		r.Header.Set(k, v)
	}

	var reqBuf bytes.Buffer
	fmt.Fprintf(&reqBuf, "%s %s HTTP/1.1\r\n", r.Method, backendPath)
	fmt.Fprintf(&reqBuf, "Host: %s\r\n", targetHost)

	// Forward all client headers except Host (already set above).
	// Reject any header value containing CR or LF: writing one verbatim
	// would smuggle extra headers (or a second request body) into the
	// upstream connection. Go's HTTP server normally rejects these at
	// parse time, but that's a brittle single line of defence for a
	// raw-bytes writer like this (findings.md H6).
	for key, values := range r.Header {
		if strings.EqualFold(key, "Host") {
			continue
		}
		if containsCRLF(key) {
			continue
		}
		for _, v := range values {
			if containsCRLF(v) {
				continue
			}
			fmt.Fprintf(&reqBuf, "%s: %s\r\n", key, v)
		}
	}
	reqBuf.WriteString("\r\n")
	return reqBuf.Bytes()
}

// upgradeRequestTarget builds the request-target for the hand-written
// upgrade request from the decoded backend path and the raw query.
//
// The path is decoded (r.URL.Path), so a client's %20, %0d and %0a are
// literal space, CR and LF by now. Written as-is they would end the
// request line early, letting the client add headers and a second request
// for any path and method, past the auth_bypass check that saw only the
// decoded path (GHSA-v2x3-5q4j-25fj). Re-escape it the way
// httputil.ReverseProxy does on the HTTP path (url.URL.EscapedPath on the
// rewritten Path). The raw query is sent as received; the HTTP server has
// already refused raw control characters and spaces in the request line,
// and the final check rejects anything that would still break the line.
func upgradeRequestTarget(decodedPath, rawQuery string) (string, bool) {
	target := (&url.URL{Path: decodedPath}).EscapedPath()
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	if target == "" || target[0] != '/' {
		return "", false
	}
	for i := 0; i < len(target); i++ {
		if c := target[i]; c <= ' ' || c == 0x7f {
			return "", false
		}
	}
	return target, true
}

// containsCRLF reports whether s contains any CR, LF, or NUL byte. These
// are the request-smuggling primitives for anything that writes HTTP
// bytes directly to a socket.
func containsCRLF(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

// forwardUpgradeResponse writes the 101 Switching Protocols response to the client.
//
// Set-Cookie headers from the backend are run through the same path /
// domain / Secure / SameSite rewriter that the HTTP path uses. Without
// this, a backend that sets a cookie on its 101 response (uncommon but
// legal) would land verbatim in the browser, scoped to the Muximux
// origin: it could shadow Muximux session cookies, set Domain values
// that escape the proxy mount, or set Secure=false on an HTTPS-wrapped
// origin (codebase review H3).
//
// Header values that contain CR / LF / NUL are dropped rather than
// emitted, matching the buildUpgradeRequest defence: this is the
// hijacked-conn path, so any unvalidated input becomes part of the
// HTTP byte stream.
func (route *proxyRoute) forwardUpgradeResponse(clientConn net.Conn, resp *http.Response, r *http.Request) error {
	secure := false
	if r != nil {
		switch {
		case r.TLS != nil:
			secure = true
		case auth.ClientSchemeFromContext(r.Context()) == "https":
			secure = true
		}
	}

	logging.From(r.Context()).Debug("Forwarding upgrade response",
		"source", "proxy",
		"app", route.name,
		"secure", secure,
		"set_cookie_count", len(resp.Header.Values(headerSetCookie)))

	var respBuf bytes.Buffer
	fmt.Fprintf(&respBuf, "HTTP/1.1 101 Switching Protocols\r\n")
	for k, vs := range resp.Header {
		isSetCookie := strings.EqualFold(k, headerSetCookie)
		for _, v := range vs {
			if containsCRLF(k) || containsCRLF(v) {
				continue
			}
			out := v
			if isSetCookie && route.rewriter != nil {
				out = route.rewriter.rewriteCookie(v, secure)
				// Re-validate after rewrite: rewriteCookie does
				// not introduce CR/LF today, but if a future
				// change ever produces them on output, we must
				// not write the result to the hijacked conn -
				// CR/LF in a header value is the request-
				// smuggling primitive (review fix L3).
				if containsCRLF(out) {
					continue
				}
			}
			fmt.Fprintf(&respBuf, "%s: %s\r\n", k, out)
		}
	}
	respBuf.WriteString("\r\n")

	_, err := clientConn.Write(respBuf.Bytes())
	return err
}

// bridgeConnections performs bidirectional copy between the client and
// backend, first flushing any data already buffered in either reader.
// When one direction completes (error or EOF) the opposite side is
// closed immediately so its io.Copy unblocks instead of leaking a
// goroutine until the peer eventually times out (findings.md M10).
func (route *proxyRoute) bridgeConnections(clientConn net.Conn, clientBuf *bufio.ReadWriter, backendConn net.Conn, backendBuf *bufio.Reader) {
	var wg sync.WaitGroup
	wg.Add(2)

	// Backend → Client
	go func() {
		defer wg.Done()
		// First drain any data already buffered in the reader
		if backendBuf.Buffered() > 0 {
			buffered, _ := backendBuf.Peek(backendBuf.Buffered())
			_, _ = clientConn.Write(buffered)
			_, _ = backendBuf.Discard(len(buffered))
		}
		_, _ = io.Copy(clientConn, backendConn)
		// Signal the other direction to stop by closing the read side
		// of the client connection. The write side stays open so our
		// own buffered writes drain before teardown.
		_ = clientConn.Close()
	}()

	// Client → Backend
	go func() {
		defer wg.Done()
		// Drain any buffered client data
		if clientBuf.Reader.Buffered() > 0 {
			buffered, _ := clientBuf.Peek(clientBuf.Reader.Buffered())
			_, _ = backendConn.Write(buffered)
			_, _ = clientBuf.Discard(len(buffered))
		}
		_, _ = io.Copy(backendConn, clientConn)
		_ = backendConn.Close()
	}()

	wg.Wait()
}

// handleWebSocket hijacks the client connection and proxies raw WebSocket frames
// to/from the backend. Path rewriting uses the same logic as normal HTTP requests.
func (route *proxyRoute) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	backendPath, ok := upgradeRequestTarget(route.resolveBackendPath(r.URL.Path), r.URL.RawQuery)
	if !ok {
		respondError(w, r, http.StatusBadRequest, "Invalid request path", "source", "proxy", "app", route.name)
		return
	}

	// Dial the backend
	targetHost := route.targetURL.Host
	backendConn, err := route.dialBackend()
	if err != nil {
		respondError(w, r, http.StatusBadGateway, errBadGateway, "source", "proxy", "app", route.name, "target", targetHost, "error", err)
		return
	}
	defer backendConn.Close()

	// Add proxy headers to the original request before forwarding, unless
	// the operator disabled them for this app (backends behind a strict
	// reverse proxy reject X-Forwarded-* from untrusted sources).
	if route.forwardedHeaders {
		setProxyHeaders(r)
	}

	// Send upgrade request to backend
	upgradeReq := route.buildUpgradeRequest(r, backendPath, targetHost)
	if _, err = backendConn.Write(upgradeReq); err != nil {
		respondError(w, r, http.StatusBadGateway, errBadGateway, "source", "proxy", "app", route.name, "error", err)
		return
	}

	// Read the backend's response
	backendBuf := bufio.NewReader(backendConn)
	resp, err := http.ReadResponse(backendBuf, r)
	if err != nil {
		respondError(w, r, http.StatusBadGateway, errBadGateway, "source", "proxy", "app", route.name, "error", err)
		return
	}

	// If backend didn't upgrade, forward the error response as-is
	if resp.StatusCode != http.StatusSwitchingProtocols {
		logging.From(r.Context()).Warn("Backend did not upgrade to WebSocket", "source", "proxy", "app", route.name, "status_code", resp.StatusCode)
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		if resp.Body != nil {
			_, _ = io.Copy(w, resp.Body)
			resp.Body.Close()
		}
		return
	}

	// Hijack the client connection
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		respondError(w, r, http.StatusInternalServerError, "WebSocket not supported", "source", "proxy", "app", route.name)
		return
	}
	clientConn, clientBuf, err := hijacker.Hijack()
	if err != nil {
		logging.From(r.Context()).Error("Failed to hijack client connection", "source", "proxy", "app", route.name, "error", err)
		return
	}
	defer clientConn.Close()

	// Forward the 101 response to the client
	if err = route.forwardUpgradeResponse(clientConn, resp, r); err != nil {
		logging.From(r.Context()).Error("Failed to write upgrade response to client", "source", "proxy", "app", route.name, "error", err)
		return
	}

	// Bidirectional copy: pipe frames between client and backend.
	// If the backend's bufio reader has buffered data (e.g. a frame sent
	// immediately after the handshake), flush it to the client first.
	route.bridgeConnections(clientConn, clientBuf, backendConn, backendBuf)
}

// userMayAccess checks whether the request's authenticated user passes
// the per-app min_role and allowed_groups gates. Admins always pass.
// Unauthenticated requests (auth.method=none) are admitted because the
// route filter cannot enforce a policy without a user; that case is
// the operator's responsibility.
func (route *proxyRoute) userMayAccess(r *http.Request) bool {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		// auth.method=none, or middleware short-circuited. The
		// outer middleware decides whether to allow this; if it
		// reached us, we honor that.
		return true
	}
	if user.Role == auth.RoleAdmin {
		return true
	}
	if route.minRole != "" && !auth.HasMinRole(user.Role, route.minRole) {
		return false
	}
	if len(route.allowedGroups) > 0 {
		if !userInAnyGroup(user.Groups, route.allowedGroups) {
			return false
		}
	}
	return route.access.Allows(user.Username, user.Role)
}

// userInAnyGroup reports whether any of the user's groups is in the
// allowed-groups list, case-insensitively (mirrors the OIDC and
// forward-auth admin-group matching style).
func userInAnyGroup(userGroups, allowed []string) bool {
	for _, ug := range userGroups {
		for _, ag := range allowed {
			if strings.EqualFold(ug, ag) {
				return true
			}
		}
	}
	return false
}

// ServeHTTP handles proxy requests
func (h *ReverseProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, proxyPathPrefix)
	parts := strings.SplitN(path, "/", 2)
	slug := parts[0]

	if slug == "" {
		respondError(w, r, http.StatusBadRequest, "Invalid proxy path")
		return
	}

	h.mu.RLock()
	route, exists := h.routes[slug]
	h.mu.RUnlock()

	if !exists {
		respondError(w, r, http.StatusNotFound, "App not found: "+slug)
		return
	}

	// Access control: the apps list returned to non-admin users is
	// already filtered by min_role and allowed_groups in the API
	// layer, but the proxy data path is what actually serves the
	// backend. Without this gate, a non-admin who learns the slug of
	// an admin-only app could reach it via /proxy/{slug}/, with
	// session cookies and any configured proxy_headers attached.
	// Admins bypass both gates by role; the API layer's sanitiser
	// and this proxy gate must agree. (codebase review C1)
	if !route.userMayAccess(r) {
		respondError(w, r, http.StatusForbidden, "Forbidden", "source", "proxy", "app", slug, "path", r.URL.Path)
		return
	}

	logging.From(r.Context()).Debug("Proxying request", "source", "proxy", "app", slug, "method", r.Method, "path", r.URL.Path)

	// WebSocket upgrade requests use hijack-based proxying
	if isWebSocketUpgrade(r) {
		logging.From(r.Context()).Debug("WebSocket upgrade detected", "source", "proxy", "app", slug)
		route.handleWebSocket(w, r)
		return
	}

	// Extend the server's WriteTimeout for proxied responses — proxied apps
	// may stream large files or have slow backends that exceed the default 15s.
	// The deadline is reset on every write/flush (see deadlineResettingWriter)
	// so it bounds idle time between writes rather than total response duration.
	// Without the reset, a long-lived stream (SSE, live logs, slow downloads)
	// is severed the moment h.timeout elapses even while data is still flowing.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(h.timeout))

	// Roll the READ deadline the same way for the request body, so a large
	// upload proxied through here isn't severed by the server's absolute
	// ReadTimeout while it keeps making progress (a stalled upload still
	// times out after timeout of silence). The deadline is set lazily on
	// the first body read and cleared on EOF, so it never lingers to sever
	// a slow streaming RESPONSE that follows an empty or fully-read body.
	// Non-proxy endpoints keep the server's absolute ReadTimeout.
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &deadlineResettingBody{ReadCloser: r.Body, rc: rc, timeout: h.timeout}
	}

	route.proxy.ServeHTTP(&deadlineResettingWriter{ResponseWriter: w, rc: rc, timeout: h.timeout}, r)
}

// deadlineResettingBody wraps the proxied request body and pushes the
// connection read deadline forward by timeout on every Read, turning the
// server's absolute ReadTimeout into a per-read idle deadline for uploads
// (the read-side analog of deadlineResettingWriter).
type deadlineResettingBody struct {
	io.ReadCloser
	rc      *http.ResponseController
	timeout time.Duration
}

func (d *deadlineResettingBody) Read(p []byte) (int, error) {
	_ = d.rc.SetReadDeadline(time.Now().Add(d.timeout))
	n, err := d.ReadCloser.Read(p)
	if err != nil {
		// Body fully read (EOF) or errored: drop the read deadline so it
		// can't sever the slow streaming RESPONSE that may follow.
		_ = d.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

// deadlineResettingWriter wraps the proxy ResponseWriter and pushes the
// connection write deadline forward by timeout on every Write and Flush. This
// turns the absolute deadline set before ServeHTTP into a per-write idle
// deadline: a backend that keeps streaming within timeout never trips it,
// while a genuinely stalled backend is still cut after timeout of silence.
// Unwrap lets http.ResponseController reach the underlying writer for any
// capability this wrapper does not implement. WebSocket upgrades bypass this
// path entirely (handled via hijack before the wrapper is constructed).
type deadlineResettingWriter struct {
	http.ResponseWriter
	rc      *http.ResponseController
	timeout time.Duration
}

func (d *deadlineResettingWriter) Write(p []byte) (int, error) {
	_ = d.rc.SetWriteDeadline(time.Now().Add(d.timeout))
	return d.ResponseWriter.Write(p)
}

func (d *deadlineResettingWriter) Flush() {
	_ = d.rc.SetWriteDeadline(time.Now().Add(d.timeout))
	_ = d.rc.Flush()
}

func (d *deadlineResettingWriter) Unwrap() http.ResponseWriter {
	return d.ResponseWriter
}

// HasRoutes returns true if there are any proxy routes configured
func (h *ReverseProxyHandler) HasRoutes() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.routes) > 0
}

// GetRoutes returns a list of configured proxy slugs
func (h *ReverseProxyHandler) GetRoutes() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	routes := make([]string, 0, len(h.routes))
	for slug := range h.routes {
		routes = append(routes, slug)
	}
	return routes
}

// Slugify is defined in api.go
