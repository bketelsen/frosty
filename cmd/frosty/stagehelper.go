package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"github.com/bketelsen/frosty/internal/gitops"
)

func stagehelper(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	if len(args) == 0 {
		return errors.New("missing stagehelper operation")
	}
	defer func() {
		if err != nil {
			err = errors.New(strings.Join(strings.Fields(err.Error()), " "))
		}
	}()
	fs := flag.NewFlagSet("stagehelper", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", "", "absolute project root")
	dir := fs.String("dir", "", "relative checkout directory")
	var sha, from, base, head string
	switch args[0] {
	case "clone-local":
		fs.StringVar(&from, "from", "", "relative source directory")
		fallthrough
	case "create":
		fs.StringVar(&sha, "sha", "", "checkout commit")
	case "bundle":
		fs.StringVar(&base, "base", "", "base commit")
		fs.StringVar(&head, "head", "", "candidate commit")
	case "remove":
	default:
		return errors.New("unknown stagehelper operation")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	h := gitops.NewLocalHelper(*root)
	switch args[0] {
	case "create":
		return h.Create(ctx, *dir, sha, os.Stdin)
	case "clone-local":
		return h.CloneLocal(ctx, *dir, from, sha)
	case "bundle":
		b, err := h.Bundle(ctx, *dir, base, head)
		if err != nil {
			return err
		}
		defer b.Close()
		_, err = io.Copy(stdout, b)
		return err
	default:
		return h.Remove(ctx, *dir)
	}
}
