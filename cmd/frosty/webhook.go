package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/tsauth"
	"github.com/bketelsen/frosty/internal/webhook"
)

func runWebhook(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("webhook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "/etc/frosty/frosty.toml", "path to TOML configuration")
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
	if err := cfg.ValidateWebhook(); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Webhook.Hostname) == "" || strings.TrimSpace(cfg.Webhook.StateDir) == "" {
		return errors.New("webhook.hostname and webhook.state_dir are required")
	}

	secrets := make(map[int64][]byte, len(cfg.Apps))
	for _, app := range cfg.Apps {
		if app.AppID <= 0 || strings.TrimSpace(app.WebhookSecretFile) == "" {
			return fmt.Errorf("webhook: app %q must provide app_id and webhook_secret_file", app.Name)
		}
		if _, exists := secrets[app.AppID]; exists {
			return errors.New("webhook: duplicate app_id")
		}
		secret, err := config.ReadSecret(app.WebhookSecretFile)
		if err != nil {
			return fmt.Errorf("webhook: app %q: could not read webhook_secret_file", app.Name)
		}
		secrets[app.AppID] = []byte(secret)
	}

	log := slog.New(slog.NewTextHandler(stderr, nil))
	node, err := startNode(ctx, config.Tailnet{
		Hostname: cfg.Webhook.Hostname, StateDir: cfg.Webhook.StateDir, AuthKeyFile: cfg.Webhook.AuthKeyFile,
	}, log)
	if err != nil {
		return err
	}
	defer node.Close()
	ln, err := node.ListenTLS("tcp", ":443")
	if err != nil {
		return fmt.Errorf("tsnet HTTPS listener failed (check MagicDNS and HTTPS settings): %w", err)
	}
	defer ln.Close()
	client, err := node.LocalClient()
	if err != nil {
		return fmt.Errorf("tsnet local client unavailable: %w", err)
	}
	receiver := webhook.Receiver{Secrets: secrets, Socket: cfg.Webhook.Socket, Log: log}
	return serveHTTP(ctx, ln, newWebhookHandler(receiver, tsauth.LocalClient{C: client}, cfg.Webhook, log))
}

func newWebhookHandler(receiver http.Handler, who tsauth.WhoIser, cfg config.Webhook, log *slog.Logger) http.Handler {
	authorized := tsauth.Middleware(who, tsauth.NodeRule(cfg.AllowedNodes, cfg.AllowedTags), log)(receiver)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/github/webhook" {
			http.NotFound(w, r)
			return
		}
		authorized.ServeHTTP(w, r)
	})
}
