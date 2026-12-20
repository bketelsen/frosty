package gitops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Only for commands without credentials. Keep draining stderr after the limit
// so the child can finish even if it writes a large diagnostic.
type diagnostic []byte

func (d *diagnostic) Write(p []byte) (int, error) {
	*d = append(*d, p[:min(len(p), 4096-len(*d))]...)
	return len(p), nil
}

func (d diagnostic) wrap(err error) error {
	if err != nil && len(d) > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(d)))
	}
	return err
}

func runWithStderr(cmd *exec.Cmd) error {
	var stderr diagnostic
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.wrap(err)
}

type Helper interface {
	Create(ctx context.Context, dir, sha string, bundle io.Reader) error
	CloneLocal(ctx context.Context, dir, fromDir, sha string) error
	Bundle(ctx context.Context, dir, base, head string) (io.ReadCloser, error)
	Remove(ctx context.Context, dir string) error
}

type sudoHelper struct{ binary, account, root string }

func NewSudoHelper(binary, stageAccount, projectRoot string) Helper {
	return sudoHelper{binary, stageAccount, projectRoot}
}

func (h sudoHelper) command(ctx context.Context, op, dir string, args ...string) *exec.Cmd {
	prefix := []string{"-n", "-u", h.account, h.binary, "stagehelper", op, "--root", h.root, "--dir", dir}
	return exec.CommandContext(ctx, "sudo", append(prefix, args...)...)
}

func (h sudoHelper) Create(ctx context.Context, dir, sha string, bundle io.Reader) error {
	cmd := h.command(ctx, "create", dir, "--sha", sha)
	cmd.Stdin = bundle
	return runWithStderr(cmd)
}

func (h sudoHelper) CloneLocal(ctx context.Context, dir, fromDir, sha string) error {
	return runWithStderr(h.command(ctx, "clone-local", dir, "--from", fromDir, "--sha", sha))
}

func (h sudoHelper) Bundle(ctx context.Context, dir, base, head string) (io.ReadCloser, error) {
	return stream(h.command(ctx, "bundle", dir, "--base", base, "--head", head), nil)
}

func (h sudoHelper) Remove(ctx context.Context, dir string) error {
	return runWithStderr(h.command(ctx, "remove", dir))
}

type localHelper struct{ root string }

func NewLocalHelper(projectRoot string) Helper { return localHelper{projectRoot} }

// Check the entire existing prefix before creating anything. Reject aliases
// even within the project: a checkout must not redirect to another task.
func (h localHelper) path(dir string) (string, error) {
	if !filepath.IsAbs(h.root) {
		return "", errors.New("project root must be absolute")
	}
	if !filepath.IsLocal(dir) || !strings.HasPrefix(dir, ".frosty/") || filepath.Clean(dir) != dir {
		return "", errors.New("expected a clean relative path below .frosty/")
	}
	root, err := filepath.EvalSymlinks(h.root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, dir)
	for path := target; path != root; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("symlink in checkout path")
		}
		actual, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		if actual != path {
			return "", errors.New("checkout path resolves through symlink")
		}
		break
	}
	return target, nil
}

// Only accept ordinary checkouts created by this helper. A .git file or
// symlink can direct git outside the validated checkout.
func (h localHelper) source(dir string) (string, error) {
	path, err := h.path(dir)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(filepath.Join(path, ".git"))
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("expected a checkout with a local .git directory")
	}
	return path, nil
}

// Fork-controlled attributes must not invoke the stage account's LFS
// driver or checkout hooks.
func stageGit(ctx context.Context, dir string, args ...string) *exec.Cmd {
	flags := []string{"-c", "filter.lfs.smudge=", "-c", "filter.lfs.process=", "-c", "filter.lfs.required=false", "-c", "core.hooksPath=/dev/null"}
	cmd := git(ctx, dir, append(flags, args...)...)
	cmd.Env = append(cmd.Env, "GIT_LFS_SKIP_SMUDGE=1")
	return cmd
}

func (h localHelper) Create(ctx context.Context, dir, sha string, bundle io.Reader) error {
	return h.checkout(ctx, dir, sha, func(path string) error {
		cmd := stageGit(ctx, path, "bundle", "unbundle", "-")
		cmd.Stdin = bundle
		return runWithStderr(cmd)
	})
}

func (h localHelper) CloneLocal(ctx context.Context, dir, fromDir, sha string) error {
	from, err := h.source(fromDir)
	if err != nil {
		return err
	}
	return h.checkout(ctx, dir, sha, func(path string) error {
		return runWithStderr(stageGit(ctx, path, "fetch", "--no-tags", "--no-write-fetch-head", from, sha))
	})
}

func (h localHelper) checkout(ctx context.Context, dir, sha string, importObjects func(string) error) (err error) {
	path, err := h.path(dir)
	if err != nil {
		return err
	}
	if !commitID.MatchString(sha) {
		return errors.New("invalid checkout SHA")
	}
	root, err := os.OpenRoot(h.root)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = root.RemoveAll(dir)
		}
	}()
	if err := runWithStderr(stageGit(ctx, path, "init", "--quiet")); err != nil {
		return fmt.Errorf("initialize checkout: %w", err)
	}
	if err := importObjects(path); err != nil {
		return fmt.Errorf("import checkout objects: %w", err)
	}
	if err := runWithStderr(stageGit(ctx, path, "checkout", "--quiet", "--detach", sha)); err != nil {
		return fmt.Errorf("checkout commit: %w", err)
	}
	return nil
}

func (h localHelper) Bundle(ctx context.Context, dir, base, head string) (io.ReadCloser, error) {
	path, err := h.source(dir)
	if err != nil {
		return nil, err
	}
	if !commitID.MatchString(base) || head != "HEAD" && !commitID.MatchString(head) {
		return nil, errors.New("invalid bundle range")
	}
	return bundle(ctx, stageGit, path, base, head)
}

func (h localHelper) Remove(ctx context.Context, dir string) error {
	if _, err := h.path(dir); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(h.root)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(dir)
}
