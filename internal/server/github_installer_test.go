package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestGitHubInstallerProxy(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "installer.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inspect" || r.Method != http.MethodPost {
			t.Errorf("unexpected proxied request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("credentials were forwarded to the helper")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })

	req := httptest.NewRequest(http.MethodPost, "/api/github-install/inspect", nil)
	req.Header.Set("Cookie", "session=private")
	req.Header.Set("Authorization", "Bearer private")
	recorder := httptest.NewRecorder()
	githubInstallerProxy(socket)(recorder, req)
	if recorder.Code != http.StatusOK || recorder.Body.String() != `{"ok":true}` {
		t.Fatalf("unexpected response: %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "no-store" {
		t.Error("installer response should not be cached")
	}
}

func TestGitHubInstallerProxyUnavailable(t *testing.T) {
	recorder := httptest.NewRecorder()
	githubInstallerProxy(filepath.Join(t.TempDir(), "missing.sock"))(
		recorder, httptest.NewRequest(http.MethodGet, "/api/github-install/health", nil))
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("got %d, want 502", recorder.Code)
	}
}
