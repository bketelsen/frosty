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
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/softauth"
	"github.com/bketelsen/frosty/internal/tsauth"
	"github.com/bketelsen/frosty/internal/webhook"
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

func TestServeMemoryReaders(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := github.NewApp("fixture", "a", "client", 1, key, "")
	for _, configured := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/a/b/installation":
				fmt.Fprint(w, `{"id":42}`)
			case "/app/installations/42/access_tokens":
				fmt.Fprint(w, `{"token":"fixture","expires_at":"2099-01-01T00:00:00Z"}`)
			default:
				want := ""
				if configured {
					want = "Bearer fixture"
				}
				if r.Header.Get("Authorization") != want {
					t.Error("incorrect reader authorization", configured)
				}
				fmt.Fprint(w, `{"n":1}`)
			}
		}))
		defer srv.Close()
		var client *github.Client
		if configured {
			client = github.NewClient([]*github.App{app}, github.Options{APIURL: srv.URL})
		}
		col, api := newMemoryAPI(nil, client, srv.URL, slog.Default())
		_, isApp := col.Reader.(ghread.App)
		if isApp != configured {
			t.Errorf("collector reader = %T, configured = %t", col.Reader, configured)
		}
		if _, _, err := api.Evidence(t.Context(), "a/b", "/issues", nil); err != nil {
			t.Error(err)
		}
	}
}

func TestNoticeRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		for _, repo := range []string{"a/one", "a/two", "a/paused"} {
			enabled := repo != "a/paused"
			if _, err := st.SaveWatch(ctx, store.WatchInput{Repo: repo, Enabled: &enabled}); err != nil {
				t.Fatal(err)
			}
		}
		calls := make(chan string, 20)
		block := make(chan struct{})
		h := &noticeHandler{st: st, syncRequests: make(installationSync, 1), log: slog.Default(),
			refresh: func(ctx context.Context, repo string) (store.Snapshot, error) {
				calls <- repo
				if repo == "a/two" {
					<-block
				}
				return store.Snapshot{}, nil
			}}
		send := func(event, repo, want string) {
			t.Helper()
			h.HandleNotice(ctx, webhook.Notice{Event: event, Repo: repo})
			synctest.Wait()
			got := ""
			select {
			case got = <-calls:
			default:
			}
			if got != want {
				t.Errorf("%s %s: refresh %q, want %q", event, repo, got, want)
			}
		}
		for _, event := range []string{"installation", "installation_repositories"} {
			send(event, "a/one", "")
			select {
			case <-h.syncRequests:
			default:
				t.Errorf("no sync for %s", event)
			}
		}
		send("check_run", "a/one", "")
		send("push", "a/paused", "")
		send("issues", "a/missing", "")
		send("push", "a/one", "a/one")
		send("issues", "A/One", "")
		send("pull_request", "a/two", "a/two")
		send("issues", "a/two", "") // a/two is still refreshing
		close(block)
		synctest.Wait()
		// Both repositories had notices within a minute of their first refresh,
		// so each gets exactly one more refresh when that minute is up.
		time.Sleep(time.Minute)
		synctest.Wait()
		var later []string
		for len(calls) > 0 {
			later = append(later, <-calls)
		}
		slices.Sort(later)
		if !slices.Equal(later, []string{"a/one", "a/two"}) {
			t.Errorf("refreshes after the minute = %v, want [a/one a/two]", later)
		}
		h.wg.Wait()
	})
}

