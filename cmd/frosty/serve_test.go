package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/github"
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

func TestServeRejectsIncompleteGitHubConfiguration(t *testing.T) {
	for _, tc := range []struct{ name, github, app, want string }{
		{"login", "", "app_id = 7\naccount = \"example\"\nclient_id = \"client\"\n", "github.user_login"},
		{"app id", "[github]\nuser_login = \"example\"\n", "account = \"example\"\nclient_id = \"client\"\n", "app_id"},
		{"account", "[github]\nuser_login = \"example\"\n", "app_id = 7\nclient_id = \"client\"\n", "account"},
		{"client id", "[github]\nuser_login = \"example\"\n", "app_id = 7\naccount = \"example\"\n", "client_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, t.TempDir())
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, []byte(tc.github+"[[apps]]\nname = \"example\"\n"+tc.app)...)
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			checkServeError(t, tc.want, "-config", path)
		})
	}
}

func TestServeGitHubEndpoints(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	for _, field := range []string{"api_url", "web_url"} {
		for i, raw := range []string{
			"", "marker", "ftp://marker.example", "https://:443", "https://marker@github.example",
			"https://github.example?marker", "https://github.example#marker", "https://marker.example/%zz",
			"https://marker.example?", "https://marker.example#", "https://marker.example:99999", srv.URL + "/base",
		} {
			dir := t.TempDir()
			path := filepath.Join(t.TempDir(), "test.toml")
			data := fmt.Sprintf(`owner_login = 'example'
data_dir = %q
[github]
user_login = 'example'
%s = %q
[[apps]]
name = 'example'
account = 'example'
client_id = 'example'
app_id = 1
`, dir, field, raw)
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			want := "github." + field
			if raw == srv.URL+"/base" {
				want = "private_key_file" // A local base with a port passes endpoint validation.
			}
			err := serve(t.Context(), []string{"-config", path}, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "marker") {
				t.Errorf("%s case %d: expected sanitized %s error", field, i, want)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatal("startup changed data directory")
			}
		}
	}
}

type cancelLog struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (l *cancelLog) Write(p []byte) (int, error) {
	l.cancel()
	return l.Buffer.Write(p)
}

func TestInstallationSyncLogsAppAndStatus(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal("could not generate key")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"message":"external-marker"}`)
	}))
	defer srv.Close()
	app := github.NewApp("fixture-app", "example", "client", 1, key, "")
	client := github.NewClient([]*github.App{app}, github.Options{APIURL: srv.URL})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out := &cancelLog{cancel: cancel}
	installationSync(nil).run(ctx, client, nil, slog.New(slog.NewTextHandler(out, nil)))
	if !strings.Contains(out.String(), "fixture-app") || !strings.Contains(out.String(), "403") || strings.Contains(out.String(), "external-marker") {
		t.Fatal("expected only sanitized app and HTTP status context")
	}
}
