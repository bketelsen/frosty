package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/store"
)

// runDelegate manages the one delegation that lets a designated MCP connection
// send a Frosty pull request back (ADR-0032, docs/delegation.md). It is the
// only way to create or revoke one: it runs on the Frosty host with the
// service's configuration, and no MCP tool or dashboard page can.
func runDelegate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: frosty delegate enable|disable|status [options]")
	}
	action, args := args[0], args[1:]
	fs := flag.NewFlagSet("delegate "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "/etc/frosty/frosty.toml", "path to TOML configuration")
	var node, file *string
	if action == "enable" {
		node = fs.String("node", "", "the allowed MCP node the delegate connects from (required)")
		file = fs.String("credential-file", "", "new file to write the credential to, mode 0600; must not exist (required)")
	}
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
	switch action {
	case "enable", "disable", "status":
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	switch action {
	case "enable":
		return enableDelegation(ctx, st, cfg, *node, *file, stdout)
	case "disable":
		was, err := st.RevokeDelegation(ctx)
		if err != nil {
			return err
		}
		if was {
			fmt.Fprintln(stdout, "Delegation revoked. The credential no longer works.")
		} else {
			fmt.Fprintln(stdout, "No delegation was active.")
		}
		return nil
	default:
		d, ok, err := st.ActiveDelegation(ctx)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(stdout, "Delegation is off.")
			return nil
		}
		fmt.Fprintf(stdout, "Delegation %d is active for node %s since %s.\n", d.ID, d.Node, d.CreatedAt.UTC().Format("2006-01-02 15:04:05Z"))
		return nil
	}
}

func enableDelegation(ctx context.Context, st *store.Store, cfg *config.Config, node, file string, stdout io.Writer) error {
	node = strings.TrimSpace(node)
	if node == "" || file == "" {
		return errors.New("-node and -credential-file are required")
	}
	if !slices.ContainsFunc(cfg.MCP.AllowedNodes, func(n string) bool { return n != "" && strings.EqualFold(n, node) }) {
		return errors.New("the node must be in mcp.allowed_nodes")
	}
	if _, active, err := st.ActiveDelegation(ctx); err != nil {
		return err
	} else if active {
		return store.ErrDelegationActive
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return errors.New("random source unavailable")
	}
	credential := "frd_" + base64.RawURLEncoding.EncodeToString(raw)
	// The credential goes to a new owner-only file, never to the terminal or a log.
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("credential file: %w", errors.Unwrap(err))
	}
	_, werr := f.WriteString(credential + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	sum := sha256.Sum256([]byte(credential))
	if werr == nil {
		_, werr = st.EnableDelegation(ctx, node, hex.EncodeToString(sum[:]))
	}
	if werr != nil {
		os.Remove(file)
		return werr
	}
	fmt.Fprintf(stdout, "Delegation enabled for node %s. The credential is in %s (mode 0600); give it to that connection and delete the file.\n", node, file)
	return nil
}
