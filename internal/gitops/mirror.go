// Package gitops maintains worker-owned mirrors and stage-owned checkouts.
package gitops

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

type Mirrors struct {
	Dir    string
	Tokens func(ctx context.Context, repo string) (string, error)
}

var (
	repoName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]{1,100}$`)
	commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func (m *Mirrors) path(repo string) (string, error) {
	if !repoName.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return "", errors.New("invalid repository name")
	}
	return filepath.Join(m.Dir, repo+".git"), nil
}

// Serialize ref updates for tasks sharing a mirror, without blocking other repos.
var fetching sync.Map

func (m *Mirrors) Fetch(ctx context.Context, repo string, shas ...string) error {
	repo = strings.ToLower(repo)
	dir, err := m.path(repo)
	if err != nil {
		return err
	}
	for _, sha := range shas {
		if !commitID.MatchString(sha) {
			return errors.New("invalid fetch SHA")
		}
	}
	done := make(chan struct{})
	for {
		pending, loaded := fetching.LoadOrStore(dir, done)
		if !loaded {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-pending.(chan struct{}):
		}
	}
	defer func() { fetching.Delete(dir); close(done) }()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); errors.Is(err, os.ErrNotExist) {
		if err := git(ctx, dir, "init", "--bare", "--quiet").Run(); err != nil {
			return fmt.Errorf("initialize mirror: %w", err)
		}
	} else if err != nil {
		return err
	}
	var auth []string
	if m.Tokens != nil {
		token, err := m.Tokens(ctx, repo)
		if err != nil {
			return errors.New("get mirror credential failed")
		}
		if strings.ContainsAny(token, "\r\n\x00") {
			return errors.New("invalid mirror credential")
		}
		if token != "" {
			// Never pass the credential as an argument: every user on the
			// machine, including the stage account, can read process arguments.
			// The environment is readable only by Frosty's own user.
			basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
			auth = []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + basic}
		}
	}
	args := []string{"fetch", "--no-tags", "--no-write-fetch-head", "--prune", "https://github.com/" + repo + ".git", "+refs/heads/*:refs/heads/*"}
	for _, sha := range shas {
		// Keep the approved object reachable even across pruning and force pushes.
		args = append(args, "+"+sha+":refs/frosty/approved/"+sha)
	}
	cmd := git(ctx, dir, args...)
	cmd.Env = append(cmd.Env, auth...)
	// Git diagnostics may contain credentials.
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("git fetch failed for " + repo)
	}
	return nil
}

func (m *Mirrors) Bundle(ctx context.Context, repo, sha string) (io.ReadCloser, error) {
	dir, err := m.path(strings.ToLower(repo))
	if err != nil {
		return nil, err
	}
	if !commitID.MatchString(sha) {
		return nil, errors.New("invalid bundle SHA")
	}
	return bundle(ctx, dir, "", sha)
}

func git(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	for _, env := range cmd.Environ() {
		if strings.HasPrefix(env, "GIT_TRACE") || strings.HasPrefix(env, "GIT_CURL_VERBOSE=") {
			continue
		}
		// A parent git process must not redirect operations to its own tree.
		name, _, _ := strings.Cut(env, "=")
		switch name {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES":
			continue
		}
		cmd.Env = append(cmd.Env, env)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// git bundle only advertises named refs. Use HEAD for a checked-out candidate
// and a private temporary ref for arbitrary commits, including bare mirror SHAs.
func bundle(ctx context.Context, dir, base, head string) (io.ReadCloser, error) {
	ref := "HEAD"
	var cleanup func()
	if base != "" && head != "HEAD" {
		id, err := git(ctx, dir, "rev-parse", "--verify", "HEAD").Output()
		if err == nil && strings.TrimSpace(string(id)) == head {
			head = "HEAD"
		}
	}
	if head != "HEAD" {
		ref = "refs/frosty/bundles/" + rand.Text()
		if err := runWithStderr(git(ctx, dir, "update-ref", ref, head)); err != nil {
			return nil, fmt.Errorf("pin bundle commit: %w", err)
		}
		cleanup = func() { git(context.WithoutCancel(ctx), dir, "update-ref", "-d", ref, head).Run() }
	}
	args := []string{"bundle", "create", "-", ref}
	if base != "" {
		args = append(args, "^"+base)
	}
	return stream(git(ctx, dir, args...), cleanup)
}

// Stream pack data without buffering the repository. A failed child must
// surface as a read error, never as clean EOF on a truncated bundle.
func stream(cmd *exec.Cmd, cleanup func()) (io.ReadCloser, error) {
	r, w := io.Pipe()
	var stderr diagnostic
	cmd.Stdout, cmd.Stderr = w, &stderr
	if err := cmd.Start(); err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		if cleanup != nil {
			cleanup()
		}
		w.CloseWithError(stderr.wrap(err))
	}()
	return r, nil
}
