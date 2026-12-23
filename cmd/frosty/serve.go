package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tailscale.com/tsnet"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/ci"
	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/extprs"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/mcpserver"
	"github.com/bketelsen/frosty/internal/memory"
	"github.com/bketelsen/frosty/internal/passkey"
	"github.com/bketelsen/frosty/internal/publish"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
	"github.com/bketelsen/frosty/internal/web"
	"github.com/bketelsen/frosty/internal/webhook"
)

func newRootHandler(web, mcp http.Handler, who tsauth.WhoIser, cfg *config.Config, log *slog.Logger) http.Handler {
	dashboard := tsauth.Middleware(who, tsauth.OwnerRule(cfg.OwnerLogin), log)(web)
	agent := tsauth.Middleware(who, tsauth.MCPRule(cfg.OwnerLogin, cfg.MCP.AllowedNodes), log)(mcp)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			agent.ServeHTTP(w, r)
			return
		}
		dashboard.ServeHTTP(w, r)
	})
}

func serve(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "/etc/frosty/frosty.toml", "path to TOML configuration")
	var dev devOptions
	dev.addFlags(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fs.Usage()
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	if err := cfg.ValidateServe(); err != nil {
		return err
	}
	if len(cfg.Apps) != 0 {
		if strings.TrimSpace(cfg.GitHub.UserLogin) == "" {
			return errors.New("github.user_login is required when GitHub Apps are configured")
		}
		if !github.ValidEndpointBase(cfg.GitHub.APIURL) {
			return errors.New("github.api_url must be an HTTP(S) base URL without credentials, query or fragment")
		}
		if !github.ValidEndpointBase(cfg.GitHub.WebURL) {
			return errors.New("github.web_url must be an HTTP(S) base URL without credentials, query or fragment")
		}
		if !filepath.IsAbs(cfg.Webhook.Socket) {
			return errors.New("webhook.socket must be an absolute path")
		}
		for _, app := range cfg.Apps {
			if app.AppID <= 0 || strings.TrimSpace(app.Account) == "" || strings.TrimSpace(app.ClientID) == "" {
				return fmt.Errorf("github: app %q must provide a positive app_id, account and client_id", app.Name)
			}
		}
	}
	apps, err := github.LoadApps(cfg.Apps)
	if err != nil {
		return err
	}
	if err := checkDataDir(cfg.DataDir); err != nil {
		return fmt.Errorf("data_dir: %w", err)
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	if err = st.RecoverReruns(ctx); err != nil {
		return fmt.Errorf("recover pending rerun requests: %w", err)
	}
	if _, err := st.AppendEvent(ctx, store.Event{
		Kind: "service.started", Summary: fmt.Sprintf("Frosty started (version %s)", version),
	}); err != nil {
		return fmt.Errorf("record startup: %w", err)
	}

	log := slog.New(slog.NewTextHandler(stderr, nil))
	dashboard, err := web.New(st, log)
	if err != nil {
		return err
	}
	dashboard.WithVersion(version)
	var client *github.Client
	if len(apps) > 0 {
		client = github.NewClient(apps, github.Options{
			APIURL: cfg.GitHub.APIURL, WebURL: cfg.GitHub.WebURL, UserAgent: "frosty/" + version,
		})
	}
	scheduler, err := newScheduler(cfg, st, client, log)
	if err != nil {
		return err
	}
	if scheduler != nil {
		defer scheduler.Runner.SF.Close()
		dashboard.WithStageflow()
	}
	ln, who, err := dev.listen(cfg, log)
	if err != nil {
		return err
	}
	var baseURL, rpID string
	if ln != nil {
		_, port, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			ln.Close()
			return err
		}
		rpID = "localhost"
		baseURL = "http://localhost:" + port
	} else {
		node, err := startNode(ctx, cfg.Tailnet, log)
		if err != nil {
			return err
		}
		defer node.Close()
		ln, err = node.ListenTLS("tcp", ":443")
		if err != nil {
			return fmt.Errorf("tsnet HTTPS listener failed (check MagicDNS and HTTPS settings): %w", err)
		}
		client, err := node.LocalClient()
		if err != nil {
			return fmt.Errorf("tsnet local client unavailable: %w", err)
		}
		who = tsauth.LocalClient{C: client}
		domains := node.CertDomains()
		if len(domains) == 0 || domains[0] == "" {
			return errors.New("tsnet certificate domain is unavailable")
		}
		rpID = domains[0]
		baseURL = "https://" + rpID
	}
	defer ln.Close()

	keys, err := servePasskeys(ctx, st, rpID, baseURL, cfg.OwnerLogin, stderr)
	if err != nil {
		return err
	}
	human := humanapi.New(st, scheduler)
	human.WithLimits(cfg.Limits)
	var users *github.UserTokens
	if client != nil {
		users = github.NewUserTokens(client, st, cfg.GitHub.UserLogin)
		human.WithGitHub(client, users, cfg.GitHub.UserLogin)
	}
	dashboard.WithHuman(human, keys, cfg.GitHub.UserLogin)
	collector, api := newMemoryAPI(st, client, cfg.GitHub.APIURL, log)
	dashboard.WithReader(collector.Reader)
	dashboard.WithRefresh(collector.Refresh)
	api.WithLimits(cfg.Limits)
	if scheduler != nil {
		api.WithCapacity(scheduler.ObserveCapacity)
	}
	api.WithGitHubLogin(cfg.GitHub.UserLogin)
	mcp := mcpserver.Handler(mcpserver.New(api, version, log), log)
	workerCtx, stopWorker := context.WithCancel(ctx)
	var workers sync.WaitGroup
	var watcher *ci.Watcher
	if client != nil {
		watcher = newWatcher(cfg, st, client, users, log)
	}
	if scheduler != nil {
		if client != nil {
			r := scheduler.Runner
			publisher := &publish.Publisher{UserLogin: cfg.GitHub.UserLogin, Store: st, GitHub: client, Mirrors: r.Mirrors, Helper: r.Helper, SF: r.SF, DashboardURL: baseURL, Log: log}
			scheduler.Publisher = publisher
			scheduler.Updater = &delivery.Updater{Runner: r, Publisher: publisher, Mirrors: r.Mirrors, Store: st, Log: log}
			scheduler.CI = watcher
		}
		workers.Go(func() { scheduler.Loop(workerCtx) })
		workers.Go(func() { scheduler.Runner.CleanupLoop(workerCtx, time.Hour) })
	} else if watcher != nil {
		// A prior deployment can have authorized merge waits even when this
		// start has no Stageflow connection.
		monitor := &delivery.Scheduler{Store: st, CI: watcher, Log: log}
		workers.Go(func() { monitor.WatchCI(workerCtx) })
	}
	if client != nil {
		labeler := &ci.Labeler{Store: st, GitHub: client, Log: log}
		workers.Go(func() { labeler.Loop(workerCtx, time.Minute) })
		reconciler := &ci.Reconciler{Store: st, GitHub: client, Log: log}
		workers.Go(func() { reconciler.Loop(workerCtx, ci.ReconcileInterval) })
	}
	workers.Go(func() { collector.Loop(workerCtx, time.Minute) })
	workers.Go(func() { pruneDeliveries(workerCtx, st, log) })
	defer func() { stopWorker(); workers.Wait() }()

	if len(apps) == 0 {
		return serveHTTP(ctx, ln, newRootHandler(dashboard.Handler(), mcp, who, cfg, log))
	}

	dashboard.WithGitHub(web.GitHubDeps{
		Client: client, Users: users, Store: st, BaseURL: baseURL,
	})
	handler := newRootHandler(dashboard.Handler(), mcp, who, cfg, log)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	syncRequests := make(installationSync, 1)
	notices := &noticeHandler{syncRequests: syncRequests, st: st, refresh: collector.Refresh, log: log}
	notices.ci = watcher
	notices.scheduler = scheduler
	noticeListener := webhook.Listener{Path: cfg.Webhook.Socket, Store: st, Handler: notices, Revoke: users.Revoke, Log: log}
	listenerDone := make(chan error, 1)
	go func() {
		listenerDone <- noticeListener.Serve(ctx)
		cancel()
	}()
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		syncRequests.run(ctx, client, st, log)
	}()
	httpErr := serveHTTP(ctx, ln, handler)
	cancel()
	<-syncDone
	listenerErr := <-listenerDone
	notices.wg.Wait()
	return errors.Join(httpErr, listenerErr)
}

