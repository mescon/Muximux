package handlers

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1" //nolint:gosec // SHA-1 required by RFC 6455 WebSocket handshake
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mescon/muximux/v3/internal/auth"
	"github.com/mescon/muximux/v3/internal/config"
)

// TestContentRewriter tests URL rewriting in HTML/CSS/JS content
func TestContentRewriter(t *testing.T) {
	tests := []struct {
		name        string
		proxyPrefix string
		targetPath  string
		targetHost  string
		input       string
		expected    string
	}{
		{
			name:        "rewrite absolute URL with target host",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			targetHost:  "192.0.2.100",
			input:       `<a href="http://192.0.2.100/admin/settings">`,
			expected:    `<a href="/proxy/app/settings">`,
		},
		{
			name:        "rewrite absolute URL without target path",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			targetHost:  "192.0.2.100",
			input:       `<a href="http://192.0.2.100/other/path">`,
			expected:    `<a href="/proxy/app/other/path">`,
		},
		{
			name:        "rewrite target path in href",
			proxyPrefix: "/proxy/pihole",
			targetPath:  "/admin",
			targetHost:  "",
			input:       `<a href="/admin/settings">`,
			expected:    `<a href="/proxy/pihole/settings">`,
		},
		{
			name:        "rewrite target path exact match",
			proxyPrefix: "/proxy/pihole",
			targetPath:  "/admin",
			targetHost:  "",
			input:       `<a href="/admin">`,
			expected:    `<a href="/proxy/pihole">`,
		},
		{
			name:        "rewrite root-relative path",
			proxyPrefix: "/proxy/sonarr",
			targetPath:  "",
			targetHost:  "",
			input:       `<link href="/Content/styles.css">`,
			expected:    `<link href="/proxy/sonarr/Content/styles.css">`,
		},
		{
			name:        "rewrite src attribute",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<script src="/js/app.js"></script>`,
			expected:    `<script src="/proxy/app/js/app.js"></script>`,
		},
		{
			name:        "rewrite CSS url()",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `background: url("/images/bg.png")`,
			expected:    `background: url("/proxy/app/images/bg.png")`,
		},
		{
			name:        "rewrite JS string literal",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			targetHost:  "",
			input:       `fetch("/admin/api/data")`,
			expected:    `fetch("/proxy/app/api/data")`,
		},
		{
			name:        "don't double-rewrite already proxied paths",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<a href="/proxy/app/page">`,
			expected:    `<a href="/proxy/app/page">`,
		},
		{
			name:        "rewrite base href",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			targetHost:  "",
			input:       `<base href="/admin/">`,
			expected:    `<base href="/proxy/app/">`,
		},
		{
			name:        "rewrite data attributes",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<div data-url="/api/endpoint">`,
			expected:    `<div data-url="/proxy/app/api/endpoint">`,
		},
		{
			name:        "handle app without subpath (like Sonarr)",
			proxyPrefix: "/proxy/sonarr",
			targetPath:  "/",
			targetHost:  "192.0.2.42:8989",
			input:       `<link rel="icon" href="/Content/Images/Icons/favicon.png">`,
			expected:    `<link rel="icon" href="/proxy/sonarr/Content/Images/Icons/favicon.png">`,
		},
		{
			name:        "rewrite JSON urlBase empty string",
			proxyPrefix: "/proxy/sonarr",
			targetPath:  "",
			targetHost:  "",
			input:       `{"urlBase": "", "version": "1.0"}`,
			expected:    `{"urlBase": "/proxy/sonarr", "version": "1.0"}`,
		},
		{
			name:        "preserve JSON apiRoot path (interceptor handles API calls)",
			proxyPrefix: "/proxy/sonarr",
			targetPath:  "",
			targetHost:  "",
			input:       `{"apiRoot": "/api/v3", "urlBase": ""}`,
			expected:    `{"apiRoot": "/api/v3", "urlBase": "/proxy/sonarr"}`,
		},
		{
			name:        "preserve JSON generic path keys (interceptor handles API calls)",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `{"redirectUrl": "/login", "assetsPath": "/static/assets"}`,
			expected:    `{"redirectUrl": "/login", "assetsPath": "/static/assets"}`,
		},
		{
			name:        "rewrite JS urlBase assignment",
			proxyPrefix: "/proxy/sonarr",
			targetPath:  "",
			targetHost:  "",
			input:       `window.Sonarr = { urlBase: '' };`,
			expected:    `window.Sonarr = { urlBase: '/proxy/sonarr' };`,
		},
		{
			name:        "skip _baseHref in minified Angular code",
			proxyPrefix: "/proxy/ups",
			targetPath:  "",
			targetHost:  "",
			input:       `this._baseHref="",this._removeListenerFns=[]`,
			expected:    `this._baseHref="",this._removeListenerFns=[]`,
		},
		{
			name:        "skip dot-prefixed baseHref property",
			proxyPrefix: "/proxy/ups",
			targetPath:  "",
			targetHost:  "",
			input:       `o._baseHref=""`,
			expected:    `o._baseHref=""`,
		},
		{
			name:        "rewrite standalone baseHref assignment",
			proxyPrefix: "/proxy/ups",
			targetPath:  "",
			targetHost:  "",
			input:       `{baseHref=""}`,
			expected:    `{baseHref="/proxy/ups"}`,
		},
		{
			name:        "rewrite JSON baseHref key",
			proxyPrefix: "/proxy/ups",
			targetPath:  "",
			targetHost:  "",
			input:       `{"baseHref": ""}`,
			expected:    `{"baseHref": "/proxy/ups"}`,
		},
		{
			name:        "preserve JSON array paths (interceptor handles API calls)",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `{"images": ["/img1.jpg", "/img2.jpg"]}`,
			expected:    `{"images": ["/img1.jpg", "/img2.jpg"]}`,
		},
		{
			name:        "rewrite CSS @import",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `@import "/styles/main.css";`,
			expected:    `@import "/proxy/app/styles/main.css";`,
		},
		{
			name:        "rewrite CSS @import url()",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `@import url("/styles/main.css");`,
			expected:    `@import url("/proxy/app/styles/main.css");`,
		},
		{
			name:        "rewrite srcset attribute",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<img srcset="/img/sm.jpg 1x, /img/lg.jpg 2x">`,
			expected:    `<img srcset="/proxy/app/img/sm.jpg 1x, /proxy/app/img/lg.jpg 2x">`,
		},
		{
			name:        "rewrite SVG use href",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<use href="/icons.svg#menu"></use>`,
			expected:    `<use href="/proxy/app/icons.svg#menu"></use>`,
		},
		{
			name:        "rewrite SVG image href",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<image href="/images/logo.png" />`,
			expected:    `<image href="/proxy/app/images/logo.png" />`,
		},
		{
			name:        "rewrite CSS image-set()",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `background: image-set("/1x.png" 1x, "/2x.png" 2x)`,
			expected:    `background: image-set("/proxy/app/1x.png" 1x, "/proxy/app/2x.png" 2x)`,
		},
		{
			name:        "rewrite dynamic import in HTML",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<script>const p=()=>import("/_nuxt/page.mjs")</script>`,
			expected:    `<script>const p=()=>import("/proxy/app/_nuxt/page.mjs")</script>`,
		},
		{
			name:        "rewrite static import in HTML module script",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<script type="module">import{createApp}from"/_nuxt/vue.mjs"</script>`,
			expected:    `<script type="module">import{createApp}from"/proxy/app/_nuxt/vue.mjs"</script>`,
		},
		{
			name:        "rewrite meta refresh URL",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<meta http-equiv="refresh" content="5;url=/login">`,
			expected:    `<meta http-equiv="refresh" content="5;url=/proxy/app/login">`,
		},
		{
			name:        "rewrite meta refresh URL with quotes",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<meta http-equiv="refresh" content="0; URL='/dashboard'">`,
			expected:    `<meta http-equiv="refresh" content="0; URL='/proxy/app/dashboard'">`,
		},
		{
			name:        "skip already-proxied meta refresh URL",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			input:       `<meta http-equiv="refresh" content="5;url=/proxy/app/login">`,
			expected:    `<meta http-equiv="refresh" content="5;url=/proxy/app/login">`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rewriter := newContentRewriter(tt.proxyPrefix, tt.targetPath, tt.targetHost)
			result := string(rewriter.rewrite([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewrite() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestCookieRewriting tests Set-Cookie attribute rewriting (path, domain, secure, samesite)
func TestCookieRewriting(t *testing.T) {
	tests := []struct {
		name        string
		proxyPrefix string
		targetPath  string
		cookie      string
		secure      bool
		expected    string
	}{
		// Existing path-rewriting tests
		{
			name:        "rewrite cookie with target path",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			cookie:      "session=abc123; Path=/admin; HttpOnly",
			secure:      true,
			expected:    "session=abc123; Path=/proxy/app/; HttpOnly",
		},
		{
			name:        "rewrite cookie with root path",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "session=abc123; Path=/; HttpOnly",
			secure:      true,
			expected:    "session=abc123; Path=/proxy/app/; HttpOnly",
		},
		{
			name:        "rewrite cookie path with subpath",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			cookie:      "token=xyz; Path=/admin/api; Secure",
			secure:      true,
			expected:    "token=xyz; Path=/proxy/app/api; Secure",
		},
		{
			name:        "don't rewrite already correct path",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "session=abc; Path=/proxy/app; HttpOnly",
			secure:      true,
			expected:    "session=abc; Path=/proxy/app; HttpOnly",
		},
		// Domain stripping
		{
			name:        "strip domain attribute",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "session=abc; Path=/; Domain=192.0.2.10; HttpOnly",
			secure:      true,
			expected:    "session=abc; Path=/proxy/app/; HttpOnly",
		},
		{
			name:        "strip domain with leading dot",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "token=xyz; Domain=.example.com; Path=/",
			secure:      true,
			expected:    "token=xyz; Path=/proxy/app/",
		},
		// Secure flag management
		{
			name:        "keep Secure on HTTPS frontend",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "session=abc; Path=/; Secure; HttpOnly",
			secure:      true,
			expected:    "session=abc; Path=/proxy/app/; Secure; HttpOnly",
		},
		{
			name:        "strip Secure on HTTP frontend",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "session=abc; Path=/; Secure; HttpOnly",
			secure:      false,
			expected:    "session=abc; Path=/proxy/app/; HttpOnly",
		},
		// SameSite rewriting
		{
			name:        "rewrite SameSite=Strict to Lax",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "csrf=token; Path=/; SameSite=Strict; HttpOnly",
			secure:      true,
			expected:    "csrf=token; Path=/proxy/app/; SameSite=Lax; HttpOnly",
		},
		{
			name:        "keep SameSite=Lax unchanged",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "csrf=token; Path=/; SameSite=Lax; HttpOnly",
			secure:      true,
			expected:    "csrf=token; Path=/proxy/app/; SameSite=Lax; HttpOnly",
		},
		{
			name:        "keep SameSite=None unchanged",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookie:      "track=id; Path=/; SameSite=None; Secure",
			secure:      true,
			expected:    "track=id; Path=/proxy/app/; SameSite=None; Secure",
		},
		// Combined attributes
		{
			name:        "strip domain and secure on HTTP, rewrite strict",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			cookie:      "session=abc; Path=/admin; Domain=backend.local; Secure; SameSite=Strict; HttpOnly",
			secure:      false,
			expected:    "session=abc; Path=/proxy/app/; SameSite=Lax; HttpOnly",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rewriter := newContentRewriter(tt.proxyPrefix, tt.targetPath, "")
			result := rewriter.rewriteCookie(tt.cookie, tt.secure)
			if result != tt.expected {
				t.Errorf("rewriteCookie() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteLocation tests Location header rewriting for redirects
func TestRewriteLocation(t *testing.T) {
	tests := []struct {
		name        string
		location    string
		proxyPrefix string
		targetPath  string
		targetHost  string
		expected    string
	}{
		{
			name:        "rewrite location with target path",
			location:    "/admin/dashboard",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			targetHost:  "",
			expected:    "/proxy/app/dashboard",
		},
		{
			name:        "rewrite location exact target path",
			location:    "/admin",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			targetHost:  "",
			expected:    "/proxy/app/",
		},
		{
			name:        "rewrite root-relative location",
			location:    "/login",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			expected:    "/proxy/app/login",
		},
		{
			name:        "don't rewrite already proxied location",
			location:    "/proxy/app/page",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			expected:    "/proxy/app/page",
		},
		{
			name:        "don't rewrite absolute URLs to different host",
			location:    "https://external.com/page",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "192.0.2.10:32400",
			expected:    "https://external.com/page",
		},
		{
			name:        "rewrite absolute URL matching target host",
			location:    "http://192.0.2.10:32400/web/index.html",
			proxyPrefix: "/proxy/myapp",
			targetPath:  "",
			targetHost:  "192.0.2.10:32400",
			expected:    "/proxy/myapp/web/index.html",
		},
		{
			name:        "rewrite absolute URL with query string",
			location:    "http://192.0.2.10:32400/web/index.html?redirect=1",
			proxyPrefix: "/proxy/myapp",
			targetPath:  "",
			targetHost:  "192.0.2.10:32400",
			expected:    "/proxy/myapp/web/index.html?redirect=1",
		},
		{
			name:        "handle API path redirect",
			location:    "/api/auth",
			proxyPrefix: "/proxy/pihole",
			targetPath:  "/admin",
			targetHost:  "",
			expected:    "/proxy/pihole/api/auth",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := rewriteLocation(tt.location, tt.proxyPrefix, tt.targetPath, tt.targetHost)
			if result != tt.expected {
				t.Errorf("rewriteLocation() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestDirectorPathMapping tests that the Director correctly maps proxy paths to backend paths
func TestDirectorPathMapping(t *testing.T) {
	tests := []struct {
		name           string
		appName        string
		appURL         string
		requestPath    string
		expectedPath   string
		expectedHost   string
		expectedScheme string
	}{
		{
			name:           "app at root path",
			appName:        "Sonarr",
			appURL:         "http://192.0.2.42:8989",
			requestPath:    "/proxy/sonarr/api/series",
			expectedPath:   "/api/series",
			expectedHost:   "192.0.2.42:8989",
			expectedScheme: "http",
		},
		{
			name:           "app with subpath",
			appName:        "Pi-hole",
			appURL:         "http://192.0.2.100/admin",
			requestPath:    "/proxy/pi-hole/settings",
			expectedPath:   "/admin/settings",
			expectedHost:   "192.0.2.100",
			expectedScheme: "http",
		},
		{
			// A subpath-mounted app serves its whole tree, including /api,
			// under the mount prefix, so /api is prefixed like any other path.
			name:           "app with subpath - API under mount prefix",
			appName:        "Pi-hole",
			appURL:         "http://192.0.2.100/admin",
			requestPath:    "/proxy/pi-hole/api/auth",
			expectedPath:   "/admin/api/auth",
			expectedHost:   "192.0.2.100",
			expectedScheme: "http",
		},
		{
			name:           "app at root - root request",
			appName:        "Sonarr",
			appURL:         "http://192.0.2.42:8989",
			requestPath:    "/proxy/sonarr/",
			expectedPath:   "/",
			expectedHost:   "192.0.2.42:8989",
			expectedScheme: "http",
		},
		{
			name:           "app with subpath - root request",
			appName:        "Pi-hole",
			appURL:         "http://192.0.2.100/admin",
			requestPath:    "/proxy/pi-hole/",
			expectedPath:   "/admin/",
			expectedHost:   "192.0.2.100",
			expectedScheme: "http",
		},
		{
			name:           "HTTPS app",
			appName:        "SecureApp",
			appURL:         "https://secure.example.com/app",
			requestPath:    "/proxy/secureapp/dashboard",
			expectedPath:   "/app/dashboard",
			expectedHost:   "secure.example.com",
			expectedScheme: "https",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a handler with the test app
			apps := []config.AppConfig{
				{
					Name:    tt.appName,
					URL:     tt.appURL,
					Enabled: true,
					Proxy:   true,
				},
			}
			handler := NewReverseProxyHandler(apps, "30s")

			// Find the route
			slug := Slugify(tt.appName)
			route, exists := handler.routes[slug]
			if !exists {
				t.Fatalf("route for %q not found (slug: %q)", tt.appName, slug)
			}

			// Create a test request
			req := httptest.NewRequest("GET", tt.requestPath, nil)

			// Drive the proxy's Rewrite the way httputil.ReverseProxy does: the
			// outbound request is a clone of the inbound one.
			out := req.Clone(req.Context())
			route.proxy.Rewrite(&httputil.ProxyRequest{In: req, Out: out})
			req = out

			// Verify the transformed request
			if req.URL.Path != tt.expectedPath {
				t.Errorf("Path = %q, want %q", req.URL.Path, tt.expectedPath)
			}
			if req.URL.Host != tt.expectedHost {
				t.Errorf("Host = %q, want %q", req.URL.Host, tt.expectedHost)
			}
			if req.URL.Scheme != tt.expectedScheme {
				t.Errorf("Scheme = %q, want %q", req.URL.Scheme, tt.expectedScheme)
			}
		})
	}
}

func TestDirectorOriginRefererRewriting(t *testing.T) {
	targetURL, _ := url.Parse("https://192.0.2.42:8989")
	director := buildDirector("/proxy/sonarr", "", targetURL, nil, "", true)

	tests := []struct {
		name            string
		method          string
		origin          string
		referer         string
		expectedOrigin  string
		originStripped  bool
		expectedReferer string
	}{
		{
			name:           "POST strips origin",
			method:         "POST",
			origin:         "https://muximux.example.com",
			originStripped: true,
		},
		{
			name:           "PUT strips origin",
			method:         "PUT",
			origin:         "https://muximux.example.com",
			originStripped: true,
		},
		{
			name:           "DELETE strips origin",
			method:         "DELETE",
			origin:         "https://muximux.example.com",
			originStripped: true,
		},
		{
			name:           "PATCH strips origin",
			method:         "PATCH",
			origin:         "https://muximux.example.com",
			originStripped: true,
		},
		{
			name:           "GET strips origin",
			method:         "GET",
			origin:         "https://muximux.example.com",
			originStripped: true,
		},
		{
			name:           "HEAD strips origin",
			method:         "HEAD",
			origin:         "https://muximux.example.com",
			originStripped: true,
		},
		{
			name:           "OPTIONS strips origin",
			method:         "OPTIONS",
			origin:         "https://muximux.example.com",
			originStripped: true,
		},
		{
			name:            "rewrites referer host and strips proxy prefix",
			method:          "POST",
			referer:         "https://muximux.example.com/proxy/sonarr/series/123",
			expectedReferer: "https://192.0.2.42:8989/series/123",
		},
		{
			name:            "rewrites referer preserving query string",
			method:          "POST",
			referer:         "https://muximux.example.com/proxy/sonarr/api?key=val",
			expectedReferer: "https://192.0.2.42:8989/api?key=val",
		},
		{
			name:           "no origin header - no rewrite",
			method:         "POST",
			origin:         "",
			expectedOrigin: "",
		},
		{
			name:            "no referer header - no rewrite",
			method:          "POST",
			referer:         "",
			expectedReferer: "",
		},
		{
			name:            "referer without proxy prefix - rewrites host only",
			method:          "POST",
			referer:         "https://muximux.example.com/other/path",
			expectedReferer: "https://192.0.2.42:8989/other/path",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := tt.method
			if method == "" {
				method = "POST"
			}
			req := httptest.NewRequest(method, "/proxy/sonarr/api/action", nil)
			req.Host = "muximux.example.com"
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			if tt.referer != "" {
				req.Header.Set("Referer", tt.referer)
			}

			director(req)

			switch {
			case tt.originStripped:
				if got := req.Header.Get("Origin"); got != "" {
					t.Errorf("Origin should be stripped for %s, got %q", method, got)
				}
			case tt.expectedOrigin != "":
				if got := req.Header.Get("Origin"); got != tt.expectedOrigin {
					t.Errorf("Origin = %q, want %q", got, tt.expectedOrigin)
				}
			case tt.origin == "":
				if got := req.Header.Get("Origin"); got != "" {
					t.Errorf("Origin should not be set, got %q", got)
				}
			}

			if tt.expectedReferer != "" {
				if got := req.Header.Get("Referer"); got != tt.expectedReferer {
					t.Errorf("Referer = %q, want %q", got, tt.expectedReferer)
				}
			} else if tt.referer == "" {
				if got := req.Header.Get("Referer"); got != "" {
					t.Errorf("Referer should not be set, got %q", got)
				}
			}
		})
	}

	// Test with targetPath to verify Referer includes backend base path
	t.Run("referer includes target path for subpath apps", func(t *testing.T) {
		subURL, _ := url.Parse("http://192.0.2.100/admin")
		subDirector := buildDirector("/proxy/pihole", "/admin", subURL, nil, "", true)
		req := httptest.NewRequest("POST", "/proxy/pihole/settings", nil)
		req.Host = "muximux.example.com"
		req.Header.Set("Referer", "https://muximux.example.com/proxy/pihole/settings")
		subDirector(req)
		want := "http://192.0.2.100/admin/settings"
		if got := req.Header.Get("Referer"); got != want {
			t.Errorf("Referer = %q, want %q", got, want)
		}
	})
}

// A Referer from another site must not be rewritten to the backend's host,
// or it would pass the backend's own Referer-based CSRF check.
func TestDirectorDropsForeignReferer(t *testing.T) {
	targetURL, _ := url.Parse("https://192.0.2.42:8989")
	director := buildDirector("/proxy/sonarr", "", targetURL, nil, "", true)

	tests := []struct {
		name, host, fetchSite, fwdHost, referer, want string
	}{
		{"same-origin per fetch metadata", "muximux.example.com", "same-origin", "", "https://muximux.example.com/proxy/sonarr/x", "https://192.0.2.42:8989/x"},
		{"cross-site per fetch metadata", "muximux.example.com", "cross-site", "", "https://muximux.example.com/proxy/sonarr/x", ""},
		{"same-site subdomain", "muximux.example.com", "same-site", "", "https://sonarr.example.com/", ""},
		{"user-initiated (none)", "muximux.example.com", "none", "", "https://muximux.example.com/", ""},
		{"no fetch metadata, matching host", "muximux.example.com", "", "", "https://muximux.example.com/proxy/sonarr/x", "https://192.0.2.42:8989/x"},
		{"no fetch metadata, host case differs", "Muximux.Example.com", "", "", "https://muximux.example.com/proxy/sonarr/x", "https://192.0.2.42:8989/x"},
		{"no fetch metadata, foreign host", "muximux.example.com", "", "", "https://evil.example.net/form", ""},
		{"behind a proxy that rewrote Host", "muximux:8080", "", "muximux.example.com", "https://muximux.example.com/proxy/sonarr/x", "https://192.0.2.42:8989/x"},
		{"forwarded host list uses the first entry", "muximux:8080", "", "muximux.example.com, internal", "https://muximux.example.com/proxy/sonarr/x", "https://192.0.2.42:8989/x"},
		{"forwarded host does not match", "muximux:8080", "", "muximux.example.com", "https://evil.example.net/", ""},
		{"unparseable referer", "muximux.example.com", "", "", "::not a url", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/proxy/sonarr/x", nil)
			req.Host = tt.host
			req.Header.Set("Referer", tt.referer)
			if tt.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tt.fetchSite)
			}
			if tt.fwdHost != "" {
				req.Header.Set("X-Forwarded-Host", tt.fwdHost)
			}
			director(req)
			if got := req.Header.Get("Referer"); got != tt.want {
				t.Errorf("Referer = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestProxyRouteCreation tests that proxy routes are correctly created from config
func TestProxyRouteCreation(t *testing.T) {
	apps := []config.AppConfig{
		{Name: "App One", URL: "http://host1:8080", Enabled: true, Proxy: true},
		{Name: "App Two", URL: "http://host2:9090/subpath", Enabled: true, Proxy: true},
		{Name: "Disabled App", URL: "http://host3:7070", Enabled: false, Proxy: true},
		{Name: "Non-Proxy App", URL: "http://host4:6060", Enabled: true, Proxy: false},
		{Name: "App with Spaces", URL: "http://host5:5050", Enabled: true, Proxy: true},
	}

	handler := NewReverseProxyHandler(apps, "30s")

	// Should have routes for enabled proxy apps only
	expectedSlugs := []string{"app-one", "app-two", "app-with-spaces"}
	for _, slug := range expectedSlugs {
		if _, exists := handler.routes[slug]; !exists {
			t.Errorf("expected route %q to exist", slug)
		}
	}

	// Should NOT have routes for disabled or non-proxy apps
	unexpectedSlugs := []string{"disabled-app", "non-proxy-app"}
	for _, slug := range unexpectedSlugs {
		if _, exists := handler.routes[slug]; exists {
			t.Errorf("did not expect route %q to exist", slug)
		}
	}

	// Verify route count
	if len(handler.routes) != len(expectedSlugs) {
		t.Errorf("expected %d routes, got %d", len(expectedSlugs), len(handler.routes))
	}
}

// TestProxyStreamingSurvivesWriteTimeout verifies a long-lived streaming
// response (SSE) is not severed at proxy_timeout. The write deadline must
// bound idle time between writes, not the total stream duration, so a stream
// that keeps emitting data within the timeout survives indefinitely.
func TestProxyStreamingSurvivesWriteTimeout(t *testing.T) {
	const chunks = 6
	const interval = 120 * time.Millisecond // gap between writes, < timeout below

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Error("backend ResponseWriter is not a Flusher")
			return
		}
		for i := 0; i < chunks; i++ {
			fmt.Fprintf(w, "data: chunk-%d\n\n", i)
			fl.Flush()
			time.Sleep(interval)
		}
	}))
	defer backend.Close()

	apps := []config.AppConfig{
		{Name: "Stream", URL: backend.URL, Enabled: true, Proxy: true},
	}
	// Timeout is shorter than the full stream (chunks*interval = 720ms) but
	// longer than the gap between writes. An absolute write deadline cuts the
	// stream mid-flight; a per-write idle deadline lets it run to completion.
	handler := NewReverseProxyHandler(apps, "250ms")
	proxyServer := httptest.NewServer(handler)
	defer proxyServer.Close()

	resp, err := http.Get(proxyServer.URL + "/proxy/stream/")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading stream body failed (stream severed by write deadline?): %v", err)
	}
	if final := fmt.Sprintf("chunk-%d", chunks-1); !strings.Contains(string(body), final) {
		t.Errorf("stream truncated: final %q missing; received:\n%s", final, body)
	}
}

// TestProxyServeHTTP tests the HTTP handler routing
func TestProxyServeHTTP(t *testing.T) {
	// Create a mock backend server
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend-Path", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK from backend"))
	}))
	defer backend.Close()

	backendURL, _ := url.Parse(backend.URL)

	apps := []config.AppConfig{
		{Name: "TestApp", URL: backend.URL, Enabled: true, Proxy: true},
	}

	handler := NewReverseProxyHandler(apps, "30s")

	tests := []struct {
		name           string
		path           string
		expectedStatus int
		expectedPath   string
	}{
		{
			name:           "valid proxy request",
			path:           "/proxy/testapp/page",
			expectedStatus: http.StatusOK,
			expectedPath:   "/page",
		},
		{
			name:           "root proxy request",
			path:           "/proxy/testapp/",
			expectedStatus: http.StatusOK,
			expectedPath:   "/",
		},
		{
			name:           "unknown app",
			path:           "/proxy/unknown/page",
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "invalid proxy path",
			path:           "/proxy/",
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.path, nil)
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != tt.expectedStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.expectedStatus)
			}

			if tt.expectedPath != "" {
				gotPath := rec.Header().Get("X-Backend-Path")
				if gotPath != tt.expectedPath {
					t.Errorf("backend received path %q, want %q", gotPath, tt.expectedPath)
				}
			}
		})
	}

	_ = backendURL // Used for debugging if needed
}

// TestShouldRewriteContent tests content-type detection for rewriting
func TestShouldRewriteContent(t *testing.T) {
	tests := []struct {
		contentType string
		expected    bool
	}{
		{"text/html", true},
		{"text/html; charset=utf-8", true},
		{"text/css", true},
		{"text/javascript", true},
		{"application/javascript", true},
		{"application/json", true},
		{"application/xml", true},
		{"text/xml", true},
		{"image/png", false},
		{"image/jpeg", false},
		{"application/octet-stream", false},
		{"font/woff2", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.contentType, func(t *testing.T) {
			result := shouldRewriteContent(tt.contentType)
			if result != tt.expected {
				t.Errorf("shouldRewriteContent(%q) = %v, want %v", tt.contentType, result, tt.expected)
			}
		})
	}
}

// Note: TestSlugify is in api_test.go

// Integration test: verify full request/response cycle with content rewriting
func TestProxyIntegration(t *testing.T) {
	// Create a mock backend that returns HTML with paths to rewrite
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		html := `<!DOCTYPE html>
<html>
<head>
	<link rel="stylesheet" href="/static/style.css">
	<script src="/js/app.js"></script>
</head>
<body>
	<a href="/dashboard">Dashboard</a>
	<a href="/api/data">API</a>
</body>
</html>`
		w.Write([]byte(html))
	}))
	defer backend.Close()

	apps := []config.AppConfig{
		{Name: "TestApp", URL: backend.URL, Enabled: true, Proxy: true},
	}

	handler := NewReverseProxyHandler(apps, "30s")

	req := httptest.NewRequest("GET", "/proxy/testapp/", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	body := rec.Body.String()

	// Check that paths were rewritten
	expectedRewrites := []string{
		`href="/proxy/testapp/static/style.css"`,
		`src="/proxy/testapp/js/app.js"`,
		`href="/proxy/testapp/dashboard"`,
		`href="/proxy/testapp/api/data"`,
	}

	for _, expected := range expectedRewrites {
		if !strings.Contains(body, expected) {
			t.Errorf("expected body to contain %q, got:\n%s", expected, body)
		}
	}

	// Check that original paths are NOT present (except in the test expectation comments)
	unexpectedPaths := []string{
		`href="/static/`,
		`src="/js/`,
		`href="/dashboard"`,
		`href="/api/data"`,
	}

	for _, unexpected := range unexpectedPaths {
		if strings.Contains(body, unexpected) {
			t.Errorf("body should not contain unrewritten path %q", unexpected)
		}
	}
}

func TestIsWebSocketUpgrade(t *testing.T) {
	tests := []struct {
		name     string
		headers  map[string]string
		expected bool
	}{
		{
			name:     "standard websocket upgrade",
			headers:  map[string]string{"Connection": "upgrade", "Upgrade": "websocket"},
			expected: true,
		},
		{
			name:     "case insensitive",
			headers:  map[string]string{"Connection": "Upgrade", "Upgrade": "WebSocket"},
			expected: true,
		},
		{
			name:     "multi-value connection header",
			headers:  map[string]string{"Connection": "keep-alive, Upgrade", "Upgrade": "websocket"},
			expected: true,
		},
		{
			name:     "missing upgrade header",
			headers:  map[string]string{"Connection": "upgrade"},
			expected: false,
		},
		{
			name:     "missing connection header",
			headers:  map[string]string{"Upgrade": "websocket"},
			expected: false,
		},
		{
			name:     "normal HTTP request",
			headers:  map[string]string{"Content-Type": "text/html"},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/proxy/app/ws", nil)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			if got := isWebSocketUpgrade(req); got != tt.expected {
				t.Errorf("isWebSocketUpgrade() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestResolveBackendPath(t *testing.T) {
	tests := []struct {
		name        string
		proxyPrefix string
		targetPath  string
		requestPath string
		expected    string
	}{
		{
			name:        "app at root - simple path",
			proxyPrefix: "/proxy/sonarr",
			targetPath:  "/",
			requestPath: "/proxy/sonarr/api/v3/series",
			expected:    "/api/v3/series",
		},
		{
			name:        "app with subpath",
			proxyPrefix: "/proxy/pi-hole",
			targetPath:  "/admin",
			requestPath: "/proxy/pi-hole/settings",
			expected:    "/admin/settings",
		},
		{
			name:        "app with subpath - API under mount prefix",
			proxyPrefix: "/proxy/pi-hole",
			targetPath:  "/admin",
			requestPath: "/proxy/pi-hole/api/auth",
			expected:    "/admin/api/auth",
		},
		{
			name:        "root request",
			proxyPrefix: "/proxy/sonarr",
			targetPath:  "/",
			requestPath: "/proxy/sonarr/",
			expected:    "/",
		},
		{
			name:        "websocket path",
			proxyPrefix: "/proxy/portainer",
			targetPath:  "/",
			requestPath: "/proxy/portainer/api/websocket/exec",
			expected:    "/api/websocket/exec",
		},
		{
			name:        "double prefix stripping",
			proxyPrefix: "/proxy/radarr",
			targetPath:  "/",
			requestPath: "/proxy/radarr/proxy/radarr/api/v3",
			expected:    "/api/v3",
		},
		{
			name:        "prefix as substring of path segment is not stripped",
			proxyPrefix: "/proxy/app",
			targetPath:  "/",
			requestPath: "/proxy/app/api/proxy/application/status",
			expected:    "/api/proxy/application/status",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			targetURL, _ := url.Parse("http://192.0.2.1:8080" + tt.targetPath)
			route := &proxyRoute{
				proxyPrefix: tt.proxyPrefix,
				targetPath:  tt.targetPath,
				targetURL:   targetURL,
			}
			got := route.resolveBackendPath(tt.requestPath)
			if got != tt.expected {
				t.Errorf("resolveBackendPath(%q) = %q, want %q", tt.requestPath, got, tt.expected)
			}
		})
	}
}

// computeWebSocketAccept computes the Sec-WebSocket-Accept value per RFC 6455
func computeWebSocketAccept(key string) string {
	h := sha1.New() //nolint:gosec // SHA-1 required by RFC 6455 WebSocket handshake
	h.Write([]byte(key + "258EAFA5-E914-47DA-95CA-5AB5DC11D65A"))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func TestWebSocketProxy(t *testing.T) {
	// Create a mock WebSocket backend that performs the upgrade handshake
	// and echoes back a message
	wsBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify it's a WebSocket upgrade
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "not a websocket request", http.StatusBadRequest)
			return
		}

		key := r.Header.Get("Sec-WebSocket-Key")
		accept := computeWebSocketAccept(key)

		// Hijack the connection to perform raw WebSocket
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack not supported", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		// Send 101 upgrade response
		fmt.Fprintf(buf, "HTTP/1.1 101 Switching Protocols\r\n")
		fmt.Fprintf(buf, "Upgrade: websocket\r\n")
		fmt.Fprintf(buf, "Connection: Upgrade\r\n")
		fmt.Fprintf(buf, "Sec-WebSocket-Accept: %s\r\n", accept)
		fmt.Fprintf(buf, "\r\n")
		buf.Flush()

		// Read whatever the client sends and echo it back
		msg := make([]byte, 1024)
		n, err := conn.Read(msg)
		if err != nil {
			return
		}
		_, _ = conn.Write(msg[:n])
	}))
	defer wsBackend.Close()

	// Create proxy handler pointing to the backend
	apps := []config.AppConfig{
		{Name: "WsApp", URL: wsBackend.URL, Enabled: true, Proxy: true},
	}
	handler := NewReverseProxyHandler(apps, "30s")

	// Start an HTTP server using our proxy handler
	proxyServer := httptest.NewServer(handler)
	defer proxyServer.Close()

	// Connect to the proxy as a WebSocket client
	proxyURL, _ := url.Parse(proxyServer.URL)
	conn, err := net.Dial("tcp", proxyURL.Host)
	if err != nil {
		t.Fatalf("failed to connect to proxy: %v", err)
	}
	defer conn.Close()

	// Send WebSocket upgrade request through the proxy
	wsKey := "dGhlIHNhbXBsZSBub25jZQ=="
	upgrade := fmt.Sprintf(
		"GET /proxy/wsapp/ws HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Connection: upgrade\r\n"+
			"Upgrade: websocket\r\n"+
			"Sec-WebSocket-Key: %s\r\n"+
			"Sec-WebSocket-Version: 13\r\n"+
			"\r\n",
		proxyURL.Host, wsKey)

	if _, err := conn.Write([]byte(upgrade)); err != nil {
		t.Fatalf("failed to send upgrade request: %v", err)
	}

	// Read the proxy's response
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("failed to read upgrade response: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 Switching Protocols, got %d", resp.StatusCode)
	}

	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		t.Errorf("expected Upgrade: websocket header, got %q", resp.Header.Get("Upgrade"))
	}

	expectedAccept := computeWebSocketAccept(wsKey)
	if resp.Header.Get("Sec-WebSocket-Accept") != expectedAccept {
		t.Errorf("Sec-WebSocket-Accept = %q, want %q", resp.Header.Get("Sec-WebSocket-Accept"), expectedAccept)
	}

	// Send a test message through the WebSocket
	testMsg := []byte("hello from proxy test")
	if _, err := conn.Write(testMsg); err != nil {
		t.Fatalf("failed to write test message: %v", err)
	}

	// Read the echo back
	echoBuf := make([]byte, 1024)
	n, err := conn.Read(echoBuf)
	if err != nil {
		t.Fatalf("failed to read echo: %v", err)
	}

	if !bytes.Equal(echoBuf[:n], testMsg) {
		t.Errorf("echo = %q, want %q", string(echoBuf[:n]), string(testMsg))
	}
}

