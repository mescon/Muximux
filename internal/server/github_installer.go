package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"
)

// githubInstallerProxy keeps Docker access in an optional host helper. The
// route is registered behind requireAdmin and the existing CSRF middleware.
func githubInstallerProxy(socket string) http.HandlerFunc {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		ResponseHeaderTimeout: 120 * time.Second,
	}
	target := &url.URL{Scheme: "http", Host: "github-installer.internal"}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	direct := proxy.Director
	proxy.Director = func(r *http.Request) {
		direct(r)
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/github-install")
		r.Header.Del("Cookie")
		r.Header.Del("Authorization")
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		http.Error(w, "GitHub installer unavailable", http.StatusBadGateway)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		proxy.ServeHTTP(w, r)
	}
}

func githubInstallerSocket() string { return os.Getenv("MUXIMUX_INSTALL_SOCKET") }
