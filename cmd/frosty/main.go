package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

var version = "dev"

var commands = map[string]func(ctx context.Context, args []string, stdout, stderr io.Writer) error{
	"serve":       serve,
	"webhook":     runWebhook,
	"caddy-ips":   newCaddyIPsCommand(nil, reloadCaddy),
	"app-setup":   runAppSetup,
	"backup":      runBackup,
	"delegate":    runDelegate,
	"stagehelper": stagehelper,
	"version": func(_ context.Context, args []string, stdout, _ io.Writer) error {
		if len(args) != 0 {
			return fmt.Errorf("unexpected arguments")
		}
		_, err := fmt.Fprintln(stdout, "frosty", version)
		return err
	},
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: frosty <command> [options]\ncommands: serve, webhook, caddy-ips, app-setup, backup, delegate, stagehelper, version")
		return 2
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		return 2
	}
	if err := cmd(ctx, args[1:], stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "frosty %s: %v\n", args[0], err)
		return 1
	}
	return 0
}