// TestWebSocketProxy_RewritesSetCookie covers codebase review H3:
// Set-Cookie headers on the 101 Switching Protocols response must be
// run through the same rewriter as the HTTP path. Without this a
// backend could set a cookie scoped to / on the Muximux origin that
// shadows session state, or set Domain values that escape the proxy
// mount.
func TestWebSocketProxy_RewritesSetCookie(t *testing.T) {
	wsBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Sec-WebSocket-Key")
		accept := computeWebSocketAccept(key)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("hijack not supported")
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			t.Fatalf("hijack: %v", err)
		}
		defer conn.Close()
		fmt.Fprintf(buf, "HTTP/1.1 101 Switching Protocols\r\n")
		fmt.Fprintf(buf, "Upgrade: websocket\r\n")
		fmt.Fprintf(buf, "Connection: Upgrade\r\n")
		fmt.Fprintf(buf, "Sec-WebSocket-Accept: %s\r\n", accept)
		// Backend sets a cookie scoped to / with no Path attribute and
		// a Domain that does not match the proxy. The rewriter should
		// rewrite path to the proxy mount and strip the Domain.
		fmt.Fprintf(buf, "Set-Cookie: backend_session=abc; Path=/; Domain=internal.local\r\n")
		fmt.Fprintf(buf, "\r\n")
		_ = buf.Flush()
	}))
	defer wsBackend.Close()

	apps := []config.AppConfig{
		{Name: "WsCookie", URL: wsBackend.URL, Enabled: true, Proxy: true},
	}
	handler := NewReverseProxyHandler(apps, "30s")
	proxyServer := httptest.NewServer(handler)
	defer proxyServer.Close()

	proxyURL, _ := url.Parse(proxyServer.URL)
	conn, err := net.Dial("tcp", proxyURL.Host)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()

	upgrade := fmt.Sprintf(
		"GET /proxy/wscookie/ws HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Connection: upgrade\r\n"+
			"Upgrade: websocket\r\n"+
			"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"+
			"Sec-WebSocket-Version: 13\r\n"+
			"\r\n",
		proxyURL.Host)
	if _, err := conn.Write([]byte(upgrade)); err != nil {
		t.Fatalf("send upgrade: %v", err)
	}

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101, got %d", resp.StatusCode)
	}

	cookies := resp.Header.Values("Set-Cookie")
	if len(cookies) != 1 {
		t.Fatalf("expected 1 Set-Cookie, got %d (%v)", len(cookies), cookies)
	}
	got := cookies[0]
	if !strings.Contains(got, "backend_session=abc") {
		t.Errorf("cookie name lost: %q", got)
	}
	// Path should be rewritten to the proxy mount.
	if !strings.Contains(got, "Path=/proxy/wscookie") {
		t.Errorf("Path was not rewritten to /proxy/wscookie: %q", got)
	}
	// Domain should be stripped (does not match proxy origin).
	if strings.Contains(strings.ToLower(got), "domain=internal.local") {
		t.Errorf("Domain attribute leaked through: %q", got)
	}
}

