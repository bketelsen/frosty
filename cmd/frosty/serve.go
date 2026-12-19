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
	"time"

	"tailscale.com/tsnet"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/mcpserver"
	"github.com/bketelsen/frosty/internal/memory"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
	"github.com/bketelsen/frosty/internal/web"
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
	if err := checkDataDir(cfg.DataDir); err != nil {
		return fmt.Errorf("data_dir: %w", err)
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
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
	ln, who, err := dev.listen(cfg, log)
	if err != nil {
		return err
	}
	if ln == nil {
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
	}
	reader := ghread.Anonymous{UserAgent: "frosty"}
	collector := &memory.Collector{Store: st, Reader: reader, Log: log}
	api := agentapi.New(st, reader, collector, version, log)
	mcp := mcpserver.Handler(mcpserver.New(api, version, log), log)
	workerCtx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		collector.Loop(workerCtx, time.Minute)
	}()
	defer func() { stop(); <-stopped }()
	return serveHTTP(ctx, ln, newRootHandler(dashboard.Handler(), mcp, who, cfg, log))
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
	if _, err := node.Up(ctx); err != nil {
		node.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("tsnet startup failed (check state_dir and authentication): %w", err)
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
