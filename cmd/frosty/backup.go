package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/store"
)

// runBackup writes a consistent snapshot of Frosty's database. It is safe to
// run while frosty serve is running.
func runBackup(ctx context.Context, args []string, stdout, _ io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "/etc/frosty/frosty.toml", "path to TOML configuration")
	out := fs.String("out", "", "path of the snapshot to write; must not exist (required)")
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
	if *out == "" {
		return errors.New("backup: -out is required")
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	st, err := store.OpenWithoutMigrating(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Backup(ctx, *out); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Wrote %s\n", *out)
	return nil
}