func TestWebSocketNon101Response(t *testing.T) {
	// Backend that rejects WebSocket upgrades
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Forbidden", http.StatusForbidden)
	}))
	defer backend.Close()

	apps := []config.AppConfig{
		{Name: "NoWs", URL: backend.URL, Enabled: true, Proxy: true},
	}
	handler := NewReverseProxyHandler(apps, "30s")

	proxyServer := httptest.NewServer(handler)
	defer proxyServer.Close()

	proxyURL, _ := url.Parse(proxyServer.URL)
	conn, err := net.Dial("tcp", proxyURL.Host)
	if err != nil {
		t.Fatalf("failed to connect: %v", err)
	}
	defer conn.Close()

	upgrade := fmt.Sprintf(
		"GET /proxy/nows/ws HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Connection: upgrade\r\n"+
			"Upgrade: websocket\r\n"+
			"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"+
			"Sec-WebSocket-Version: 13\r\n"+
			"\r\n",
		proxyURL.Host)

	_, _ = conn.Write([]byte(upgrade))

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("failed to read response: %v", err)
	}
	defer resp.Body.Close()

	// Should get the backend's 403, not a crash
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403, got %d", resp.StatusCode)
	}
}

// TestRewriteLocationHeaders tests that Location, Content-Location, and Refresh headers
// are properly rewritten to use the proxy prefix.
func TestRewriteLocationHeaders(t *testing.T) {
	tests := []struct {
		name            string
		proxyPrefix     string
		targetPath      string
		targetHost      string
		headers         map[string]string
		expectedHeaders map[string]string
	}{
		{
			name:        "rewrite Location",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			targetHost:  "",
			headers:     map[string]string{"Location": "/admin/dashboard"},
			expectedHeaders: map[string]string{
				"Location": "/proxy/app/dashboard",
			},
		},
		{
			name:        "rewrite Content-Location",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			headers:     map[string]string{"Content-Location": "/api/data"},
			expectedHeaders: map[string]string{
				"Content-Location": "/proxy/app/api/data",
			},
		},
		{
			name:        "rewrite Refresh header",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			headers:     map[string]string{"Refresh": "5; url=/login"},
			expectedHeaders: map[string]string{
				"Refresh": "5; url=/proxy/app/login",
			},
		},
		{
			name:        "no Location header",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "",
			headers:     map[string]string{},
			expectedHeaders: map[string]string{
				"Location":         "",
				"Content-Location": "",
			},
		},
		{
			name:        "absolute URL Location matching target host",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			targetHost:  "192.0.2.10:8080",
			headers:     map[string]string{"Location": "http://192.0.2.10:8080/page"},
			expectedHeaders: map[string]string{
				"Location": "/proxy/app/page",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{
				Header: make(http.Header),
			}
			for k, v := range tt.headers {
				resp.Header.Set(k, v)
			}

			rewriteLocationHeaders(resp, tt.proxyPrefix, tt.targetPath, tt.targetHost)

			for k, expected := range tt.expectedHeaders {
				got := resp.Header.Get(k)
				if got != expected {
					t.Errorf("header %q = %q, want %q", k, got, expected)
				}
			}
		})
	}
}

// TestRewriteCookieHeaders tests that Set-Cookie Path attributes are rewritten.
func TestRewriteCookieHeaders(t *testing.T) {
	tests := []struct {
		name        string
		proxyPrefix string
		targetPath  string
		cookies     []string
		wantCookies []string
	}{
		{
			name:        "single cookie with path",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			cookies:     []string{"session=abc; Path=/admin; HttpOnly"},
			wantCookies: []string{"session=abc; Path=/proxy/app/; HttpOnly"},
		},
		{
			name:        "multiple cookies",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookies: []string{
				"token=xyz; Path=/; Secure",
				"pref=dark; Path=/settings; HttpOnly",
			},
			wantCookies: []string{
				"token=xyz; Path=/proxy/app/",
				"pref=dark; Path=/proxy/app/settings; HttpOnly",
			},
		},
		{
			name:        "no cookies",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			cookies:     nil,
			wantCookies: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{
				Header: make(http.Header),
			}
			for _, c := range tt.cookies {
				resp.Header.Add("Set-Cookie", c)
			}

			rewriter := newContentRewriter(tt.proxyPrefix, tt.targetPath, "")
			rewriteCookieHeaders(resp, rewriter)

			got := resp.Header.Values("Set-Cookie")
			if len(got) != len(tt.wantCookies) {
				t.Fatalf("cookie count = %d, want %d", len(got), len(tt.wantCookies))
			}
			for i, want := range tt.wantCookies {
				if got[i] != want {
					t.Errorf("cookie[%d] = %q, want %q", i, got[i], want)
				}
			}
		})
	}
}

// TestRewriteCookieHeaders_SecureFlag validates that the cookie Secure flag
// is only kept when the frontend connection was demonstrably HTTPS, either
// via TLS on the incoming request or via a ClientScheme stamped in the
// request context by ResolveClientIP. X-Forwarded-Proto from the wire must
// not be consulted here because it is client-controllable on a direct HTTP
// connection (findings.md M15).
func TestRewriteCookieHeaders_SecureFlag(t *testing.T) {
	tests := []struct {
		name   string
		build  func() *http.Request
		expect bool // true if Secure should be kept
	}{
		{
			name: "direct TLS connection keeps Secure",
			build: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "http://example.com/path", nil)
				req.TLS = &tls.ConnectionState{}
				return req
			},
			expect: true,
		},
		{
			name: "context scheme https keeps Secure",
			build: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "http://example.com/path", nil)
				ctx := context.WithValue(req.Context(), auth.ContextKeyClientScheme, "https")
				return req.WithContext(ctx)
			},
			expect: true,
		},
		{
			name: "context scheme http strips Secure",
			build: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "http://example.com/path", nil)
				ctx := context.WithValue(req.Context(), auth.ContextKeyClientScheme, "http")
				return req.WithContext(ctx)
			},
			expect: false,
		},
		{
			name: "spoofed X-Forwarded-Proto header alone is ignored",
			build: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "http://example.com/path", nil)
				req.Header.Set("X-Forwarded-Proto", "https")
				return req
			},
			expect: false,
		},
		{
			name: "no TLS, no context, no header strips Secure",
			build: func() *http.Request {
				return httptest.NewRequest(http.MethodGet, "http://example.com/path", nil)
			},
			expect: false,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{
				Header:  make(http.Header),
				Request: tt.build(),
			}
			resp.Header.Add("Set-Cookie", "sid=abc; Path=/; Secure; HttpOnly")

			rewriter := newContentRewriter("/proxy/app", "", "")
			rewriteCookieHeaders(resp, rewriter)

			got := resp.Header.Get("Set-Cookie")
			hasSecure := strings.Contains(got, "Secure")
			if hasSecure != tt.expect {
				t.Errorf("Secure flag: got=%v, want=%v (cookie=%q)", hasSecure, tt.expect, got)
			}
		})
	}
}

// TestRewriteLinkHeaders tests that Link header paths are rewritten.
func TestRewriteLinkHeaders(t *testing.T) {
	tests := []struct {
		name        string
		proxyPrefix string
		links       []string
		wantLinks   []string
	}{
		{
			name:        "single link",
			proxyPrefix: "/proxy/app",
			links:       []string{`</styles/main.css>; rel="preload"; as="style"`},
			wantLinks:   []string{`</proxy/app/styles/main.css>; rel="preload"; as="style"`},
		},
		{
			name:        "already proxied link",
			proxyPrefix: "/proxy/app",
			links:       []string{`</proxy/app/styles.css>; rel="preload"`},
			wantLinks:   []string{`</proxy/app/styles.css>; rel="preload"`},
		},
		{
			name:        "multiple links",
			proxyPrefix: "/proxy/app",
			links: []string{
				`</js/app.js>; rel="preload"; as="script"`,
				`</css/style.css>; rel="preload"; as="style"`,
			},
			wantLinks: []string{
				`</proxy/app/js/app.js>; rel="preload"; as="script"`,
				`</proxy/app/css/style.css>; rel="preload"; as="style"`,
			},
		},
		{
			name:        "no links",
			proxyPrefix: "/proxy/app",
			links:       nil,
			wantLinks:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{
				Header: make(http.Header),
			}
			for _, l := range tt.links {
				resp.Header.Add("Link", l)
			}

			rewriteLinkHeaders(resp, tt.proxyPrefix)

			got := resp.Header.Values("Link")
			if len(got) != len(tt.wantLinks) {
				t.Fatalf("link count = %d, want %d", len(got), len(tt.wantLinks))
			}
			for i, want := range tt.wantLinks {
				if got[i] != want {
					t.Errorf("link[%d] = %q, want %q", i, got[i], want)
				}
			}
		})
	}
}

// TestRewriteResponseBody tests body rewriting for different content types.
func TestRewriteResponseBody(t *testing.T) {
	t.Run("rewrites HTML body", func(t *testing.T) {
		rewriter := newContentRewriter("/proxy/app", "", "")

		body := `<html><head><link href="/style.css"></head></html>`
		resp := &http.Response{
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
		}
		resp.Header.Set("Content-Type", "text/html")

		err := rewriteResponseBody(resp, rewriter)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		rewritten, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(rewritten), "/proxy/app/style.css") {
			t.Errorf("expected rewritten path, got: %s", string(rewritten))
		}
	})

	t.Run("skips binary content", func(t *testing.T) {
		rewriter := newContentRewriter("/proxy/app", "", "")

		body := "binary data here"
		resp := &http.Response{
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
		}
		resp.Header.Set("Content-Type", "image/png")

		err := rewriteResponseBody(resp, rewriter)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Body should be untouched for binary content
		result, _ := io.ReadAll(resp.Body)
		if string(result) != body {
			t.Errorf("expected body to be unchanged for binary content")
		}
	})

	t.Run("JSON body uses safe-only rewriting", func(t *testing.T) {
		rewriter := newContentRewriter("/proxy/app", "", "")

		body := `{"apiRoot": "/api/v3"}`
		resp := &http.Response{
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
		}
		resp.Header.Set("Content-Type", "application/json")

		err := rewriteResponseBody(resp, rewriter)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		rewritten, _ := io.ReadAll(resp.Body)
		// JSON uses safe-only rewriting (no root-relative path rewriting)
		// Root-relative paths are handled by the runtime interceptor instead
		if strings.Contains(string(rewritten), "/proxy/app/api/v3") {
			t.Errorf("JSON should not statically rewrite root-relative paths, got: %s", string(rewritten))
		}
		if !strings.Contains(string(rewritten), "/api/v3") {
			t.Errorf("JSON root-relative path should be preserved, got: %s", string(rewritten))
		}
	})

	t.Run("HTML preserves SSR payload paths for SPA hydration", func(t *testing.T) {
		rewriter := newContentRewriter("/proxy/mealie", "", "")

		// Simulate Nuxt 3-style SSR HTML with inline JSON payload
		body := `<html><head></head><body>` +
			`<script type="application/json" data-nuxt-data="default">` +
			`{"fullPath":"/recipe/123","path":"/recipe/123","redirectUrl":"/login"}` +
			`</script></body></html>`
		resp := &http.Response{
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
		}
		resp.Header.Set("Content-Type", "text/html; charset=utf-8")

		err := rewriteResponseBody(resp, rewriter)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		rewritten, _ := io.ReadAll(resp.Body)
		result := string(rewritten)
		// The SSR payload paths must NOT be rewritten — the runtime interceptor
		// handles API calls, and rewriting route paths in the payload would
		// corrupt client-side hydration (SPA router sees /proxy/mealie/recipe/123
		// instead of /recipe/123 → route mismatch → 404).
		if strings.Contains(result, `"/proxy/mealie/recipe/123"`) {
			t.Errorf("SSR payload route path should NOT be rewritten, got: %s", result)
		}
		if strings.Contains(result, `"/proxy/mealie/login"`) {
			t.Errorf("SSR payload redirect path should NOT be rewritten, got: %s", result)
		}
		// But the interceptor script SHOULD be injected
		if !strings.Contains(result, "data-muximux-proxy") {
			t.Error("interceptor script should be injected in HTML response")
		}
	})

	t.Run("HTML rewrites module imports in inline scripts", func(t *testing.T) {
		rewriter := newContentRewriter("/proxy/app", "", "")

		body := `<html><head></head><body>` +
			`<script type="module">import { createApp } from '/_nuxt/entry.mjs'</script>` +
			`</body></html>`
		resp := &http.Response{
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
		}
		resp.Header.Set("Content-Type", "text/html")

		err := rewriteResponseBody(resp, rewriter)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		rewritten, _ := io.ReadAll(resp.Body)
		result := string(rewritten)
		if !strings.Contains(result, `from '/proxy/app/_nuxt/entry.mjs'`) {
			t.Errorf("inline module import should be rewritten, got: %s", result)
		}
	})

	t.Run("JS body rewrites dynamic imports", func(t *testing.T) {
		rewriter := newContentRewriter("/proxy/app", "", "")

		body := `const page=()=>import("/_nuxt/pages/recipe.mjs");`
		resp := &http.Response{
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
		}
		resp.Header.Set("Content-Type", "application/javascript")

		err := rewriteResponseBody(resp, rewriter)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		rewritten, _ := io.ReadAll(resp.Body)
		result := string(rewritten)
		if !strings.Contains(result, `import("/proxy/app/_nuxt/pages/recipe.mjs")`) {
			t.Errorf("dynamic import should be rewritten in JS, got: %s", result)
		}
	})

	t.Run("skips rewriting when Content-Length exceeds limit", func(t *testing.T) {
		rewriter := newContentRewriter("/proxy/app", "", "")

		body := `<html><head><link href="/style.css"></head></html>`
		resp := &http.Response{
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: maxRewriteSize + 1,
		}
		resp.Header.Set("Content-Type", "text/html")

		err := rewriteResponseBody(resp, rewriter)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Body should be untouched — the response was too large to rewrite
		result, _ := io.ReadAll(resp.Body)
		if string(result) != body {
			t.Errorf("expected body to be unchanged for oversized response")
		}
	})
}

// TestResolveAbsoluteLocation tests absolute URL to path resolution.
func TestResolveAbsoluteLocation(t *testing.T) {
	tests := []struct {
		name       string
		location   string
		targetHost string
		expected   string
	}{
		{
			name:       "matching host",
			location:   "http://192.0.2.10:8080/web/index.html",
			targetHost: "192.0.2.10:8080",
			expected:   "/web/index.html",
		},
		{
			name:       "matching host with query",
			location:   "http://192.0.2.10:8080/login?redirect=1",
			targetHost: "192.0.2.10:8080",
			expected:   "/login?redirect=1",
		},
		{
			name:       "different host",
			location:   "https://external.com/page",
			targetHost: "192.0.2.10:8080",
			expected:   "https://external.com/page",
		},
		{
			name:       "not an absolute URL",
			location:   "/relative/path",
			targetHost: "192.0.2.10:8080",
			expected:   "/relative/path",
		},
		{
			name:       "empty location",
			location:   "",
			targetHost: "192.0.2.10:8080",
			expected:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := resolveAbsoluteLocation(tt.location, tt.targetHost)
			if result != tt.expected {
				t.Errorf("resolveAbsoluteLocation(%q, %q) = %q, want %q",
					tt.location, tt.targetHost, result, tt.expected)
			}
		})
	}
}