func servePasskeys(ctx context.Context, st *store.Store, rpID, origin, owner string, stderr io.Writer) (*passkey.Service, error) {
	keys, err := passkey.New(st, rpID, origin, owner)
	if err != nil {
		return nil, err
	}
	if err = keys.SetupCode(ctx, stderr); err != nil {
		return nil, err
	}
	return keys, nil
}

func newWatcher(cfg *config.Config, st *store.Store, client *github.Client, users *github.UserTokens, log *slog.Logger) *ci.Watcher {
	drafts := make(map[string]time.Duration, len(cfg.DraftCITimeouts))
	for repo, timeout := range cfg.DraftCITimeouts {
		drafts[repo] = timeout.Duration
	}
	return &ci.Watcher{Store: st, GitHub: client, Users: users, Timeout: cfg.Limits.CITimeout.Duration, DraftTimeouts: drafts, Log: log}
}

func newScheduler(cfg *config.Config, st *store.Store, client *github.Client, log *slog.Logger) (*delivery.Scheduler, error) {
	sf := cfg.Stageflow
	if sf.MCPURL == "" {
		return nil, nil
	}
	host, err := stageflow.NewFromConfig(sf, nil, log)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sf.StageAccount) == "" {
		return nil, errors.New("stageflow.stage_account is required for the sudo helper")
	}
	binary, err := os.Executable()
	if err != nil {
		return nil, err
	}
	mirrors := &gitops.Mirrors{Dir: filepath.Join(cfg.DataDir, "mirrors"), WebURL: cfg.GitHub.WebURL}
	minFree := sf.MinFreeGB
	if minFree == 0 {
		minFree = 5
	}
	runner := &delivery.Runner{Store: st, SF: host, Mirrors: mirrors, Helper: gitops.NewSudoHelper(binary, sf.StageAccount, sf.ProjectRoot), ProjectRoot: sf.ProjectRoot, Log: log,
		MinFreeBytes: uint64(minFree) << 30}
	if client != nil {
		runner.BotIdentity = client.BotIdentity
		mirrors.Tokens = func(ctx context.Context, repo string) (string, error) {
			token, err := client.RepoToken(ctx, repo, github.ReadPermissions)
			if errors.Is(err, github.ErrNotInstalled) {
				return "", nil
			}
			if err != nil {
				return "", errors.New("could not obtain GitHub read credential")
			}
			return token.Value, nil
		}
	}
	return &delivery.Scheduler{Store: st, Runner: runner, Defaults: cfg.Limits, Log: log}, nil
}

