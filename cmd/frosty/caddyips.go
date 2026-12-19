package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"

	"github.com/bketelsen/frosty/internal/caddyips"
)

func newCaddyIPsCommand(hc *http.Client, reload func(context.Context, []string) error) func(context.Context, []string, io.Writer, io.Writer) error {
	return func(ctx context.Context, args []string, stdout, _ io.Writer) error {
		fs := flag.NewFlagSet("caddy-ips", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		out := fs.String("out", "", "path to the generated Caddy snippet (required)")
		matcher := fs.String("matcher", "remote_ip", "IP matcher (remote_ip or client_ip)")
		reloadCommand := fs.String("reload", "", "command to run after updating the snippet")
		apiURL := fs.String("api", "https://api.github.com", "GitHub API base URL")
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
		if strings.TrimSpace(*out) == "" {
			return errors.New("-out is required")
		}
		if *matcher != "remote_ip" && *matcher != "client_ip" {
			return errors.New("-matcher must be remote_ip or client_ip")
		}
		reloadArgs := strings.Fields(*reloadCommand)
		if *reloadCommand != "" && len(reloadArgs) == 0 {
			return errors.New("-reload must specify a command")
		}
		prefixes, err := caddyips.FetchWithUserAgent(ctx, *apiURL, hc, "frosty/"+version)
		if err != nil {
			return err
		}
		content, err := caddyips.Render(prefixes, *matcher)
		if err != nil {
			return err
		}
		restore, err := caddyips.ReplaceIfChanged(*out, content)
		if err != nil {
			return err
		}
		if restore != nil && len(reloadArgs) != 0 {
			if err := reload(ctx, reloadArgs); err != nil {
				if restoreErr := restore(); restoreErr != nil {
					return errors.Join(err, fmt.Errorf("restore Caddy snippet: %w", restoreErr))
				}
				return err
			}
		}
		return nil
	}
}

func reloadCaddy(ctx context.Context, args []string) error {
	return exec.CommandContext(ctx, args[0], args[1:]...).Run()
}