// TestRewritePathWithTarget tests path rewriting with target path stripping.
func TestRewritePathWithTarget(t *testing.T) {
	tests := []struct {
		name        string
		location    string
		proxyPrefix string
		targetPath  string
		expected    string
	}{
		{
			name:        "strip target path",
			location:    "/admin/settings",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			expected:    "/proxy/app/settings",
		},
		{
			name:        "exact target path",
			location:    "/admin",
			proxyPrefix: "/proxy/app",
			targetPath:  "/admin",
			expected:    "/proxy/app/",
		},
		{
			name:        "no target path",
			location:    "/login",
			proxyPrefix: "/proxy/app",
			targetPath:  "",
			expected:    "/proxy/app/login",
		},
		{
			name:        "root target path",
			location:    "/api/data",
			proxyPrefix: "/proxy/app",
			targetPath:  "/",
			expected:    "/proxy/app/api/data",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := rewritePathWithTarget(tt.location, tt.proxyPrefix, tt.targetPath)
			if result != tt.expected {
				t.Errorf("rewritePathWithTarget(%q, %q, %q) = %q, want %q",
					tt.location, tt.proxyPrefix, tt.targetPath, result, tt.expected)
			}
		})
	}
}

// TestBuildSingleProxyRoute tests route creation from app config.
func TestBuildSingleProxyRoute(t *testing.T) {
	t.Run("valid app", func(t *testing.T) {
		app := config.AppConfig{
			Name:    "Test App",
			URL:     "http://192.0.2.1:8080/admin",
			Enabled: true,
			Proxy:   true,
		}

		route := buildSingleProxyRoute(&app, 30*time.Second, "")

		if route == nil {
			t.Fatal("expected non-nil route")
			return
		}
		if route.name != "Test App" {
			t.Errorf("expected name 'Test App', got %q", route.name)
		}
		if route.slug != "test-app" {
			t.Errorf("expected slug 'test-app', got %q", route.slug)
		}
		if route.proxyPrefix != "/proxy/test-app" {
			t.Errorf("expected proxyPrefix '/proxy/test-app', got %q", route.proxyPrefix)
		}
		if route.targetPath != "/admin" {
			t.Errorf("expected targetPath '/admin', got %q", route.targetPath)
		}
		if route.targetURL.Host != "192.0.2.1:8080" {
			t.Errorf("expected host '192.0.2.1:8080', got %q", route.targetURL.Host)
		}
	})

	t.Run("invalid URL", func(t *testing.T) {
		app := config.AppConfig{
			Name:    "Bad",
			URL:     "://invalid",
			Enabled: true,
			Proxy:   true,
		}

		route := buildSingleProxyRoute(&app, 30*time.Second, "")

		if route != nil {
			t.Error("expected nil route for invalid URL")
		}
	})

	t.Run("already proxy path", func(t *testing.T) {
		app := config.AppConfig{
			Name:    "Loop",
			URL:     "/proxy/loop/",
			Enabled: true,
			Proxy:   true,
		}

		route := buildSingleProxyRoute(&app, 30*time.Second, "")

		if route != nil {
			t.Error("expected nil route for app with proxy path URL")
		}
	})

	t.Run("empty target path defaults to /", func(t *testing.T) {
		app := config.AppConfig{
			Name:    "Root",
			URL:     "http://192.0.2.1:8080",
			Enabled: true,
			Proxy:   true,
		}

		route := buildSingleProxyRoute(&app, 30*time.Second, "")

		if route == nil {
			t.Fatal("expected non-nil route")
			return
		}
		if route.targetPath != "/" {
			t.Errorf("expected targetPath '/', got %q", route.targetPath)
		}
	})
}

// TestResolveBackendRequestPath tests the backend path resolution logic.
func TestResolveBackendRequestPath(t *testing.T) {
	tests := []struct {
		name       string
		reqPath    string
		targetPath string
		expected   string
	}{
		{
			name:       "root target, simple path",
			reqPath:    "/page",
			targetPath: "/",
			expected:   "/page",
		},
		{
			name:       "root target, root request",
			reqPath:    "/",
			targetPath: "/",
			expected:   "/",
		},
		{
			name:       "subpath target, normal path",
			reqPath:    "/settings",
			targetPath: "/admin",
			expected:   "/admin/settings",
		},
		{
			// A subpath-mounted app serves its whole tree (including its
			// own /api) under the mount prefix, so /api must be prefixed
			// like any other path. Returning it unchanged 404s the app's API.
			name:       "subpath target, API path is prefixed",
			reqPath:    "/api/auth",
			targetPath: "/admin",
			expected:   "/admin/api/auth",
		},
		{
			name:       "subpath target, /api exact is prefixed",
			reqPath:    "/api",
			targetPath: "/admin",
			expected:   "/admin/api",
		},
		{
			// A root-mounted app's /api stays at root (nothing to prefix).
			name:       "root target, API path unchanged",
			reqPath:    "/api/auth",
			targetPath: "/",
			expected:   "/api/auth",
		},
		{
			name:       "empty target path",
			reqPath:    "/page",
			targetPath: "",
			expected:   "/page",
		},
		{
			name:       "subpath target, non-slash path",
			reqPath:    "relative",
			targetPath: "/admin",
			expected:   "/admin/relative",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := resolveBackendRequestPath(tt.reqPath, tt.targetPath)
			if result != tt.expected {
				t.Errorf("resolveBackendRequestPath(%q, %q) = %q, want %q",
					tt.reqPath, tt.targetPath, result, tt.expected)
			}
		})
	}
}

// TestSetProxyHeaders tests that proxy headers are correctly added.
func TestSetProxyHeaders(t *testing.T) {
	t.Run("basic headers", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/proxy/app/page", nil)
		req.RemoteAddr = "192.168.1.100:12345"

		setProxyHeaders(req)

		if got := req.Header.Get("X-Forwarded-For"); got != "192.168.1.100" {
			t.Errorf("X-Forwarded-For = %q, want '192.168.1.100'", got)
		}
		if got := req.Header.Get("X-Real-IP"); got != "192.168.1.100" {
			t.Errorf("X-Real-IP = %q, want '192.168.1.100'", got)
		}
		if got := req.Header.Get("X-Forwarded-Proto"); got != "http" {
			t.Errorf("X-Forwarded-Proto = %q, want 'http'", got)
		}
	})

	t.Run("appends to existing X-Forwarded-For", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/proxy/app/page", nil)
		req.RemoteAddr = "10.0.0.1:5555"
		req.Header.Set("X-Forwarded-For", "1.2.3.4")

		setProxyHeaders(req)

		if got := req.Header.Get("X-Forwarded-For"); got != "1.2.3.4, 10.0.0.1" {
			t.Errorf("X-Forwarded-For = %q, want '1.2.3.4, 10.0.0.1'", got)
		}
	})

	t.Run("preserves existing X-Forwarded-Proto", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/proxy/app/page", nil)
		req.RemoteAddr = "10.0.0.1:5555"
		req.Header.Set("X-Forwarded-Proto", "https")

		setProxyHeaders(req)

		if got := req.Header.Get("X-Forwarded-Proto"); got != "https" {
			t.Errorf("X-Forwarded-Proto = %q, want 'https'", got)
		}
	})
}

// TestForwardedOrDefault covers the nil-means-true convention on
// AppConfig, which mirrors GatewaySite.ForwardedOrDefault.
func TestForwardedOrDefault(t *testing.T) {
	tr, fa := true, false
	cases := []struct {
		name string
		in   *bool
		want bool
	}{
		{"unset defaults to true", nil, true},
		{"explicit true", &tr, true},
		{"explicit false", &fa, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := &config.AppConfig{ForwardedHeaders: tc.in}
			if got := app.ForwardedOrDefault(); got != tc.want {
				t.Errorf("ForwardedOrDefault() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestBuildDirector_ForwardedHeadersDisabled proves the director skips
// the X-Forwarded-* block when an app opts out. Backends fronted by a
// strict Traefik/nginx answer 400 when they receive those headers from
// an untrusted source, so suppressing them is what makes such a backend
// embeddable at all.
func TestBuildDirector_ForwardedHeadersDisabled(t *testing.T) {
	target, err := url.Parse("http://backend.invalid")
	if err != nil {
		t.Fatalf("parse target: %v", err)
	}

	for _, tc := range []struct {
		name      string
		forwarded bool
		wantSet   bool
	}{
		{"enabled sends them", true, true},
		{"disabled suppresses them", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			director := buildDirector("/proxy/app", "", target, nil, "muximux_session", tc.forwarded)
			req := httptest.NewRequest("GET", "/proxy/app/page", nil)
			req.RemoteAddr = "192.168.1.100:12345"

			director(req)

			for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-IP"} {
				got := req.Header.Get(h)
				if tc.wantSet && got == "" {
					t.Errorf("%s was not set but forwarding is enabled", h)
				}
				if !tc.wantSet && got != "" {
					t.Errorf("%s = %q, want empty when forwarding is disabled", h, got)
				}
			}
		})
	}
}

// TestReverseProxy_EnforcesMinRoleAndAllowedGroups covers codebase
// review C1: a non-admin user must not reach /proxy/{slug}/ for an
// app whose min_role excludes them, even if they know the slug.
// Admins always pass; allowed_groups is enforced case-insensitively.
func TestReverseProxy_EnforcesMinRoleAndAllowedGroups(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	}))
	defer backend.Close()

	apps := []config.AppConfig{
		{Name: "AdminOnly", URL: backend.URL, Enabled: true, Proxy: true, MinRole: auth.RoleAdmin},
		{Name: "Restricted", URL: backend.URL, Enabled: true, Proxy: true, AllowedGroups: []string{"ops"}},
	}
	handler := NewReverseProxyHandler(apps, "30s")

	requestAs := func(slug string, role string, groups []string) int {
		req := httptest.NewRequest(http.MethodGet, "/proxy/"+slug+"/", nil)
		ctx := context.WithValue(req.Context(), auth.ContextKeyUser, &auth.User{
			Username: "tester",
			Role:     role,
			Groups:   groups,
		})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req.WithContext(ctx))
		return w.Code
	}

	t.Run("non-admin denied on min_role=admin", func(t *testing.T) {
		if got := requestAs("adminonly", auth.RoleUser, nil); got != http.StatusForbidden {
			t.Errorf("expected 403 for non-admin on admin-only proxy, got %d", got)
		}
	})

	t.Run("admin allowed on min_role=admin", func(t *testing.T) {
		if got := requestAs("adminonly", auth.RoleAdmin, nil); got != http.StatusOK {
			t.Errorf("expected 200 for admin, got %d", got)
		}
	})

	t.Run("user not in allowed_groups denied", func(t *testing.T) {
		if got := requestAs("restricted", auth.RoleUser, []string{"viewers"}); got != http.StatusForbidden {
			t.Errorf("expected 403 for user not in allowed_groups, got %d", got)
		}
	})

	t.Run("user in allowed_groups admitted (case-insensitive)", func(t *testing.T) {
		if got := requestAs("restricted", auth.RoleUser, []string{"OPS"}); got != http.StatusOK {
			t.Errorf("expected 200 for user in 'ops' (case-insensitive), got %d", got)
		}
	})

	t.Run("admin bypasses allowed_groups", func(t *testing.T) {
		if got := requestAs("restricted", auth.RoleAdmin, nil); got != http.StatusOK {
			t.Errorf("expected 200 for admin bypassing allowed_groups, got %d", got)
		}
	})
}

// TestReverseProxy_EnforcesAccessList: access.roles / access.users gate the
// proxy like min_role and allowed_groups. Either list is enough; admins pass.
func TestReverseProxy_EnforcesAccessList(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	handler := NewReverseProxyHandler([]config.AppConfig{{
		Name: "Listed", URL: backend.URL, Enabled: true, Proxy: true,
		Access: config.AppAccessConfig{Roles: []string{auth.RolePowerUser}, Users: []string{"bob"}},
	}}, "30s")
	requestAs := func(username, role string) int {
		req := httptest.NewRequest(http.MethodGet, "/proxy/listed/", nil)
		ctx := context.WithValue(req.Context(), auth.ContextKeyUser, &auth.User{Username: username, Role: role})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req.WithContext(ctx))
		return w.Code
	}
	for _, c := range []struct {
		user, role string
		want       int
	}{
		{"alice", auth.RoleUser, http.StatusForbidden},
		{"carol", auth.RolePowerUser, http.StatusOK},
		{"bob", auth.RoleUser, http.StatusOK},
		{"Bob", auth.RoleUser, http.StatusForbidden},
		{"root", auth.RoleAdmin, http.StatusOK},
	} {
		if got := requestAs(c.user, c.role); got != c.want {
			t.Errorf("%s (%s): status %d, want %d", c.user, c.role, got, c.want)
		}
	}
}

// TestHasRoutes and TestGetRoutes test route introspection methods.
func TestHasRoutes(t *testing.T) {
	t.Run("no routes", func(t *testing.T) {
		handler := NewReverseProxyHandler(nil, "30s")
		if handler.HasRoutes() {
			t.Error("expected HasRoutes() = false for empty handler")
		}
	})

	t.Run("with routes", func(t *testing.T) {
		apps := []config.AppConfig{
			{Name: "App", URL: "http://host:8080", Enabled: true, Proxy: true},
		}
		handler := NewReverseProxyHandler(apps, "30s")
		if !handler.HasRoutes() {
			t.Error("expected HasRoutes() = true")
		}
	})
}

func TestGetRoutes(t *testing.T) {
	apps := []config.AppConfig{
		{Name: "App One", URL: "http://host1:8080", Enabled: true, Proxy: true},
		{Name: "App Two", URL: "http://host2:9090", Enabled: true, Proxy: true},
	}
	handler := NewReverseProxyHandler(apps, "30s")

	routes := handler.GetRoutes()
	if len(routes) != 2 {
		t.Errorf("expected 2 routes, got %d", len(routes))
	}

	routeSet := make(map[string]bool)
	for _, r := range routes {
		routeSet[r] = true
	}
	if !routeSet["app-one"] {
		t.Error("expected route 'app-one'")
	}
	if !routeSet["app-two"] {
		t.Error("expected route 'app-two'")
	}
}

