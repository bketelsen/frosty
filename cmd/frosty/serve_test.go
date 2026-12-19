package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type peers map[string]tsauth.Identity

func (p peers) WhoIs(_ context.Context, remoteAddr string) (tsauth.Identity, error) {
	return p[remoteAddr], nil
}

func TestRootHandlerAdmitsOnlyOwner(t *testing.T) {
	cfg := &config.Config{OwnerLogin: "brian@example"}
	who := peers{
		"owner":  {Login: cfg.OwnerLogin, Node: "workstation"},
		"tagged": {Login: cfg.OwnerLogin, Tags: []string{"tag:server"}},
		"other":  {Login: "other@example"},
	}
	web := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := tsauth.FromContext(r.Context()); !ok || id.Node != "workstation" {
			t.Error("missing owner identity")
		}
		w.WriteHeader(http.StatusOK)
	})
	h := newRootHandler(web, http.NotFoundHandler(), who, cfg, slog.Default())
	for remote, want := range map[string]int{"owner": 200, "tagged": 403, "other": 403} {
		for _, path := range []string{"/", "/live/work", "/static/app.css"} {
			req := httptest.NewRequest("GET", path, nil)
			req.RemoteAddr = remote
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != want {
				t.Errorf("%s %s: got %d, want %d", remote, path, w.Code, want)
			}
		}
	}
}

func writeConfig(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.toml")
	data := fmt.Sprintf("owner_login = \"brian@example\"\ndata_dir = %q\n", dir)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func checkServeError(t *testing.T, want string, args ...string) {
	t.Helper()
	var stderr bytes.Buffer
	code := run(t.Context(), append([]string{"serve"}, args...), io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), want) {
		t.Fatalf("exit = %d, stderr = %q, want 1 and %q", code, stderr.String(), want)
	}
}

func TestServeFailsWithoutConfig(t *testing.T) {
	checkServeError(t, "/nonexistent.toml", "-config", "/nonexistent.toml")
}

func TestServeFailsOnMissingDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	checkServeError(t, "data_dir", "-config", writeConfig(t, dir))
	if _, err := os.Stat(filepath.Join(dir, "tsnet")); !os.IsNotExist(err) {
		t.Errorf("unexpected tsnet state: %v", err)
	}
}

func TestServeFailsOnUnwritableDataDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0600); err == nil {
		t.Skip("process can override directory permissions")
	}
	checkServeError(t, "data_dir", "-config", writeConfig(t, dir))
	if _, err := os.Stat(filepath.Join(dir, "tsnet")); !os.IsNotExist(err) {
		t.Errorf("unexpected tsnet state: %v", err)
	}
}

func TestRootHandlerMCPRule(t *testing.T) {
	cfg := &config.Config{OwnerLogin: "owner@example", MCP: config.MCP{AllowedNodes: []string{"desk"}}}
	who := peers{"desk": {Login: cfg.OwnerLogin, Node: "desk"}, "phone": {Login: cfg.OwnerLogin, Node: "phone"}}
	mcp := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	web := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	h := newRootHandler(web, mcp, who, cfg, slog.Default())
	for _, tc := range []struct {
		node, path string
		want       int
	}{{"desk", "/mcp", 204}, {"phone", "/mcp", 403}, {"phone", "/", 200}, {"desk", "/memory", 200}} {
		r := httptest.NewRequest("GET", tc.path, nil)
		r.RemoteAddr = tc.node
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s: %d", tc.node, tc.path, w.Code)
		}
	}
}