func pruneDeliveries(ctx context.Context, st *store.Store, log *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := st.PruneDeliveries(ctx, now.Add(-14*24*time.Hour)); err != nil && ctx.Err() == nil {
				log.Warn("webhook delivery pruning failed", "error", err)
			}
		}
	}
}

func newMemoryAPI(st *store.Store, client *github.Client, apiURL string, log *slog.Logger) (*memory.Collector, *agentapi.API) {
	anonymous := ghread.Anonymous{APIURL: apiURL, UserAgent: "frosty/" + version}
	var reader ghread.Reader = anonymous
	if client != nil {
		reader = ghread.App{Anonymous: anonymous, Client: client}
	}
	collector := &memory.Collector{Store: st, Reader: reader, Log: log, External: &extprs.Scanner{Store: st, Reader: reader, Log: log}}
	return collector, agentapi.New(st, reader, collector, version, log)
}

type installationSync chan struct{}

type noticeHandler struct {
	scheduler    *delivery.Scheduler
	ci           *ci.Watcher
	syncRequests installationSync
	st           *store.Store
	refresh      func(context.Context, string) (store.Snapshot, error)
	log          *slog.Logger

	wg    sync.WaitGroup
	mu    sync.Mutex
	repos map[string]*refreshState
}

// refreshState debounces webhook refreshes for one repository: the first
// notice refreshes at once, and notices within the following minute are
// covered by one more refresh when the minute is up.
type refreshState struct {
	busy    bool      // a goroutine owns this repository's refreshes
	pending bool      // a notice arrived while busy
	next    time.Time // earliest time of the next refresh
}