// TestStripIntegrity tests the SRI stripping logic.
// TestRewriteCSSImports tests @import path rewriting.
func TestRewriteCSSImports(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "double-quoted @import",
			input:    `@import "/styles/main.css"`,
			expected: `@import "/proxy/app/styles/main.css"`,
		},
		{
			name:     "single-quoted @import",
			input:    `@import '/fonts/custom.css'`,
			expected: `@import '/proxy/app/fonts/custom.css'`,
		},
		{
			name:     "@import url unquoted",
			input:    `@import url(/vendor/normalize.css)`,
			expected: `@import url(/proxy/app/vendor/normalize.css)`,
		},
		{
			name:     "@import url quoted",
			input:    `@import url("/themes/dark.css")`,
			expected: `@import url("/proxy/app/themes/dark.css")`,
		},
		{
			name:     "already rewritten @import",
			input:    `@import "/proxy/app/styles.css"`,
			expected: `@import "/proxy/app/styles.css"`,
		},
		{
			name:     "already rewritten url @import",
			input:    `@import url(/proxy/app/styles.css)`,
			expected: `@import url(/proxy/app/styles.css)`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.rewriteCSSImports([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteCSSImports() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteSVGHrefs tests SVG use/image href rewriting.
func TestRewriteSVGHrefs(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "use href",
			input:    `<use href="/icons/sprite.svg#icon-home"></use>`,
			expected: `<use href="/proxy/app/icons/sprite.svg#icon-home"></use>`,
		},
		{
			name:     "image href",
			input:    `<image href="/images/logo.svg" width="100"/>`,
			expected: `<image href="/proxy/app/images/logo.svg" width="100"/>`,
		},
		{
			name:     "use xlink:href",
			input:    `<use xlink:href="/sprites.svg#play"></use>`,
			expected: `<use xlink:href="/proxy/app/sprites.svg#play"></use>`,
		},
		{
			name:     "single-quoted href",
			input:    `<use href='/icons/set.svg#arrow'></use>`,
			expected: `<use href='/proxy/app/icons/set.svg#arrow'></use>`,
		},
		{
			name:     "already rewritten",
			input:    `<use href="/proxy/app/icons/sprite.svg#icon"></use>`,
			expected: `<use href="/proxy/app/icons/sprite.svg#icon"></use>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.rewriteSVGHrefs([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteSVGHrefs() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteBaseHref tests <base href> rewriting.
func TestRewriteBaseHref(t *testing.T) {
	tests := []struct {
		name     string
		prefix   string
		target   string
		input    string
		expected string
	}{
		{
			name:     "root base href",
			prefix:   "/proxy/app",
			target:   "",
			input:    `<base href="/">`,
			expected: `<base href="/proxy/app/">`,
		},
		{
			name:     "target path base href",
			prefix:   "/proxy/app",
			target:   "/admin",
			input:    `<base href="/admin/">`,
			expected: `<base href="/proxy/app/">`,
		},
		{
			name:     "already rewritten",
			prefix:   "/proxy/app",
			target:   "",
			input:    `<base href="/proxy/app/">`,
			expected: `<base href="/proxy/app/">`,
		},
		{
			name:     "single-quoted base href",
			prefix:   "/proxy/app",
			target:   "",
			input:    `<base href='/'>`,
			expected: `<base href='/proxy/app/'>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rewriter := newContentRewriter(tt.prefix, tt.target, "")
			result := string(rewriter.rewriteBaseHref([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteBaseHref() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteRootPathURLFunc tests CSS url() root path rewriting.
func TestRewriteRootPathURLFunc(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "url with root path",
			input:    `url("/fonts/roboto.woff2")`,
			expected: `url("/proxy/app/fonts/roboto.woff2")`,
		},
		{
			name:     "url already rewritten",
			input:    `url("/proxy/app/fonts/roboto.woff2")`,
			expected: `url("/proxy/app/fonts/roboto.woff2")`,
		},
		{
			name:     "url single-quoted",
			input:    `url('/images/bg.png')`,
			expected: `url('/proxy/app/images/bg.png')`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.rewriteRootPathURLFunc([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteRootPathURLFunc() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteImageSet tests CSS image-set() rewriting.
func TestRewriteImageSet(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "image-set with paths",
			input:    `image-set("/img/1x.png" 1x, "/img/2x.png" 2x)`,
			expected: `image-set("/proxy/app/img/1x.png" 1x, "/proxy/app/img/2x.png" 2x)`,
		},
		{
			name:     "already rewritten",
			input:    `image-set("/proxy/app/img/1x.png" 1x)`,
			expected: `image-set("/proxy/app/img/1x.png" 1x)`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.rewriteImageSet([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteImageSet() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteModuleImports tests ES module import/export rewriting.
func TestRewriteModuleImports(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "dynamic import",
			input:    `import('/chunk.js')`,
			expected: `import('/proxy/app/chunk.js')`,
		},
		{
			name:     "dynamic import double quotes",
			input:    `import("/_nuxt/pages/recipe.mjs")`,
			expected: `import("/proxy/app/_nuxt/pages/recipe.mjs")`,
		},
		{
			name:     "static import named",
			input:    `import { createApp } from '/_nuxt/vue.mjs'`,
			expected: `import { createApp } from '/proxy/app/_nuxt/vue.mjs'`,
		},
		{
			name:     "static import default",
			input:    `import App from '/components/App.js'`,
			expected: `import App from '/proxy/app/components/App.js'`,
		},
		{
			name:     "static import namespace",
			input:    `import * as utils from "/lib/utils.mjs"`,
			expected: `import * as utils from "/proxy/app/lib/utils.mjs"`,
		},
		{
			name:     "export from",
			input:    `export { default } from '/modules/foo.js'`,
			expected: `export { default } from '/proxy/app/modules/foo.js'`,
		},
		{
			name:     "export all",
			input:    `export * from '/modules/bar.js'`,
			expected: `export * from '/proxy/app/modules/bar.js'`,
		},
		{
			name:     "side-effect import",
			input:    `import '/polyfill.js'`,
			expected: `import '/proxy/app/polyfill.js'`,
		},
		{
			name:     "already proxied dynamic import",
			input:    `import('/proxy/app/chunk.js')`,
			expected: `import('/proxy/app/chunk.js')`,
		},
		{
			name:     "relative import unchanged",
			input:    `import './relative.js'`,
			expected: `import './relative.js'`,
		},
		{
			name:     "bare specifier unchanged",
			input:    `import 'lodash'`,
			expected: `import 'lodash'`,
		},
		{
			name:     "multiple dynamic imports in minified code",
			input:    `import("/a.js");import("/b.js")`,
			expected: `import("/proxy/app/a.js");import("/proxy/app/b.js")`,
		},
		{
			name:     "minified static imports",
			input:    `import{foo}from"/path1.js";import{bar}from"/path2.js"`,
			expected: `import{foo}from"/proxy/app/path1.js";import{bar}from"/proxy/app/path2.js"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.rewriteModuleImports([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteModuleImports() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteResponseBodyGzip tests response body rewriting with gzip encoding.
func TestRewriteResponseBodyGzip(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	// Create gzipped content
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	original := `<html><link href="/style.css"></html>`
	if _, err := gzw.Write([]byte(original)); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}

	resp := &http.Response{
		Header:        make(http.Header),
		Body:          io.NopCloser(bytes.NewReader(buf.Bytes())),
		ContentLength: int64(buf.Len()),
	}
	resp.Header.Set("Content-Type", "text/html")
	resp.Header.Set("Content-Encoding", "gzip")

	if err := rewriteResponseBody(resp, rewriter); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rewritten, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(rewritten), "/proxy/app/style.css") {
		t.Errorf("expected rewritten gzipped content, got: %s", string(rewritten))
	}
	// Content-Encoding should be removed after decompression
	if resp.Header.Get("Content-Encoding") != "" {
		t.Error("expected Content-Encoding to be removed")
	}
}

// TestRewriteRootPathAttrs tests attribute root path rewriting.
func TestRewriteRootPathAttrs(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "href with root path",
			input:    `href="/dashboard/index.html"`,
			expected: `href="/proxy/app/dashboard/index.html"`,
		},
		{
			name:     "src with root path",
			input:    `src="/js/app.js"`,
			expected: `src="/proxy/app/js/app.js"`,
		},
		{
			name:     "already has proxy prefix",
			input:    `href="/proxy/app/index.html"`,
			expected: `href="/proxy/app/index.html"`,
		},
		{
			name:     "srcset skipped",
			input:    `srcset="/img/sm.jpg 1x"`,
			expected: `srcset="/img/sm.jpg 1x"`,
		},
		{
			name:     "single-quoted attr",
			input:    `href='/styles/main.css'`,
			expected: `href='/proxy/app/styles/main.css'`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.rewriteRootPathAttrs([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteRootPathAttrs() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

func TestStripIntegrity(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			// Attributes are renamed, never removed: the browser ignores a
			// data-muximux-* attribute, and no quote leaves the document.
			name:     "disable integrity and crossorigin attributes",
			input:    `<script src="/app.js" integrity="sha256-abc123" crossorigin="anonymous"></script>`,
			expected: `<script src="/app.js" data-muximux-integrity="sha256-abc123" data-muximux-crossorigin="anonymous"></script>`,
		},
		{
			name:     "single-quoted integrity attribute",
			input:    `<link rel='stylesheet' href='a.css' integrity='sha384-x'>`,
			expected: `<link rel='stylesheet' href='a.css' data-muximux-integrity='sha384-x'>`,
		},
		{
			name:     "a longer attribute name is not touched",
			input:    `<div data-integrity="x" xcrossorigin="y"></div>`,
			expected: `<div data-integrity="x" xcrossorigin="y"></div>`,
		},
		{
			name:     "disable dynamic SRI",
			input:    `b.integrity=b.sriHashes[c],`,
			expected: `b.integrityOff=b.sriHashes[c],`,
		},
		{
			name:     "neutralize sriHashes object",
			input:    `b.sriHashes={foo:"bar",baz:"qux"}`,
			expected: `b.sriHashes=1?{}:{foo:"bar",baz:"qux"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.stripIntegrity([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("stripIntegrity() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

// TestRewriteScriptPreservesJSStringLiterals guards against #371: the HTML
// integrity/crossorigin attribute stripper false-matched those words inside
// minified JS string literals and corrupted the script. The JS path must
// neutralise only webpack's dynamic SRI, never the attribute form.
func TestRewriteScriptPreservesJSStringLiterals(t *testing.T) {
	rewriter := newContentRewriter("/proxy/bazarr", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			// The exact Bazarr construct that broke (#371): builds the CSS
			// selector [crossorigin="<a>"]. Must pass through untouched.
			name:     "crossorigin in JS string literal is preserved",
			input:    `o+='[crossorigin="'+a+'"]'`,
			expected: `o+='[crossorigin="'+a+'"]'`,
		},
		{
			name:     "integrity word in JS string literal is preserved",
			input:    `t='<link integrity="'+h+'">'`,
			expected: `t='<link integrity="'+h+'">'`,
		},
		{
			// Webpack dynamic SRI must still be neutralised in JS.
			name:     "webpack dynamic SRI still neutralised",
			input:    `b.integrity=b.sriHashes[c],b.sriHashes={x:"y"}`,
			expected: `b.integrityOff=b.sriHashes[c],b.sriHashes=1?{}:{x:"y"}`,
		},
		{
			// A regex literal that mentions import(...) must not be
			// touched: no quoted absolute-path specifier is present.
			name:     "regex literal referencing import is preserved",
			input:    `var re=/import\(["']\/[^"']+["']\)/g;`,
			expected: `var re=/import\(["']\/[^"']+["']\)/g;`,
		},
		{
			// Dynamic import with a non-literal (concatenated) argument
			// is not a static specifier and must be left alone.
			name:     "dynamic import with non-literal arg is preserved",
			input:    `import("/"+name)`,
			expected: `import("/"+name)`,
		},
		{
			// The urlBase heuristic must skip member/qualified names: the
			// identifier-boundary guard means `x.baseUrl=""` is not an
			// app-base-path config and stays untouched.
			name:     "member-access baseUrl is not treated as base config",
			input:    `obj.baseUrl="";other.baseUrl="x"`,
			expected: `obj.baseUrl="";other.baseUrl="x"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.rewriteScript([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("rewriteScript() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

func TestStripMetaCSP(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			// The tag stays; http-equiv is renamed, so the browser does
			// not apply the policy.
			name:     "disable meta CSP tag",
			input:    `<head><meta http-equiv="Content-Security-Policy" content="default-src 'self'; script-src 'nonce-abc123'"><script src="/app.js"></script></head>`,
			expected: `<head><meta data-muximux-http-equiv="Content-Security-Policy" content="default-src 'self'; script-src 'nonce-abc123'"><script src="/app.js"></script></head>`,
		},
		{
			name:     "disable meta CSP case-insensitive",
			input:    `<meta HTTP-EQUIV="content-security-policy" content="script-src 'self'">`,
			expected: `<meta data-muximux-HTTP-EQUIV="content-security-policy" content="script-src 'self'">`,
		},
		{
			name:     "disable report-only variant",
			input:    `<meta http-equiv="Content-Security-Policy-Report-Only" content="default-src 'self'">`,
			expected: `<meta data-muximux-http-equiv="Content-Security-Policy-Report-Only" content="default-src 'self'">`,
		},
		{
			name:     "self-closing meta",
			input:    `<meta http-equiv="Content-Security-Policy" content="default-src 'self'" />`,
			expected: `<meta data-muximux-http-equiv="Content-Security-Policy" content="default-src 'self'" />`,
		},
		{
			name:     "http-equiv after content",
			input:    `<meta content="default-src 'self'" http-equiv="Content-Security-Policy">`,
			expected: `<meta content="default-src 'self'" data-muximux-http-equiv="Content-Security-Policy">`,
		},
		{
			name:     "leave other meta tags untouched",
			input:    `<meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'self'"><meta name="viewport" content="width=device-width">`,
			expected: `<meta charset="utf-8"><meta data-muximux-http-equiv="Content-Security-Policy" content="default-src 'self'"><meta name="viewport" content="width=device-width">`,
		},
		{
			name:     "another http-equiv is not touched",
			input:    `<meta http-equiv="refresh" content="5">`,
			expected: `<meta http-equiv="refresh" content="5">`,
		},
		{
			name:     "no CSP meta present",
			input:    `<meta charset="utf-8"><title>Test</title>`,
			expected: `<meta charset="utf-8"><title>Test</title>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(rewriter.stripMetaCSP([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("stripMetaCSP() =\n  got:  %q\n  want: %q", result, tt.expected)
			}
		})
	}
}

func TestStripEmbeddingHeaders(t *testing.T) {
	// Verify that modifyResponse strips headers that prevent iframe embedding.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("Permissions-Policy", "fullscreen=(), clipboard-write=()")
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head></head><body>ok</body></html>`))
	}))
	defer backend.Close()

	apps := []config.AppConfig{
		{Name: "TestApp", URL: backend.URL, Enabled: true, Proxy: true},
	}
	handler := NewReverseProxyHandler(apps, "30s")

	req := httptest.NewRequest("GET", "/proxy/testapp/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	for _, hdr := range []string{"X-Frame-Options", "Content-Security-Policy", "Permissions-Policy"} {
		if v := rec.Header().Get(hdr); v != "" {
			t.Errorf("expected %s header to be stripped, got %q", hdr, v)
		}
	}
}

func TestStripMetaCSPInRewriteResponseBody(t *testing.T) {
	// Verify that meta CSP tags are disabled during full HTML body rewriting.
	rewriter := newContentRewriter("/proxy/app", "", "")

	body := `<html><head><meta http-equiv="Content-Security-Policy" content="script-src 'nonce-abc123'"><script src="/app.js"></script></head></html>`
	resp := &http.Response{
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
	resp.Header.Set("Content-Type", "text/html")

	err := rewriteResponseBody(resp, rewriter)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rewritten, _ := io.ReadAll(resp.Body)
	result := string(rewritten)
	if strings.Contains(result, ` http-equiv="Content-Security-Policy"`) ||
		!strings.Contains(result, `data-muximux-http-equiv="Content-Security-Policy"`) {
		t.Errorf("expected meta CSP tag to be disabled, got: %s", result)
	}
	if !strings.Contains(result, "/proxy/app/app.js") {
		t.Errorf("expected script src to be rewritten, got: %s", result)
	}
}

func TestInterceptorScriptIframeIsolation(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")
	script := string(rewriter.interceptorScript())

	// The interceptor must override window.parent and window.top so proxied
	// apps cannot detect they are embedded in an iframe.
	if !strings.Contains(script, `Object.defineProperty(window,"parent"`) {
		t.Error("interceptor script should override window.parent")
	}
	if !strings.Contains(script, `Object.defineProperty(window,"top"`) {
		t.Error("interceptor script should override window.top")
	}

	// The proxy prefix variable must be declared before the window isolation
	// check, since the check compares window.parent.location.pathname against P.
	prefixIdx := strings.Index(script, `var P="`)
	isolationIdx := strings.Index(script, `window.parent.location.pathname.indexOf(P)`)
	if prefixIdx == -1 || isolationIdx == -1 || prefixIdx > isolationIdx {
		t.Error("proxy prefix declaration must appear before the window isolation check")
	}

	// When the parent is within the same proxy app (internal sub-iframe),
	// window.parent must NOT be overridden so internal communication works
	// (e.g. qBittorrent's download dialog reading preferences from parent cache).
	if !strings.Contains(script, `window.parent.location.pathname.indexOf(P)===0`) {
		t.Error("interceptor should check if parent is within same proxy app before overriding")
	}
}

func TestInterceptorScriptURLCoverage(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")
	script := string(rewriter.interceptorScript())

	// R() should exclude protocol-relative URLs (//host/path) from rewriting.
	// The u[1]!=="/" check prevents //cdn.example.com from being prefixed.
	if !strings.Contains(script, `u[1]!=="/"`) {
		t.Error("R() should exclude protocol-relative URLs (//host/path)")
	}

	// R() should handle relative URLs (css/style.css, api/data) by prepending
	// the proxy prefix, so they resolve correctly even after replaceState
	// strips the prefix from the document URL.
	if !strings.Contains(script, `u.indexOf(":")===-1)return P+"/"+u`) {
		t.Error("R() should rewrite relative URLs by prepending proxy prefix")
	}

	// Property setters should cover iframe.src and link.href for dynamically
	// created elements (e.g. SPAs injecting stylesheets or sub-iframes).
	if !strings.Contains(script, `W(HTMLIFrameElement,"src")`) {
		t.Error("interceptor should override HTMLIFrameElement.src setter")
	}
	if !strings.Contains(script, `W(HTMLLinkElement,"href")`) {
		t.Error("interceptor should override HTMLLinkElement.href setter")
	}

	// MutationObserver should watch href and srcset attributes in addition
	// to src and poster, so innerHTML-injected links and responsive images
	// get rewritten.
	if !strings.Contains(script, `"href":1`) {
		t.Error("MutationObserver urlAttrs should include href")
	}
	if !strings.Contains(script, `attributeFilter:["src","poster","href","srcset","action","data","formaction"]`) {
		t.Error("MutationObserver should filter on src, poster, href, srcset, action, data, and formaction")
	}
	if !strings.Contains(script, `fixSrcset`) {
		t.Error("interceptor should include fixSrcset for dynamic srcset rewriting")
	}

	// Anchor href and form action setters should be intercepted so SPAs
	// setting a.href = "/page" or form.action = "/submit" get rewritten.
	if !strings.Contains(script, `W(HTMLAnchorElement,"href")`) {
		t.Error("interceptor should override HTMLAnchorElement.href setter")
	}
	if !strings.Contains(script, `W(HTMLFormElement,"action")`) {
		t.Error("interceptor should override HTMLFormElement.action setter")
	}
	if !strings.Contains(script, `"action":1`) {
		t.Error("MutationObserver urlAttrs should include action")
	}

	// Object data and formaction setters should be intercepted for <object>
	// embeds and submit button overrides.
	if !strings.Contains(script, `W(HTMLObjectElement,"data")`) {
		t.Error("interceptor should override HTMLObjectElement.data setter")
	}
	if !strings.Contains(script, `W(HTMLButtonElement,"formAction")`) {
		t.Error("interceptor should override HTMLButtonElement.formAction setter")
	}
	if !strings.Contains(script, `W(HTMLInputElement,"formAction")`) {
		t.Error("interceptor should override HTMLInputElement.formAction setter")
	}
	if !strings.Contains(script, `"data":1`) {
		t.Error("MutationObserver urlAttrs should include data")
	}
	if !strings.Contains(script, `"formaction":1`) {
		t.Error("MutationObserver urlAttrs should include formaction")
	}

	// Worker/SharedWorker constructors should be patched so worker scripts
	// load through the proxy instead of from the Muximux origin.
	if !strings.Contains(script, `window.Worker=function`) {
		t.Error("interceptor should patch Worker constructor")
	}
	if !strings.Contains(script, `window.SharedWorker=function`) {
		t.Error("interceptor should patch SharedWorker constructor")
	}

	// Location.prototype.pathname getter should be overridden to strip
	// the proxy prefix, so SPA code always sees clean paths.
	if !strings.Contains(script, `Location.prototype,"pathname"`) {
		t.Error("interceptor should attempt to patch Location.prototype.pathname getter")
	}

	// Location.prototype.href getter+setter should be overridden to strip
	// the proxy prefix from reads and add it on writes.
	if !strings.Contains(script, `Location.prototype,"href"`) {
		t.Error("interceptor should attempt to patch Location.prototype.href getter+setter")
	}

	// Location.prototype.toString should return the patched href.
	if !strings.Contains(script, `Location.prototype.toString=function`) {
		t.Error("interceptor should override Location.prototype.toString")
	}

	// document.URL and document.documentURI should be overridden to match
	// the patched href, so frameworks reading these see clean URLs.
	if !strings.Contains(script, `Document.prototype,"URL"`) {
		t.Error("interceptor should attempt to patch Document.prototype.URL getter")
	}
	if !strings.Contains(script, `Document.prototype,"documentURI"`) {
		t.Error("interceptor should attempt to patch Document.prototype.documentURI getter")
	}

	// Element.prototype.setAttribute should be wrapped so that libraries using
	// el.setAttribute("src", url) (e.g. MooTools) get synchronous URL rewriting.
	// Without this, only the MutationObserver catches setAttribute calls, but it
	// fires asynchronously — too late for <script> elements.
	if !strings.Contains(script, `Element.prototype.setAttribute=function`) {
		t.Error("interceptor should patch Element.prototype.setAttribute for synchronous URL rewriting")
	}
	if !strings.Contains(script, `_sA.call(this,n,v)`) {
		t.Error("patched setAttribute should delegate to original _sA")
	}

	// HTMLImageElement.srcset property setter should parse comma-separated
	// "url descriptor" pairs and rewrite each URL individually via R().
	if !strings.Contains(script, `HTMLImageElement.prototype,"srcset"`) {
		t.Error("interceptor should override HTMLImageElement.srcset setter")
	}

	// HTMLBaseElement.href setter should be intercepted so <base href="/">
	// set via JS goes through the proxy prefix.
	if !strings.Contains(script, `W(HTMLBaseElement,"href")`) {
		t.Error("interceptor should override HTMLBaseElement.href setter")
	}

	// Audio constructor should be wrapped so new Audio('/sound.mp3')
	// rewrites the URL via R(). The src setter (via W()) only catches
	// subsequent audio.src = url assignments, not the constructor arg.
	if !strings.Contains(script, `window.Audio=function`) {
		t.Error("interceptor should patch Audio constructor")
	}

	// CSSStyleSheet.insertRule should rewrite url() references in CSS rules
	// so dynamically injected styles load resources through the proxy.
	if !strings.Contains(script, `CSSStyleSheet.prototype.insertRule`) {
		t.Error("interceptor should patch CSSStyleSheet.prototype.insertRule")
	}
	if !strings.Contains(script, `_iR.call(`) && !strings.Contains(script, `_iR.apply(`) {
		t.Error("patched insertRule should delegate to original _iR")
	}

	// insertAdjacentHTML should synchronously fix URLs in injected HTML,
	// because MutationObserver fires too late for <script> elements.
	if !strings.Contains(script, `Element.prototype.insertAdjacentHTML=function`) {
		t.Error("interceptor should patch Element.prototype.insertAdjacentHTML")
	}
	if !strings.Contains(script, `_iAH.call(`) && !strings.Contains(script, `_iAH.apply(`) {
		t.Error("patched insertAdjacentHTML should delegate to original _iAH")
	}
}

func TestInterceptorScriptHistoryAPI(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")
	script := string(rewriter.interceptorScript())

	// The interceptor must strip the proxy prefix from location.pathname on
	// initial load (fallback when getter patches fail), and use the _pG flag
	// to conditionally skip the strip when getter patches succeeded.
	if !strings.Contains(script, `var _pG=false`) {
		t.Error("interceptor should declare _pG flag for getter patch detection")
	}
	if !strings.Contains(script, `if(!_pG){var _il=location.pathname`) {
		t.Error("interceptor should conditionally strip proxy prefix from initial URL")
	}

	// history.pushState/replaceState must be patched to add the proxy prefix,
	// so "Reload frame" requests hit the correct /proxy/slug/... path.
	if !strings.Contains(script, `history.pushState=function`) {
		t.Error("interceptor should patch history.pushState")
	}
	if !strings.Contains(script, `history.replaceState=function`) {
		t.Error("interceptor should patch history.replaceState")
	}

	// When Location.prototype.pathname is non-configurable (Chrome), the proxy
	// prefix added by R() in pushState/replaceState makes location.pathname
	// return the prefixed path. Framework routers reading it during init would
	// fail. The init guard (_sR flag + _S strip helper) keeps the URL clean
	// during the synchronous initialization phase.
	if !strings.Contains(script, `var _sR=!_pG`) {
		t.Error("interceptor should declare _sR init-strip flag based on _pG")
	}
	if !strings.Contains(script, `function _S()`) {
		t.Error("interceptor should define _S strip helper for init guard")
	}
	if !strings.Contains(script, `if(_sR)_S()`) {
		t.Error("interceptor pushState/replaceState should call _S() during init phase")
	}
	// The strip must stay active for the lifetime of the document. SPAs
	// whose first navigation waits on a network round trip (an auth check,
	// a config fetch) navigate after the window load event; if the guard
	// switched off at load and the prefix were restored, a router reading
	// window.location after its own pushState would see /proxy/slug/login,
	// match nothing, and redirect again (Dispatcharr looped on
	// /login?next=/proxy/slug/login?next=... until the URL was megabytes).
	if strings.Contains(script, `_sR=false`) {
		t.Error("interceptor must not deactivate the strip guard at load; late-navigating routers read the prefixed URL and loop")
	}
	if strings.Contains(script, `function _rP()`) {
		t.Error("interceptor must not restore the proxy prefix at load; the URL stays clean and the shell rescues misrouted frames via window.name")
	}

	// A popstate listener (capture phase) must strip the prefix before the
	// SPA's own popstate handler reads location.pathname on back/forward.
	// Wrapped in if(!_pG) since getter patches make it unnecessary.
	if !strings.Contains(script, `if(!_pG){window.addEventListener("popstate"`) {
		t.Error("interceptor should conditionally add popstate listener to strip prefix on back/forward")
	}

	// location.assign and location.replace should be patched so programmatic
	// navigation goes through the proxy.
	if !strings.Contains(script, `Location.prototype.assign=function`) {
		t.Error("interceptor should patch Location.prototype.assign")
	}
	if !strings.Contains(script, `Location.prototype.replace=function`) {
		t.Error("interceptor should patch Location.prototype.replace")
	}

	// When Location.prototype.href is non-configurable (Chrome), the
	// Navigation API should intercept location.href assignments and redirect
	// them through the proxy. Guarded by !_pG (skipped when getter patches work).
	if !strings.Contains(script, `if(!_pG&&window.navigation)`) {
		t.Error("interceptor should use Navigation API as fallback for non-configurable href setter")
	}
	if !strings.Contains(script, `e.preventDefault()`) {
		t.Error("interceptor Navigation API handler should cancel unprefixed navigations")
	}
	// Reloads keep replace semantics so the frame's history does not gain
	// an entry for what the user experienced as a refresh.
	if !strings.Contains(script, `var rep=e.navigationType==="reload"||e.navigationType==="replace";`) ||
		!strings.Contains(script, `(rep?_lr:_la).call(location,P+u.pathname+u.search+u.hash)`) {
		t.Error("interceptor Navigation API handler should use replace semantics for reload/replace navigations")
	}
	// assign/replace are unforgeable own properties of the location instance
	// in every engine, so Location.prototype.assign is undefined and the
	// handler used to throw (swallowed by its try/catch) after cancelling
	// the navigation. Capture the instance methods.
	if !strings.Contains(script, `var _la=location.assign;`) || !strings.Contains(script, `var _lr=location.replace;`) {
		t.Error("interceptor must capture location.assign/replace from the instance, not Location.prototype")
	}
	// Same-document navigations (pushState/replaceState/hash) are the shim's
	// own business and are never redirected; a working _lr would otherwise
	// turn the initial prefix strip into a real navigation and loop.
	if !strings.Contains(script, `if(_skip||e.destination.sameDocument||!e.canIntercept`) {
		t.Error("interceptor Navigation API handler must ignore same-document navigations")
	}

	// Workers do not run the page interceptor. A worker started from a
	// blob: URL (mpegts.js, webworkify bundles) is restarted from a new
	// blob carrying the worker prelude, so its fetch/XHR/WebSocket calls
	// reach the app (Dispatcharr's player fetched /proxy/ts/stream/<id>
	// from such a worker and got Muximux's 404).
	if !strings.Contains(script, `var WP="`) {
		t.Error("interceptor should embed the worker prelude")
	}
	if !strings.Contains(script, `u.slice(0,5)==="blob:"`) || !strings.Contains(script, `new Blob([d,WP,"\n",s]`) {
		t.Error("interceptor should rebuild blob: workers with the prelude in front")
	}
	// A replacement blob whose worker fails to start is revoked at once
	// rather than held until the document unloads.
	if !strings.Contains(script, `catch(e){if(b)URL.revokeObjectURL(b);return null}`) {
		t.Error("interceptor should revoke the replacement blob when the worker fails to start")
	}
	if !strings.Contains(script, `var _us=`+jsUseStrictScanner+`;`) || !strings.Contains(script, `var d=_us(s)?`) {
		t.Error("interceptor should detect a use strict directive with the shared prologue scanner")
	}
	if n := strings.Count(script, `</script`); n != 1 {
		t.Errorf("interceptor contains %d closing script tags, want only its own; the embedded worker prelude must not terminate it", n)
	}

	// window.open should be patched so popups navigate through the proxy.
	if !strings.Contains(script, `window.open=function`) {
		t.Error("interceptor should patch window.open")
	}

	// navigator.sendBeacon should be patched for analytics/logging requests.
	if !strings.Contains(script, `navigator.sendBeacon=function`) {
		t.Error("interceptor should patch navigator.sendBeacon")
	}
}

func TestInterceptorScriptStorageIsolation(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")
	script := string(rewriter.interceptorScript())

	// The interceptor should save references to the real storage objects
	// before overriding them.
	if !strings.Contains(script, `var _ls=window.localStorage,_ss=window.sessionStorage`) {
		t.Error("interceptor should save references to real localStorage and sessionStorage")
	}

	// The NS (namespace) function should create a storage wrapper that
	// prefixes keys with the proxy path to isolate each app's storage.
	if !strings.Contains(script, `function NS(s)`) {
		t.Error("interceptor should define NS function for storage namespacing")
	}

	// Keys should be prefixed with the proxy path and "::" separator.
	if !strings.Contains(script, `var px=P+"::"`) {
		t.Error("interceptor storage should use proxy path + '::' as key prefix")
	}

	// The wrapper must implement the full Storage API: getItem, setItem,
	// removeItem, clear, key, and length.
	for _, method := range []string{"getItem", "setItem", "removeItem", "clear", "key"} {
		if !strings.Contains(script, method+":function") {
			t.Errorf("interceptor storage wrapper should implement %s", method)
		}
	}

	// ES6 Proxy should be used (when available) so property access syntax
	// like localStorage["key"] = val also goes through the namespace.
	if !strings.Contains(script, `new Proxy(m,{`) {
		t.Error("interceptor should use ES6 Proxy for storage property access")
	}

	// The Proxy should handle ownKeys so Object.keys(localStorage) only
	// returns this app's keys (un-prefixed).
	if !strings.Contains(script, `ownKeys:function`) {
		t.Error("interceptor storage Proxy should implement ownKeys trap")
	}

	// window.localStorage and window.sessionStorage should be overridden
	// with the namespaced wrappers.
	if !strings.Contains(script, `"localStorage",{value:NS(_ls)`) {
		t.Error("interceptor should override window.localStorage with namespaced wrapper")
	}
	if !strings.Contains(script, `"sessionStorage",{value:NS(_ss)`) {
		t.Error("interceptor should override window.sessionStorage with namespaced wrapper")
	}

	// Verify the prefix uses the actual proxy path.
	rewriter2 := newContentRewriter("/proxy/mealie", "/mealie", "mealie.local")
	script2 := string(rewriter2.interceptorScript())
	if !strings.Contains(script2, `"/proxy/mealie"`) {
		t.Error("interceptor storage prefix should use the actual proxy path")
	}
}

func TestInjectInterceptorSkipsScriptEmbeddedHead(t *testing.T) {
	rewriter := newContentRewriter("/proxy/qbittorrent", "", "")

	t.Run("normal document-level head", func(t *testing.T) {
		content := []byte(`<html><head><title>Test</title></head></html>`)
		result := rewriter.injectInterceptor(content, "/")
		if !strings.Contains(string(result), "data-muximux-proxy") {
			t.Error("interceptor should be injected into document-level <head>")
		}
	})

	t.Run("head inside script tag is skipped", func(t *testing.T) {
		// This simulates qBittorrent's rss.html where <head> only appears
		// inside a JavaScript template literal within a <script> block.
		content := []byte(`<div><script>"use strict";el.srcdoc=` + "`" +
			`<html><head><link href="style.css"></head><body></body></html>` + "`" +
			`;</script></div>`)
		result := rewriter.injectInterceptor(content, "/")
		if strings.Contains(string(result), "data-muximux-proxy") {
			t.Error("interceptor must NOT be injected into <head> that appears inside a <script> block")
		}
	})

	t.Run("head after script block is fine", func(t *testing.T) {
		// A document where script appears before head — head is outside
		content := []byte(`<html><script>var x = 1;</script><head><title>Test</title></head></html>`)
		result := rewriter.injectInterceptor(content, "/")
		if !strings.Contains(string(result), "data-muximux-proxy") {
			t.Error("interceptor should be injected into <head> that appears after a closed <script> block")
		}
	})

	t.Run("no head at all", func(t *testing.T) {
		content := []byte(`<div><p>No head tag here</p></div>`)
		result := rewriter.injectInterceptor(content, "/")
		if strings.Contains(string(result), "data-muximux-proxy") {
			t.Error("interceptor should not be injected when no <head> exists")
		}
	})

	t.Run("header tag is not confused with head", func(t *testing.T) {
		content := []byte(`<html><header>Not a head tag</header></html>`)
		result := rewriter.injectInterceptor(content, "/")
		if strings.Contains(string(result), "data-muximux-proxy") {
			t.Error("interceptor should not be injected into <header> tag")
		}
	})
}

func TestInjectInterceptorBaseTag(t *testing.T) {
	rewriter := newContentRewriter("/proxy/qbittorrent", "", "")

	t.Run("injects base tag when none exists", func(t *testing.T) {
		content := []byte(`<html><head><title>qBittorrent</title></head><body></body></html>`)
		result := string(rewriter.injectInterceptor(content, "/"))
		if !strings.Contains(result, `<base href="/proxy/qbittorrent/">`) {
			t.Error("should inject <base> tag when document has no existing <base>")
		}
	})

	t.Run("anchors base at the document directory for non-root pages", func(t *testing.T) {
		// A document served at /proxy/qbittorrent/docs/page.html must get a
		// <base> at its own directory, so a relative asset (e.g. img.png)
		// resolves to /proxy/qbittorrent/docs/img.png, not the proxy root.
		content := []byte(`<html><head><title>Docs</title></head><body></body></html>`)
		result := string(rewriter.injectInterceptor(content, "/docs/page.html"))
		if !strings.Contains(result, `<base href="/proxy/qbittorrent/docs/">`) {
			t.Errorf("base should be anchored at the document directory; got: %s", result)
		}
	})

	t.Run("escapes the document path so it cannot break out of the href attribute", func(t *testing.T) {
		// docPath is derived from the request URL path (attacker-influenced). A
		// path carrying a quote and angle brackets must not break out of the
		// <base href="..."> attribute and inject markup - proxied content shares
		// the Muximux origin, so that would be reflected XSS.
		content := []byte(`<html><head><title>X</title></head><body></body></html>`)
		result := string(rewriter.injectInterceptor(content, `/a"><script>alert(1)</script>/`))
		if strings.Contains(result, `"><script>alert(1)</script>`) {
			t.Errorf("base href did not escape the document path; XSS breakout present:\n%s", result)
		}
		if strings.Contains(result, "<script>alert(1)</script>") {
			t.Errorf("unescaped <script> reached the document:\n%s", result)
		}
	})

	t.Run("base tag appears before interceptor script", func(t *testing.T) {
		content := []byte(`<html><head><title>Test</title></head><body></body></html>`)
		result := string(rewriter.injectInterceptor(content, "/"))
		baseIdx := strings.Index(result, `<base href=`)
		scriptIdx := strings.Index(result, `<script data-muximux-proxy`)
		if baseIdx < 0 || scriptIdx < 0 {
			t.Fatalf("missing base (%d) or script (%d)", baseIdx, scriptIdx)
		}
		if baseIdx >= scriptIdx {
			t.Error("<base> tag must appear before the interceptor script")
		}
	})

	t.Run("skips injection when base tag already exists", func(t *testing.T) {
		content := []byte(`<html><head><base href="/admin/"><title>Pi-hole</title></head><body></body></html>`)
		result := string(rewriter.injectInterceptor(content, "/"))
		if strings.Contains(result, `<base href="/proxy/qbittorrent/">`) {
			t.Error("should NOT inject <base> tag when document already has one")
		}
	})

	t.Run("skips injection for self-closing base tag", func(t *testing.T) {
		content := []byte(`<html><head><base href="/app/" /><title>App</title></head><body></body></html>`)
		result := string(rewriter.injectInterceptor(content, "/"))
		count := strings.Count(result, "<base ")
		if count != 1 {
			t.Errorf("expected exactly 1 <base> tag, got %d", count)
		}
	})
}

func TestRewriteResponseBodyETagStripping(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "example.com")

	tests := []struct {
		name             string
		contentType      string
		body             string
		hasETag          bool
		hasLastModified  bool
		wantETag         bool
		wantLastModified bool
	}{
		{
			name:             "strip ETag and Last-Modified from rewritten HTML",
			contentType:      "text/html",
			body:             "<html><head></head><body>hello</body></html>",
			hasETag:          true,
			hasLastModified:  true,
			wantETag:         false,
			wantLastModified: false,
		},
		{
			name:             "strip from CSS",
			contentType:      "text/css",
			body:             "body { color: red; }",
			hasETag:          true,
			hasLastModified:  true,
			wantETag:         false,
			wantLastModified: false,
		},
		{
			name:             "strip from JavaScript",
			contentType:      "application/javascript",
			body:             "console.log('hello');",
			hasETag:          true,
			hasLastModified:  true,
			wantETag:         false,
			wantLastModified: false,
		},
		{
			name:             "keep ETag on non-rewritable content (image)",
			contentType:      "image/png",
			body:             "PNG binary data",
			hasETag:          true,
			hasLastModified:  true,
			wantETag:         true,
			wantLastModified: true,
		},
		{
			name:             "no ETag present - no error",
			contentType:      "text/html",
			body:             "<html><head></head><body></body></html>",
			hasETag:          false,
			hasLastModified:  false,
			wantETag:         false,
			wantLastModified: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{
				Header:        make(http.Header),
				Body:          io.NopCloser(strings.NewReader(tt.body)),
				ContentLength: int64(len(tt.body)),
			}
			resp.Header.Set("Content-Type", tt.contentType)
			if tt.hasETag {
				resp.Header.Set("ETag", `"abc123"`)
			}
			if tt.hasLastModified {
				resp.Header.Set("Last-Modified", "Mon, 10 Mar 2026 00:00:00 GMT")
			}

			_ = rewriteResponseBody(resp, rewriter)

			gotETag := resp.Header.Get("ETag") != ""
			gotLastModified := resp.Header.Get("Last-Modified") != ""

			if gotETag != tt.wantETag {
				t.Errorf("ETag present = %v, want %v", gotETag, tt.wantETag)
			}
			if gotLastModified != tt.wantLastModified {
				t.Errorf("Last-Modified present = %v, want %v", gotLastModified, tt.wantLastModified)
			}
		})
	}
}

func TestInterceptorScriptNotificationShim(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")
	script := string(rewriter.interceptorScript())

	// The shim replaces window.Notification so proxied apps can use the
	// standard API without knowing about the Muximux bridge.
	if !strings.Contains(script, `Object.defineProperty(window,"Notification"`) {
		t.Error("interceptor should redefine window.Notification")
	}

	// The shim must forward to the parent via postMessage using the bridge
	// protocol (type: muximux:notify).
	if !strings.Contains(script, `"type":"muximux:notify"`) && !strings.Contains(script, `type:"muximux:notify"`) {
		t.Error("interceptor Notification shim should postMessage with type muximux:notify")
	}

	// Permission state comes from the top-level Muximux window via a
	// postMessage handshake, not a hardcoded "granted". The shim starts
	// at "default" and updates when the parent replies with
	// muximux:notify-permission.
	if !strings.Contains(script, `_fakePerm="default"`) {
		t.Error("interceptor Notification shim should default permission to \"default\"")
	}
	if strings.Contains(script, `_fakeN.permission="granted"`) {
		t.Error("interceptor Notification shim should not hardcode permission=granted anymore")
	}
	if !strings.Contains(script, `"muximux:notify-query-permission"`) {
		t.Error("interceptor should query top-level permission on load")
	}
	if !strings.Contains(script, `"muximux:notify-request-permission"`) {
		t.Error("interceptor requestPermission should forward to the top-level window")
	}
	if !strings.Contains(script, `"muximux:notify-permission"`) {
		t.Error("interceptor should consume muximux:notify-permission replies from the parent")
	}
	if !strings.Contains(script, `requestPermission=function`) {
		t.Error("interceptor Notification shim should stub requestPermission")
	}
}

func TestInterceptorScriptNavigationAPISkipFlag(t *testing.T) {
	rewriter := newContentRewriter("/proxy/mealie", "", "")
	script := string(rewriter.interceptorScript())

	// The _skip flag must exist and be used in both _S() and the Navigation API handler
	// to prevent the handler from blocking internal replaceState calls that strip
	// the proxy prefix. Without this, Chrome's Navigation API fires synchronously
	// during replaceState, and the handler's e.preventDefault() blocks the strip.
	t.Run("_skip flag declared", func(t *testing.T) {
		if !strings.Contains(script, "_skip=false") {
			t.Error("interceptor must declare _skip flag")
		}
	})

	t.Run("_S sets _skip before stripping", func(t *testing.T) {
		if !strings.Contains(script, "_skip=true;_hrs.call(history,history.state") {
			t.Error("_S() must set _skip=true before calling _hrs to strip prefix")
		}
	})

	t.Run("Navigation API handler checks _skip", func(t *testing.T) {
		if !strings.Contains(script, "if(_skip||e.destination.sameDocument||!e.canIntercept") {
			t.Error("Navigation API handler must check _skip flag before intercepting")
		}
	})

	t.Run("popstate handler sets _skip", func(t *testing.T) {
		// The popstate handler also calls _hrs to strip prefix and must set _skip
		popstateIdx := strings.Index(script, `addEventListener("popstate"`)
		if popstateIdx == -1 {
			t.Fatal("popstate handler not found in interceptor")
		}
		popstateSection := script[popstateIdx:]
		// Find the closing of the popstate handler (next },true)
		endIdx := strings.Index(popstateSection, "},true)")
		if endIdx == -1 {
			t.Fatal("could not find end of popstate handler")
		}
		popstateBody := popstateSection[:endIdx]
		if !strings.Contains(popstateBody, "_skip=true") {
			t.Error("popstate handler must set _skip=true before calling _hrs")
		}
	})
}

// TestRewriteResponseBody_GzipOpenFailureErrors covers findings.md H15:
// a malformed gzip body must surface an error up to ReverseProxy's
// ErrorHandler instead of silently returning nil, which had the proxy
// forward partial bytes as a "success".
func TestRewriteResponseBody_GzipOpenFailureErrors(t *testing.T) {
	resp := &http.Response{
		Header: make(http.Header),
		Body:   io.NopCloser(strings.NewReader("not really gzipped")),
	}
	resp.Header.Set(headerContentType, "text/html")
	resp.Header.Set(headerContentEncoding, "gzip")

	rewriter := newContentRewriter("/proxy/app", "", "")
	err := rewriteResponseBody(resp, rewriter)
	if err == nil {
		t.Error("expected error from malformed gzip, got nil")
	}
	if err != nil && !strings.Contains(err.Error(), "gzip") {
		t.Errorf("expected gzip-related error, got %v", err)
	}
}

// TestRewriteResponseBody_GzipBombCapped covers findings.md H16: the
// body reader must be capped so a small gzip payload that decompresses
// to gigabytes cannot OOM the process.
func TestRewriteResponseBody_GzipBombCapped(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	// 80 MB of zeroes compresses down to ~80 KB, giving us a realistic
	// ratio without making the test slow.
	chunk := make([]byte, 64*1024)
	for i := 0; i < 80*16; i++ {
		if _, err := gz.Write(chunk); err != nil {
			t.Fatalf("gz write: %v", err)
		}
	}
	gz.Close()

	resp := &http.Response{
		Header: make(http.Header),
		Body:   io.NopCloser(bytes.NewReader(buf.Bytes())),
	}
	resp.Header.Set(headerContentType, "text/html")
	resp.Header.Set(headerContentEncoding, "gzip")

	rewriter := newContentRewriter("/proxy/app", "", "")
	if err := rewriteResponseBody(resp, rewriter); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Read back the (possibly truncated) body to make sure we didn't
	// fully allocate the decompressed output.
	body, _ := io.ReadAll(resp.Body)
	if int64(len(body)) > maxRewriteSize+10 {
		t.Errorf("body not capped: got %d bytes, want <= maxRewriteSize+10", len(body))
	}
}

// TestDialBackend_Timeout covers findings.md H17: a backend that never
// answers must not hang the WebSocket path indefinitely.
func TestDialBackend_Timeout(t *testing.T) {
	// A non-routable address (RFC 5737 TEST-NET-1). Dials will time out
	// after the configured timeout rather than ever connecting.
	targetURL, _ := url.Parse("http://192.0.2.1:65535")
	route := &proxyRoute{
		targetURL: targetURL,
		timeout:   150 * time.Millisecond,
	}

	start := time.Now()
	_, err := route.dialBackend()
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected dial error against unroutable address")
	}
	if elapsed > 2*time.Second {
		t.Errorf("dial should time out quickly, took %v", elapsed)
	}
}

// TestStripSessionCookie validates that Muximux's own session cookie is
// removed from outgoing Cookie headers. Backends must never see the session
// identifier; leaking it gives any backend operator (or anyone between
// Muximux and that backend) full Muximux access (findings.md C2).
func TestStripSessionCookie(t *testing.T) {
	tests := []struct {
		name     string
		cookie   string
		strip    string
		expected string
		deleted  bool
	}{
		{
			name:     "strips named cookie, keeps others",
			cookie:   "muximux_session=secret123; prefs=dark",
			strip:    "muximux_session",
			expected: "prefs=dark",
		},
		{
			name:    "empty after stripping removes header",
			cookie:  "muximux_session=secret123",
			strip:   "muximux_session",
			deleted: true,
		},
		{
			name:     "empty name is a no-op",
			cookie:   "muximux_session=secret123; prefs=dark",
			strip:    "",
			expected: "muximux_session=secret123; prefs=dark",
		},
		{
			name:     "non-matching name is a no-op",
			cookie:   "other=value",
			strip:    "muximux_session",
			expected: "other=value",
		},
		{
			name:     "handles multiple cookies with the target name",
			cookie:   "muximux_session=a; prefs=dark; muximux_session=b",
			strip:    "muximux_session",
			expected: "prefs=dark",
		},
		{
			name:     "case-sensitive match (cookie names are case-sensitive)",
			cookie:   "Muximux_Session=secret; muximux_session=real",
			strip:    "muximux_session",
			expected: "Muximux_Session=secret",
		},
		{
			name:     "always strips the OIDC binding cookie",
			cookie:   "muximux_oidc_binding=b; prefs=dark; muximux_session=s",
			strip:    "muximux_session",
			expected: "prefs=dark",
		},
		{
			name:     "strips the OIDC binding cookie even without a session name",
			cookie:   "muximux_oidc_binding=b; prefs=dark",
			strip:    "",
			expected: "prefs=dark",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.cookie != "" {
				req.Header.Set("Cookie", tt.cookie)
			}

			stripSessionCookie(req, tt.strip)

			got := req.Header.Get("Cookie")
			if tt.deleted {
				if got != "" {
					t.Errorf("expected Cookie header deleted, got %q", got)
				}
				return
			}
			if got != tt.expected {
				t.Errorf("Cookie = %q, want %q", got, tt.expected)
			}
		})
	}
}

// TestBuildDirector_StripsSessionCookie verifies the HTTP Director strips
// the configured session cookie before forwarding the request to the
// backend.
func TestBuildDirector_StripsSessionCookie(t *testing.T) {
	targetURL, _ := url.Parse("https://192.0.2.99:8080")
	director := buildDirector("/proxy/app", "", targetURL, nil, "muximux_session", true)

	req := httptest.NewRequest(http.MethodGet, "/proxy/app/status", nil)
	req.Header.Set("Cookie", "muximux_session=SECRET; backend_pref=light")

	director(req)

	got := req.Header.Get("Cookie")
	if strings.Contains(got, "muximux_session") {
		t.Errorf("session cookie leaked to backend: %q", got)
	}
	if !strings.Contains(got, "backend_pref=light") {
		t.Errorf("expected backend-owned cookie preserved, got %q", got)
	}
}

// TestBuildUpgradeRequest_DropsCRLFInjection covers findings.md H6.
// An attacker-supplied header name or value that contains CR/LF would
// otherwise smuggle an extra header (or a whole second request) into
// the raw upgrade bytes the proxy writes to the backend socket.
func TestBuildUpgradeRequest_DropsCRLFInjection(t *testing.T) {
	targetURL, _ := url.Parse("http://192.0.2.77:1234")
	route := &proxyRoute{
		name:        "TestApp",
		slug:        "testapp",
		proxyPrefix: "/proxy/testapp",
		targetURL:   targetURL,
		targetPath:  "/",
	}
	req := httptest.NewRequest(http.MethodGet, "/proxy/testapp/ws", nil)
	// Header value containing CRLF and a smuggled header.
	req.Header.Set("X-Benign", "value\r\nX-Admin: injected")
	// Header key containing CRLF.
	req.Header["X-Bad-Key\r\nSmuggled"] = []string{"whatever"}
	req.Header.Set("Upgrade", "websocket")

	out := string(route.buildUpgradeRequest(req, "/ws", "192.0.2.77:1234"))

	if strings.Contains(out, "X-Admin: injected") {
		t.Errorf("smuggled header slipped through:\n%s", out)
	}
	if strings.Contains(out, "X-Bad-Key") {
		t.Errorf("smuggled header name slipped through:\n%s", out)
	}
	// Sanity: the line separator count matches expected header count.
	if strings.Count(out, "\r\n") < 2 {
		t.Errorf("upgrade request missing expected CRLF line terminators:\n%s", out)
	}
}

// TestBuildUpgradeRequest_StripsCookieAndInjectsHeaders covers the WebSocket
// upgrade path. The raw upgrade request must not leak the Muximux session
// cookie (findings.md C2), and per-app ProxyHeaders must be injected so
// header-based auth still works on WS (findings.md H14).
func TestBuildUpgradeRequest_StripsCookieAndInjectsHeaders(t *testing.T) {
	targetURL, _ := url.Parse("http://192.0.2.77:1234")
	route := &proxyRoute{
		name:              "TestApp",
		slug:              "testapp",
		proxyPrefix:       "/proxy/testapp",
		targetURL:         targetURL,
		targetPath:        "/",
		sessionCookieName: "muximux_session",
		customHeaders: map[string]string{
			"Authorization": "Bearer secret-token",
			"X-Api-Key":     "abc123",
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/proxy/testapp/ws", nil)
	req.Header.Set("Cookie", "muximux_session=LEAK; app_pref=dark")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")

	out := string(route.buildUpgradeRequest(req, "/ws", "192.0.2.77:1234"))

	if strings.Contains(out, "muximux_session=LEAK") {
		t.Errorf("session cookie leaked to backend on WS upgrade:\n%s", out)
	}
	if !strings.Contains(out, "Cookie: app_pref=dark") {
		t.Errorf("expected app cookie preserved, got:\n%s", out)
	}
	if !strings.Contains(out, "Authorization: Bearer secret-token") {
		t.Errorf("expected Authorization header injected, got:\n%s", out)
	}
	if !strings.Contains(out, "X-Api-Key: abc123") {
		t.Errorf("expected X-Api-Key header injected, got:\n%s", out)
	}
	if !strings.HasPrefix(out, "GET /ws HTTP/1.1\r\nHost: 192.0.2.77:1234\r\n") {
		t.Errorf("expected request line + Host, got:\n%s", out)
	}
}

// TestRewriteResponseBody_OverLimitForwardsFullStream: a chunked response
// (unknown Content-Length) larger than the rewrite limit must be
// forwarded in full, not truncated to the first maxRewriteSize bytes.
func TestRewriteResponseBody_OverLimitForwardsFullStream(t *testing.T) {
	old := maxRewriteSize
	maxRewriteSize = 1024
	defer func() { maxRewriteSize = old }()

	rewriter := newContentRewriter("/proxy/app", "", "")
	body := "<html>" + strings.Repeat("x", 4096) + `<a href="/foo">` + strings.Repeat("y", 4096) + "</html>"
	if int64(len(body)) <= maxRewriteSize {
		t.Fatal("test body must exceed the lowered limit")
	}
	resp := &http.Response{
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: -1, // chunked / unknown length
	}
	resp.Header.Set("Content-Type", "text/html")

	if err := rewriteResponseBody(resp, rewriter); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != body {
		t.Errorf("over-limit body must be forwarded in full and unmodified: got %d bytes, want %d", len(got), len(body))
	}
}

// TestRewriteResponseBody_OverLimitGzipForwardsCompressed: a gzipped
// response whose DECOMPRESSED size exceeds the limit (but whose compressed
// size is under it, so it isn't fast-path skipped) must forward the
// original compressed stream verbatim, keeping Content-Encoding: gzip.
func TestRewriteResponseBody_OverLimitGzipForwardsCompressed(t *testing.T) {
	old := maxRewriteSize
	maxRewriteSize = 1024
	defer func() { maxRewriteSize = old }()

	rewriter := newContentRewriter("/proxy/app", "", "")
	plain := "<html>" + strings.Repeat("z", 8192) + "</html>" // decompresses > limit
	var gzbuf bytes.Buffer
	gw := gzip.NewWriter(&gzbuf)
	if _, err := gw.Write([]byte(plain)); err != nil {
		t.Fatal(err)
	}
	gw.Close()
	compressed := gzbuf.Bytes()
	if int64(len(compressed)) > maxRewriteSize {
		t.Fatal("compressed body must be under the limit so it is not fast-path skipped")
	}

	resp := &http.Response{
		Header:        make(http.Header),
		Body:          io.NopCloser(bytes.NewReader(compressed)),
		ContentLength: int64(len(compressed)),
	}
	resp.Header.Set("Content-Type", "text/html")
	resp.Header.Set("Content-Encoding", "gzip")

	if err := rewriteResponseBody(resp, rewriter); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(got, compressed) {
		t.Errorf("over-limit gzip must forward the original compressed stream: got %d bytes, want %d", len(got), len(compressed))
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("Content-Encoding must remain gzip, got %q", resp.Header.Get("Content-Encoding"))
	}
}

// TestExpandHeaderValue covers the #388 identity-forwarding templates.
func TestExpandHeaderValue(t *testing.T) {
	user := &auth.User{Username: "alice", Role: "admin", Email: "a@x.io", DisplayName: "Alice A", Groups: []string{"staff", "ops"}}
	cases := []struct {
		name, in string
		user     *auth.User
		want     string
	}{
		{"static value untouched", "Bearer secret-token", user, "Bearer secret-token"},
		{"dollar without brace untouched", "pa$$word", user, "pa$$word"},
		{"user", "${user}", user, "alice"},
		{"role", "${role}", user, "admin"},
		{"email", "${email}", user, "a@x.io"},
		{"display_name", "${display_name}", user, "Alice A"},
		{"groups joined", "${groups}", user, "staff,ops"},
		{"embedded + multiple", "u=${user};r=${role}", user, "u=alice;r=admin"},
		{"unknown var left literal", "${unknown}", user, "${unknown}"},
		{"unauthenticated -> empty", "${user}", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := expandHeaderValue(c.in, c.user); got != c.want {
				t.Errorf("expandHeaderValue(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// TestExpandHeaderValue_CoversEveryReservedPlaceholder guards the drift the
// #388 fix closed: config.IdentityPlaceholders reserves these names from
// env-var expansion at load time, so expandHeaderValue MUST actually
// substitute each one. A reserved placeholder the proxy never fills would be
// forwarded literally (e.g. "${tenant}") to the backend -- worse than the
// pre-fix behaviour. This ties the two halves together so adding a name to
// config.IdentityPlaceholders without wiring it here fails the build.
func TestExpandHeaderValue_CoversEveryReservedPlaceholder(t *testing.T) {
	user := &auth.User{
		Username: "u", Role: "r", Email: "e", DisplayName: "d",
		Groups: []string{"g1", "g2"},
	}
	for _, name := range config.IdentityPlaceholders {
		ph := "${" + name + "}"
		got := expandHeaderValue(ph, user)
		if got == ph || got == "" {
			t.Errorf("reserved placeholder %s not substituted by expandHeaderValue (got %q); "+
				"config reserves it from env expansion but the proxy would forward it literally", ph, got)
		}
	}
}

// TestExpandHeaderValue_SanitizesCRLF: a crafted username (e.g. from an
// IdP claim) must not inject a header via CR/LF/NUL.
func TestExpandHeaderValue_SanitizesCRLF(t *testing.T) {
	user := &auth.User{Username: "alice\r\nX-Injected: evil", Role: "user\x00"}
	if got := expandHeaderValue("${user}", user); strings.ContainsAny(got, "\r\n\x00") {
		t.Errorf("expanded value must not contain CR/LF/NUL: %q", got)
	}
	if got := expandHeaderValue("${user}", user); got != "aliceX-Injected: evil" {
		t.Errorf("unexpected sanitized value: %q", got)
	}
}

// TestBuildDirector_ExpandsIdentityHeaders: the Director resolves ${user}
// per request from the auth context and leaves static headers alone.
func TestBuildDirector_ExpandsIdentityHeaders(t *testing.T) {
	target, _ := url.Parse("http://backend:8080")
	dir := buildDirector("/proxy/app", "", target,
		map[string]string{"X-Forwarded-User": "${user}", "X-Static": "keep"}, "muximux_session", true)

	req := httptest.NewRequest(http.MethodGet, "/proxy/app/foo", nil)
	req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeyUser, &auth.User{Username: "bob"}))
	dir(req)

	if got := req.Header.Get("X-Forwarded-User"); got != "bob" {
		t.Errorf("templated header not expanded from context: %q", got)
	}
	if got := req.Header.Get("X-Static"); got != "keep" {
		t.Errorf("static header must be unchanged: %q", got)
	}
}

// TestRewriteResponseBody_NonGzipEncodingPassThrough: a response with a
// non-gzip Content-Encoding (e.g. br) must be forwarded untouched -- body
// AND the encoding header -- not have its header stripped off a still-
// compressed body.
func TestRewriteResponseBody_NonGzipEncodingPassThrough(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")
	body := "\x1b\x2f\x00brotli-compressed-bytes-here" // opaque compressed bytes
	resp := &http.Response{
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
	resp.Header.Set("Content-Type", "text/html")
	resp.Header.Set("Content-Encoding", "br")

	if err := rewriteResponseBody(resp, rewriter); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Header.Get("Content-Encoding") != "br" {
		t.Errorf("Content-Encoding must be preserved, got %q", resp.Header.Get("Content-Encoding"))
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != body {
		t.Errorf("body must be forwarded byte-for-byte")
	}
}

// TestRewriteRootPathAttrs_SkipsInlineScript (#29): the HTML-attribute
// path pattern must not rewrite ${...}-free root paths that appear inside
// an inline <script> (they're JS assignments, not HTML attributes), but
// must still rewrite real HTML attributes -- including a <script src>.
func TestRewriteRootPathAttrs_SkipsInlineScript(t *testing.T) {
	r := newContentRewriter("/proxy/app", "", "")
	in := `<div data-x="/a"></div>` +
		`<script src="/loader.js">var apiBase="/api/v1"; go("/dash");</script>` +
		`<a href="/c">x</a>`
	out := string(r.rewriteRootPathAttrs([]byte(in)))

	// Inline JS assignments must be untouched.
	if !strings.Contains(out, `var apiBase="/api/v1"`) {
		t.Errorf("inline script JS must not be rewritten:\n%s", out)
	}
	if !strings.Contains(out, `go("/dash")`) {
		t.Errorf("inline script call arg must not be rewritten:\n%s", out)
	}
	// Real HTML attributes (incl. the script's own src) must be rewritten.
	for _, want := range []string{`data-x="/proxy/app/a"`, `src="/proxy/app/loader.js"`, `href="/proxy/app/c"`} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in:\n%s", want, out)
		}
	}
}

// TestDeadlineResettingBody_Delegates (#9): the rolling-deadline body
// wrapper forwards reads to the underlying body (the SetReadDeadline call
// is best-effort and ignored when unsupported).
func TestDeadlineResettingBody_Delegates(t *testing.T) {
	rc := http.NewResponseController(httptest.NewRecorder()) // no deadline support
	b := &deadlineResettingBody{
		ReadCloser: io.NopCloser(strings.NewReader("upload-bytes")),
		rc:         rc,
		timeout:    time.Second,
	}
	got, err := io.ReadAll(b)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "upload-bytes" {
		t.Errorf("body must be delegated verbatim, got %q", got)
	}
}

// TestContentEncodingKind classifies encodings for the rewrite guard.
func TestContentEncodingKind(t *testing.T) {
	cases := map[string]encodingKind{
		"":           encodingIdentity,
		"identity":   encodingIdentity,
		"gzip":       encodingGzip,
		"GZIP":       encodingGzip,
		" gzip ":     encodingGzip,
		"x-gzip":     encodingGzip, // legacy alias, identical wire format
		"X-Gzip":     encodingGzip,
		"br":         encodingOther,
		"x-compress": encodingOther, // LZW, not gzip -- must NOT be decoded as gzip
		"gzip, br":   encodingOther, // layered -> not a single gzip layer
		"br, gzip":   encodingOther,
		"gzip, gzip": encodingOther,
		"deflate":    encodingOther,
	}
	for in, want := range cases {
		if got := contentEncodingKind(in); got != want {
			t.Errorf("contentEncodingKind(%q) = %d, want %d", in, got, want)
		}
	}
}

// TestRewriteResponseBody_LayeredEncodingPassThrough: a multi-value
// Content-Encoding (gzip, br) must be forwarded untouched, not fed to the
// gzip reader (which would 502 or, for br,gzip, corrupt the body).
func TestRewriteResponseBody_LayeredEncodingPassThrough(t *testing.T) {
	rewriter := newContentRewriter("/proxy/app", "", "")
	body := "opaque-doubly-compressed-bytes"
	resp := &http.Response{
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
	resp.Header.Set("Content-Type", "text/html")
	resp.Header.Set("Content-Encoding", "gzip, br")

	if err := rewriteResponseBody(resp, rewriter); err != nil {
		t.Fatalf("layered encoding must not error (502): %v", err)
	}
	if resp.Header.Get("Content-Encoding") != "gzip, br" {
		t.Errorf("Content-Encoding must be preserved, got %q", resp.Header.Get("Content-Encoding"))
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != body {
		t.Errorf("body must be forwarded byte-for-byte")
	}
}

// TestReverseProxy_ForwardedHeadersAtBackend checks the headers a backend
// actually receives, through the real ReverseProxy rather than the director
// alone. The director-level test above could not see what ReverseProxy added
// after the director returned, which is how the client IP came to be sent
// twice and how forwarded_headers: false failed to withhold X-Forwarded-For.
func TestReverseProxy_ForwardedHeadersAtBackend(t *testing.T) {
	var got http.Header
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer backend.Close()
	off := false
	for _, tc := range []struct {
		name       string
		forwarded  *bool
		inbound    map[string]string
		wantFor    string
		wantProto  string
		wantAbsent bool
	}{
		{"on: client ip exactly once", nil, nil, "192.168.1.100", "http", false},
		{"on: appended once to an inbound chain", nil, map[string]string{"X-Forwarded-For": "1.2.3.4"}, "1.2.3.4, 192.168.1.100", "http", false},
		{"on: upstream proto survives", nil, map[string]string{"X-Forwarded-Proto": "https"}, "192.168.1.100", "https", false},
		{"off: nothing forwarded, even with an inbound chain", &off, map[string]string{"X-Forwarded-For": "1.2.3.4", "X-Forwarded-Proto": "https"}, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewReverseProxyHandler([]config.AppConfig{{Name: "App", URL: backend.URL, Enabled: true, Proxy: true, ForwardedHeaders: tc.forwarded}}, "30s")
			req := httptest.NewRequest(http.MethodGet, "/proxy/app/", nil)
			req.RemoteAddr = "192.168.1.100:12345"
			for k, v := range tc.inbound {
				req.Header.Set(k, v)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			if tc.wantAbsent {
				for _, hn := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-IP"} {
					if v := got.Get(hn); v != "" {
						t.Errorf("%s = %q, want absent with forwarded_headers off", hn, v)
					}
				}
				return
			}
			if v := got.Get("X-Forwarded-For"); v != tc.wantFor {
				t.Errorf("X-Forwarded-For = %q, want %q", v, tc.wantFor)
			}
			if v := got.Get("X-Forwarded-Proto"); v != tc.wantProto {
				t.Errorf("X-Forwarded-Proto = %q, want %q", v, tc.wantProto)
			}
			if v := got.Get("X-Real-IP"); v != "192.168.1.100" {
				t.Errorf("X-Real-IP = %q, want client ip", v)
			}
			if v := got.Get("X-Forwarded-Host"); v == "" {
				t.Error("X-Forwarded-Host missing")
			}
		})
	}
}

// TestRewriteImportMap covers the Nuxt 4.5 boot path: the entry module is
// referenced only from an inline import map and loaded with import("#entry"),
// which the module loader resolves without touching fetch/XHR interception.
func TestRewriteImportMap(t *testing.T) {
	rw := newContentRewriter("/proxy/mealie", "", "")
	tests := []struct {
		name, input, want string
	}{
		{
			name:  "nuxt entry map is prefixed",
			input: `<script type="importmap">{"imports":{"#entry":"/_nuxt/Df1JahhX.js"}}</script>`,
			want:  `<script type="importmap">{"imports":{"#entry":"/proxy/mealie/_nuxt/Df1JahhX.js"}}</script>`,
		},
		{
			name:  "scopes are prefixed too",
			input: `<script type="importmap">{"imports":{"a":"/a.js"},"scopes":{"/admin/":{"b":"/b.js"}}}</script>`,
			want:  `<script type="importmap">{"imports":{"a":"/proxy/mealie/a.js"},"scopes":{"/admin/":{"b":"/proxy/mealie/b.js"}}}</script>`,
		},
		{
			name:  "relative, bare and protocol-relative specifiers are untouched",
			input: `<script type="importmap">{"imports":{"vue":"./vue.js","lodash":"https://cdn.example/lodash.js","x":"//cdn.example/x.js","bare":"react"}}</script>`,
			want:  `<script type="importmap">{"imports":{"vue":"./vue.js","lodash":"https://cdn.example/lodash.js","x":"//cdn.example/x.js","bare":"react"}}</script>`,
		},
		{
			name:  "already prefixed values are not doubled",
			input: `<script type="importmap">{"imports":{"#entry":"/proxy/mealie/_nuxt/e.js"}}</script>`,
			want:  `<script type="importmap">{"imports":{"#entry":"/proxy/mealie/_nuxt/e.js"}}</script>`,
		},
		{
			name:  "attributes in any order and single quotes",
			input: `<script nonce="abc" type='importmap'>{"imports":{"#entry":"/e.js"}}</script>`,
			want:  `<script nonce="abc" type='importmap'>{"imports":{"#entry":"/proxy/mealie/e.js"}}</script>`,
		},
		{
			name:  "malformed json is left alone",
			input: `<script type="importmap">{"imports":{"#entry":"/e.js"</script>`,
			want:  `<script type="importmap">{"imports":{"#entry":"/e.js"</script>`,
		},
		{
			name:  "ordinary inline json payloads are not rewritten",
			input: `<script>window.__NUXT__={"path":"/recipe/1"}</script>`,
			want:  `<script>window.__NUXT__={"path":"/recipe/1"}</script>`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(rw.rewrite([]byte(tt.input))); got != tt.want {
				t.Errorf("\n got: %s\nwant: %s", got, tt.want)
			}
		})
	}
}

// TestDirector_DropsEmbeddingHint: a proxied frame is first-party, so the
// backend must not be told it is embedded (Mealie 3.25 answers 500 to that
// over HTTPS on its Python 3.12 image, and would otherwise issue a
// SameSite=None cookie that is pointless for a same-origin frame).
func TestDirector_DropsEmbeddingHint(t *testing.T) {
	target, _ := url.Parse("http://mealie.local:9000")
	director := buildDirector("/proxy/mealie", "", target, nil, "muximux_session", true)
	req := httptest.NewRequest(http.MethodPost, "/proxy/mealie/api/auth/token", nil)
	req.Header.Set("X-Mealie-Embedded", "true")
	req.Header.Set("X-Custom-Kept", "yes")
	director(req)
	if v := req.Header.Get("X-Mealie-Embedded"); v != "" {
		t.Errorf("X-Mealie-Embedded forwarded as %q, want dropped", v)
	}
	if v := req.Header.Get("X-Custom-Kept"); v != "yes" {
		t.Errorf("unrelated header lost: %q", v)
	}
}

// TestInterceptorScriptAppearanceExempt runs the interceptor's real R()
// URL rewriter in node: Muximux's own /api/appearance must stay on
// Muximux, while every other root path still goes to the app's backend.
func TestInterceptorScriptAppearanceExempt(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available")
	}
	script := string(newContentRewriter("/proxy/app", "", "").interceptorScript())
	start := strings.Index(script, "function R(u){")
	if start < 0 {
		t.Fatal("R() not found in the interceptor script")
	}
	depth, end := 0, -1
	for i := start; i < len(script) && end < 0; i++ {
		switch script[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i + 1
			}
		}
	}
	if end < 0 {
		t.Fatal("R() has no closing brace")
	}
	m := script[start:end]
	js := `var P="/proxy/app";var location={host:"mx.example.com"};` + m + `
var cases=[["/api/appearance","/api/appearance"],["/api/appearance?x=1","/api/appearance?x=1"],
["https://mx.example.com/api/appearance","https://mx.example.com/api/appearance"],
["/api/appearances","/proxy/app/api/appearances"],["/api/other","/proxy/app/api/other"],
["/themes/a.css","/proxy/app/themes/a.css"]];
var bad=cases.filter(function(c){return R(c[0])!==c[1]}).map(function(c){return c[0]+" -> "+R(c[0])});
if(bad.length){console.log(bad.join("; "));process.exit(1)}`
	f := filepath.Join(t.TempDir(), "r.cjs")
	if err := os.WriteFile(f, []byte(js), 0o600); err != nil { //nolint:gosec // f is in t.TempDir()
		t.Fatal(err)
	}
	out, err := exec.Command("node", f).CombinedOutput() //nolint:gosec // fixed args; f is a controlled temp path
	if err != nil {
		t.Errorf("R() rewrote the wrong URLs: %s", out)
	}
}

// TestUpgradeRequestTarget pins the request-target escaping for the
// hand-written WebSocket upgrade request (GHSA-v2x3-5q4j-25fj): decoded
// space, CR and LF in the path must leave escaped, never as raw bytes.
func TestUpgradeRequestTarget(t *testing.T) {
	tests := []struct {
		name, path, query, want string
		ok                      bool
	}{
		{"plain", "/ws", "", "/ws", true},
		{"query kept raw", "/socket.io/", "EIO=4&transport=websocket", "/socket.io/?EIO=4&transport=websocket", true},
		{"encoded query kept", "/ws", "a=%20b", "/ws?a=%20b", true},
		{"space escaped", "/public/a b", "", "/public/a%20b", true},
		{
			"request line injection escaped",
			"/public/a HTTP/1.1\r\nHost: stub\r\n\r\nPOST /private/admin-action HTTP/1.1\r\nX-Pad: b",
			"",
			"/public/a%20HTTP/1.1%0D%0AHost:%20stub%0D%0A%0D%0APOST%20/private/admin-action%20HTTP/1.1%0D%0AX-Pad:%20b",
			true,
		},
		{"NUL escaped", "/a\x00b", "", "/a%00b", true},
		{"query with raw space rejected", "/ws", "a b", "", false},
		{"query with raw CRLF rejected", "/ws", "a\r\nX: y", "", false},
		{"relative path rejected", "ws", "", "", false},
		{"empty path rejected", "", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := upgradeRequestTarget(tt.path, tt.query)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("upgradeRequestTarget(%q, %q) = %q, %v; want %q, %v", tt.path, tt.query, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestWebSocketProxy_PathCannotInjectRequest sends the advisory's
// payload through the real proxy and checks the bytes the backend
// receives: one request line, the payload still percent-encoded, no
// injected header and no second request (GHSA-v2x3-5q4j-25fj).
func TestWebSocketProxy_PathCannotInjectRequest(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	received := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			received <- ""
			return
		}
		defer c.Close()
		var buf bytes.Buffer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		tmp := make([]byte, 4096)
		for !strings.Contains(buf.String(), "\r\n\r\n") {
			n, err := c.Read(tmp)
			buf.Write(tmp[:n])
			if err != nil {
				break
			}
		}
		// Anything injected arrives in the same write; give it a moment.
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		for {
			n, err := c.Read(tmp)
			buf.Write(tmp[:n])
			if err != nil {
				break
			}
		}
		_, _ = c.Write([]byte("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
		received <- buf.String()
	}()

	apps := []config.AppConfig{{Name: "Echo", URL: "http://" + ln.Addr().String(), Enabled: true, Proxy: true}}
	proxyServer := httptest.NewServer(NewReverseProxyHandler(apps, "30s"))
	defer proxyServer.Close()
	proxyURL, _ := url.Parse(proxyServer.URL)

	conn, err := net.Dial("tcp", proxyURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	payload := "/proxy/echo/public/a%20HTTP/1.1%0d%0aX-Canary:%20injected%0d%0a%0d%0aPOST%20/private/admin-action%20HTTP/1.1%0d%0aX-Pad:%20b"
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", payload, proxyURL.Host)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	resp.Body.Close()

	var got string
	select {
	case got = <-received:
	case <-time.After(5 * time.Second):
		t.Fatalf("backend never received the upgrade request (proxy answered %d)", resp.StatusCode)
	}
	firstLine, _, _ := strings.Cut(got, "\r\n")
	wantLine := "GET /public/a%20HTTP/1.1%0D%0AX-Canary:%20injected%0D%0A%0D%0APOST%20/private/admin-action%20HTTP/1.1%0D%0AX-Pad:%20b HTTP/1.1"
	if firstLine != wantLine {
		t.Errorf("backend request line = %q, want %q", firstLine, wantLine)
	}
	if strings.Contains(got, "\r\nX-Canary:") || strings.Contains(got, "\r\nPOST ") || strings.Count(got, " HTTP/1.1\r\n") != 1 {
		t.Errorf("backend received injected content:\n%s", got)
	}
}

// TestStripProxyPrefix pins segment-boundary prefix stripping: a bare
// string strip turned "/proxy/app/proxy/app../x" into "../x", a dot
// segment the router guard never saw.
func TestStripProxyPrefix(t *testing.T) {
	const prefix = "/proxy/app"
	tests := map[string]string{
		"/proxy/app":                 "/",
		"/proxy/app/":                "/",
		"/proxy/app/ws":              "/ws",
		"/proxy/app/proxy/app":       "/",
		"/proxy/app/proxy/app/api/x": "/api/x",
		"/proxy/app/proxy/app../x":   "/proxy/app../x",
		"/proxy/app/proxy/apple/x":   "/proxy/apple/x",
		"/proxy/app/api/proxy/app/x": "/api/proxy/app/x",
	}
	for in, want := range tests {
		if got := stripProxyPrefix(in, prefix); got != want {
			t.Errorf("stripProxyPrefix(%q) = %q, want %q", in, got, want)
		}
	}
	route := &proxyRoute{proxyPrefix: prefix, targetPath: "/base"}
	if got := route.resolveBackendPath("/proxy/app/proxy/app../x"); got != "/base/proxy/app../x" {
		t.Errorf("resolveBackendPath double-prefix dot case = %q, want /base/proxy/app../x", got)
	}
}