// A notice that arrives within a minute of the last refresh must not be lost:
// one more refresh runs when the minute is up, covering every notice since.
func TestNoticeRefreshTrailingEdge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		enabled := true
		if _, err := st.SaveWatch(ctx, store.WatchInput{Repo: "a/one", Enabled: &enabled}); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		var mu sync.Mutex
		var calls []time.Duration
		got := func() []time.Duration {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(calls)
		}
		h := &noticeHandler{st: st, syncRequests: make(installationSync, 1), log: slog.Default(),
			refresh: func(context.Context, string) (store.Snapshot, error) {
				mu.Lock()
				calls = append(calls, time.Since(start))
				mu.Unlock()
				return store.Snapshot{}, nil
			}}
		h.HandleNotice(ctx, webhook.Notice{Event: "push", Repo: "a/one"})
		synctest.Wait()
		time.Sleep(30 * time.Second)
		h.HandleNotice(ctx, webhook.Notice{Event: "workflow_run", Repo: "a/one"})
		h.HandleNotice(ctx, webhook.Notice{Event: "check_suite", Repo: "a/one"})
		synctest.Wait()
		if c := got(); !slices.Equal(c, []time.Duration{0}) {
			t.Fatalf("refreshes before the minute = %v, want [0s]", c)
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if c := got(); !slices.Equal(c, []time.Duration{0, time.Minute}) {
			t.Fatalf("refreshes = %v, want [0s 1m0s]", c)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if c := got(); len(c) != 2 {
			t.Fatalf("refreshes without notices = %v, want two", c)
		}
		cancel()
		h.wg.Wait()
	})
}

func TestHourlyDeliveryPruning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		record := func(want bool) {
			t.Helper()
			fresh, err := st.RecordDelivery(ctx, "delivery", "push", "a/b")
			if err != nil || fresh != want {
				t.Fatalf("fresh=%v, want %v, err=%v", fresh, want, err)
			}
		}
		record(true)
		time.Sleep(14*24*time.Hour - time.Hour)
		go pruneDeliveries(ctx, st, slog.Default())
		time.Sleep(time.Hour)
		synctest.Wait()
		record(false)
		time.Sleep(time.Hour - time.Nanosecond)
		synctest.Wait()
		record(false)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		record(true)
		cancel()
		synctest.Wait()
	})
}

func TestDeliverySchedulerConfiguration(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{DataDir: dir, Limits: config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4}}
	if sched, err := newScheduler(cfg, nil, nil, nil); err != nil || sched != nil {
		t.Fatal("unexpected delivery worker")
	}
	cfg.Stageflow = config.Stageflow{MCPURL: "http://127.0.0.1/mcp", StageAccount: "stage", ProjectRoot: dir, TokenFile: filepath.Join(dir, "credential")}
	if _, err := newScheduler(cfg, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "stageflow.token_file") {
		t.Fatal("missing file not detected")
	}
	if err := os.WriteFile(cfg.Stageflow.TokenFile, []byte("test-only"), 0600); err != nil {
		t.Fatal(err)
	}
	sched, err := newScheduler(cfg, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sched.Runner.SF.Close()
	if sched.Runner.Mirrors.Dir != filepath.Join(dir, "mirrors") || sched.Runner.Mirrors.Tokens != nil || sched.Runner.ProjectRoot != dir || sched.Runner.Helper == nil || sched.Defaults != cfg.Limits {
		t.Fatal("wrong delivery dependencies")
	}
	sched, err = newScheduler(cfg, nil, github.NewClient(nil, github.Options{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sched.Runner.SF.Close()
	if sched.Runner.Mirrors.Tokens == nil {
		t.Fatal("missing callback")
	}
	if token, err := sched.Runner.Mirrors.Tokens(t.Context(), "a/b"); err != nil || token != "" {
		t.Fatal("expected anonymous fallback")
	}
}

func TestServePrintsSetupCodeOnce(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var stderr bytes.Buffer
	keys, err := servePasskeys(ctx, st, "localhost", "http://localhost:8080", "owner", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(stderr.String(), "Passkey setup code: ") != 1 {
		t.Fatal("expected one setup code")
	}
	code := strings.Fields(stderr.String())[3]
	options, id, err := keys.BeginRegistration(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	key := softauth.New(t)
	key.Origin = "http://localhost:8080"
	key.RP = "localhost"
	if err = keys.FinishRegistration(ctx, id, "phone", httptest.NewRequest("POST", "/", bytes.NewReader(key.Response(t, options, true)))); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if _, err = servePasskeys(ctx, st, "localhost", key.Origin, "owner", &stderr); err != nil || stderr.Len() != 0 {
		t.Fatal("unexpected setup on restart", err)
	}
}