func (s installationSync) HandleNotice(_ context.Context, n webhook.Notice) {
	switch n.Event {
	case "installation", "installation_repositories":
		// One queued request covers all changes arriving during a sync.
		select {
		case s <- struct{}{}:
		default:
		}
	}
}

func (h *noticeHandler) HandleNotice(ctx context.Context, n webhook.Notice) {
	h.syncRequests.HandleNotice(ctx, n)
	if n.Event == "push" && h.scheduler != nil {
		if err := h.scheduler.BasePush(ctx, n.Repo, n.Ref); err != nil && h.log != nil {
			h.log.Warn("could not schedule base push refresh")
		}
	}
	if n.Event == "pull_request" && n.Number > 0 {
		if err := h.st.ApplyPRNotice(ctx, n.Repo, n.Number, n.Action, n.HeadSHA, n.Merged); err != nil && h.log != nil {
			h.log.Error("could not record PR state", "repo", n.Repo, "number", n.Number)
		}
	}
	if h.ci != nil {
		h.ci.Notice(n)
	}
	switch n.Event {
	case "push", "issues", "pull_request", "workflow_run", "check_suite":
		if n.Repo != "" {
			h.schedule(ctx, strings.ToLower(n.Repo))
		}
	}
}

func (h *noticeHandler) schedule(ctx context.Context, repo string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.repos == nil {
		h.repos = make(map[string]*refreshState)
	}
	state := h.repos[repo]
	if state == nil {
		state = &refreshState{}
		h.repos[repo] = state
	}
	if state.busy {
		state.pending = true
		return
	}
	state.busy = true
	h.wg.Go(func() { h.refreshLoop(ctx, repo, state) })
}

func (h *noticeHandler) refreshLoop(ctx context.Context, repo string, state *refreshState) {
	for {
		h.mu.Lock()
		wait := time.Until(state.next)
		h.mu.Unlock()
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				h.mu.Lock()
				state.busy = false
				h.mu.Unlock()
				return
			case <-timer.C:
			}
		}
		// This refresh covers every notice received so far.
		h.mu.Lock()
		state.pending = false
		h.mu.Unlock()
		var next time.Time
		item, err := h.st.GetMemory(ctx, "watch:"+repo)
		if watch, ok := item.(store.Watch); err == nil && ok && watch.Enabled {
			next = time.Now().Add(time.Minute)
			_, err = h.refresh(ctx, repo)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
			h.log.Warn("webhook watch refresh failed", "repo", repo)
		}
		h.mu.Lock()
		state.next = next
		if !state.pending || ctx.Err() != nil {
			state.busy = false
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
	}
}

func (s installationSync) run(ctx context.Context, client *github.Client, st *store.Store, log *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := client.SyncInstallations(ctx, st); err != nil && ctx.Err() == nil {
			log.Error("GitHub installation sync failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s:
		}
	}
}

func checkDataDir(dir string) error {
	// Test effective permissions, including ACLs, without creating the directory.
	f, err := os.CreateTemp(dir, ".frosty-write-*")
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), os.Remove(f.Name()))
}

func startNode(ctx context.Context, cfg config.Tailnet, log *slog.Logger) (*tsnet.Server, error) {
	debug := func(format string, args ...any) {
		if log.Enabled(ctx, slog.LevelDebug) {
			log.Debug(fmt.Sprintf(format, args...))
		}
	}
	node := &tsnet.Server{Hostname: cfg.Hostname, Dir: cfg.StateDir, Logf: debug, UserLogf: debug}
	if cfg.AuthKeyFile != "" {
		key, err := config.ReadSecret(cfg.AuthKeyFile)
		if err != nil {
			return nil, fmt.Errorf("tailnet.auth_key_file: %w", err)
		}
		node.AuthKey = key
	}
	// ListenTLS uses a background context, so wait for initial login with ours.
	st, err := node.Up(ctx)
	if err != nil {
		node.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("tsnet startup failed (check state_dir and authentication): %w", err)
	}
	if err := requireTagged(st); err != nil {
		node.Close()
		return nil, err
	}
	return node, nil
}

func serveHTTP(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// Shutdown alone waits for active SSE streams without cancelling them.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			srv.Close()
			return err
		}
		err := <-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
