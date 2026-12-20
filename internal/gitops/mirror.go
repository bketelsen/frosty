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
	"time"
)

type Mirrors struct {
	WebURL string
	Dir    string
	Tokens func(ctx context.Context, repo string) (string, error)
}

var (
	repoName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]{1,100}$`)
	commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Path returns the worker-owned bare mirror path for repo.
func (m *Mirrors) Path(repo string) (string, error) {
	repo = strings.ToLower(repo)
	if !repoName.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return "", errors.New("invalid repository name")
	}
	return filepath.Join(m.Dir, repo+".git"), nil
}

// BranchTip reads a branch from the most recent fetch, never an arbitrary
// revision expression or a ref outside the mirrored heads.
func (m *Mirrors) BranchTip(ctx context.Context, repo, branch string) (string, error) {
	dir, err := m.Path(repo)
	if err != nil {
		return "", err
	}
	ref := "refs/heads/" + branch
	if err := git(ctx, dir, "check-ref-format", ref).Run(); err != nil {
		return "", errors.New("invalid branch name")
	}
	out, err := git(ctx, dir, "show-ref", "--verify", "--hash", ref).Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || !commitID.MatchString(sha) {
		return "", errors.New("branch missing from mirror")
	}
	return sha, nil
}

// Serialize ref updates for tasks sharing a mirror, without blocking other repos.
var fetching sync.Map

func (m *Mirrors) Fetch(ctx context.Context, repo string, shas ...string) error {
	return m.fetch(ctx, repo, "", shas...)
}

// FetchPull fetches the base repository's pull ref, even for fork heads.
// Refuse to silently substitute a newer revision for the requested one.
func (m *Mirrors) FetchPull(ctx context.Context, repo string, n int, base, head string) (string, error) {
	if n < 1 || !commitID.MatchString(base) || !commitID.MatchString(head) {
		return "", errors.New("invalid pull request")
	}
	ref := fmt.Sprintf("refs/pull/%d/head", n)
	if err := m.fetch(ctx, repo, ref, base); err != nil {
		return "", err
	}
	dir, err := m.Path(repo)
	if err != nil {
		return "", err
	}
	tip, err := git(ctx, dir, "show-ref", "--verify", "--hash", ref).Output()
	if err != nil || strings.TrimSpace(string(tip)) != head {
		return "", errors.New("pull request head changed")
	}
	out, err := git(ctx, dir, "merge-base", base, head).Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || !commitID.MatchString(sha) {
		return "", errors.New("no pull request merge base")
	}
	return sha, nil
}

func (m *Mirrors) fetch(ctx context.Context, repo, pullRef string, shas ...string) error {
	repo = strings.ToLower(repo)
	dir, err := m.Path(repo)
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
	var token string
	if m.Tokens != nil {
		token, err = m.Tokens(ctx, repo)
		if err != nil {
			return errors.New("get mirror credential failed")
		}
	}
	auth, err := gitAuth(token)
	if err != nil {
		return err
	}
	args := []string{"fetch", "--no-tags", "--no-write-fetch-head", "--prune", m.remote(repo)}
	if pullRef == "" {
		args = append(args, "+refs/heads/*:refs/heads/*")
	}
	for _, sha := range shas {
		// Keep the approved object reachable even across pruning and force pushes.
		args = append(args, "+"+sha+":refs/frosty/approved/"+sha)
	}
	if pullRef != "" {
		args = append(args, "+"+pullRef+":"+pullRef)
	}
	// Git diagnostics may contain credentials.
	if _, err := networkGit(ctx, dir, auth, nil, args...); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("git fetch failed for " + repo)
	}
	return nil
}

func (m *Mirrors) Bundle(ctx context.Context, repo, sha string, additional ...string) (io.ReadCloser, error) {
	dir, err := m.Path(repo)
	if err != nil {
		return nil, err
	}
	if !commitID.MatchString(sha) {
		return nil, errors.New("invalid bundle SHA")
	}
	for _, id := range additional {
		if !commitID.MatchString(id) {
			return nil, errors.New("invalid bundle SHA")
		}
	}
	return bundle(ctx, git, dir, "", sha, additional...)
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
func bundle(ctx context.Context, command func(context.Context, string, ...string) *exec.Cmd, dir, base, head string, additional ...string) (io.ReadCloser, error) {
	if base != "" && head != "HEAD" {
		id, err := command(ctx, dir, "rev-parse", "--verify", "HEAD").Output()
		if err == nil && strings.TrimSpace(string(id)) == head {
			head = "HEAD"
		}
	}
	args := []string{"bundle", "create", "-"}
	pins := make(map[string]string)
	cleanup := func() {
		for ref, sha := range pins {
			_ = command(context.WithoutCancel(ctx), dir, "update-ref", "-d", ref, sha).Run()
		}
	}
	for _, sha := range append([]string{head}, additional...) {
		ref := "HEAD"
		if sha != "HEAD" {
			ref = "refs/frosty/bundles/" + rand.Text()
			if err := runWithStderr(command(ctx, dir, "update-ref", ref, sha)); err != nil {
				cleanup()
				return nil, fmt.Errorf("pin bundle commit: %w", err)
			}
			pins[ref] = sha
		}
		args = append(args, ref)
	}
	if base != "" {
		args = append(args, "^"+base)
	}
	return stream(command(ctx, dir, args...), cleanup)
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

func (m *Mirrors) remote(repo string) string {
	base := strings.TrimRight(m.WebURL, "/")
	if base == "" {
		base = "https://github.com"
	}
	return base + "/" + repo + ".git"
}

// Arguments and remote URLs are visible to other accounts. Keep credentials
// in the child environment only, and discard authenticated git diagnostics.
func networkGit(ctx context.Context, dir string, auth []string, stderr io.Writer, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := git(ctx, dir, args...)
	cmd.Env = append(cmd.Env, auth...)
	cmd.Env = append(cmd.Env, "GIT_HTTP_LOW_SPEED_LIMIT=1000", "GIT_HTTP_LOW_SPEED_TIME=60")
	cmd.Stderr = stderr
	// A remote helper may still hold the pipes open after git is killed.
	cmd.WaitDelay = 5 * time.Second
	return cmd.Output()
}

func gitAuth(token string) ([]string, error) {
	if strings.ContainsAny(token, "\r\n\x00") {
		return nil, errors.New("invalid git credential")
	}
	if token == "" {
		return nil, nil
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + basic}, nil
}

func (m *Mirrors) ImportBundle(ctx context.Context, repo string, r io.Reader, sha string) error {
	dir, err := m.Path(repo)
	if err != nil {
		return err
	}
	if !commitID.MatchString(sha) {
		return errors.New("invalid candidate SHA")
	}
	cmd := git(ctx, dir, "bundle", "unbundle", "-")
	cmd.Stdin = r
	out, err := cmd.Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) != 2 || fields[0] != sha {
		return errors.New("bundle did not supply the reviewed candidate")
	}
	return m.PinCandidate(ctx, repo, sha)
}

// PinCandidate keeps a replay or imported candidate reachable across fetches.
func (m *Mirrors) PinCandidate(ctx context.Context, repo, sha string) error {
	dir, err := m.Path(repo)
	if err != nil {
		return err
	}
	if !commitID.MatchString(sha) {
		return errors.New("invalid candidate SHA")
	}
	kind, err := git(ctx, dir, "cat-file", "-t", sha).Output()
	if err != nil || strings.TrimSpace(string(kind)) != "commit" {
		return errors.New("candidate is not a commit")
	}
	return git(ctx, dir, "update-ref", "refs/frosty/candidates/"+sha, sha).Run()
}

func (m *Mirrors) VerifyCandidate(ctx context.Context, repo, base, sha string) error {
	dir, err := m.Path(repo)
	if err != nil {
		return err
	}
	if !commitID.MatchString(sha) || !commitID.MatchString(base) {
		return errors.New("invalid candidate range")
	}
	ref := "refs/frosty/candidates/" + sha
	out, err := git(ctx, dir, "rev-parse", "--verify", ref).Output()
	if err != nil || strings.TrimSpace(string(out)) != sha {
		return errors.New("reviewed candidate missing from mirror")
	}
	out, err = git(ctx, dir, "rev-list", "--parents", "-n", "1", sha).Output()
	if err != nil || strings.TrimSpace(string(out)) != sha+" "+base {
		return errors.New("candidate parent differs from approved base")
	}
	return nil
}

type PushResult struct{ Workflow string }

type WorkflowRefusal struct{ File string }

func (*WorkflowRefusal) Error() string { return "workflow push refused" }

var publishBranch = regexp.MustCompile(`^frosty/[0-9a-f]{16}$`)
var workflowRefusal = regexp.MustCompile("refusing to allow a GitHub App to create or update workflow `(\\.github/workflows/[^`\\r\\n]+)` without `workflows` permission")

var ErrBranchChanged = errors.New("PR branch changed outside Frosty")

func (m *Mirrors) Push(ctx context.Context, repo, sha, branch, token string) (PushResult, error) {
	return m.push(ctx, repo, "", sha, branch, token, nil)
}

// UpdateWithLease permits replacement of only the exact reviewed head. A
// previous successful push whose reply was lost is safe to resume.
func (m *Mirrors) UpdateWithLease(ctx context.Context, repo, old, next, branch, token string) error {
	return m.UpdateWithLeaseChecked(ctx, repo, old, next, branch, token, nil)
}

// UpdateWithLeaseChecked runs beforePush only after confirming the lease,
// and skips it when reconciling a push that has already succeeded.
func (m *Mirrors) UpdateWithLeaseChecked(ctx context.Context, repo, old, next, branch, token string, beforePush func() error) error {
	if !commitID.MatchString(old) || old == strings.Repeat("0", 40) {
		return errors.New("invalid update lease")
	}
	_, err := m.push(ctx, repo, old, next, branch, token, beforePush)
	return err
}

func (m *Mirrors) push(ctx context.Context, repo, old, sha, branch, token string, beforePush func() error) (PushResult, error) {
	repo = strings.ToLower(repo)
	dir, err := m.Path(repo)
	if err != nil {
		return PushResult{}, err
	}
	if !commitID.MatchString(sha) || sha == strings.Repeat("0", 40) || !publishBranch.MatchString(branch) || token == "" {
		return PushResult{}, errors.New("invalid publish request")
	}
	auth, err := gitAuth(token)
	if err != nil {
		return PushResult{}, err
	}
	ref, remote := "refs/heads/"+branch, m.remote(repo)
	tip := func(ctx context.Context) (string, error) {
		out, err := networkGit(ctx, dir, auth, nil, "ls-remote", "--refs", remote, ref)
		if err != nil {
			return "", errors.New("could not verify remote branch")
		}
		if len(out) == 0 {
			return "", nil
		}
		fields := strings.Fields(string(out))
		if len(fields) != 2 || fields[1] != ref || !commitID.MatchString(fields[0]) {
			return "", errors.New("invalid remote branch response")
		}
		return fields[0], nil
	}
	current, err := tip(ctx)
	if err != nil || current == sha {
		return PushResult{}, err
	}
	if current != old {
		if old != "" {
			return PushResult{}, ErrBranchChanged
		}
		return PushResult{}, errors.New("publish branch already has a different tip")
	}
	if beforePush != nil {
		if err := beforePush(); err != nil {
			return PushResult{}, err
		}
	}
	var stderr diagnostic
	_, pushErr := networkGit(ctx, dir, auth, &stderr, "push", "--force-with-lease="+ref+":"+old, remote, sha+":"+ref)
	if old != "" {
		// A cancelled push can still have updated the remote. Reconcile its
		// tip so the publisher can finish the post-push review cleanup.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
	}
	if pushErr != nil {
		// The branch can change after our first read. Check again to
		// distinguish lease loss from transport or permission failures.
		if old != "" {
			if after, readErr := tip(ctx); readErr == nil && after != old {
				if after == sha {
					return PushResult{}, nil
				}
				return PushResult{}, ErrBranchChanged
			}
		}
		// Only the named workflow may cross the credential boundary.
		if match := workflowRefusal.FindSubmatch(stderr); match != nil {
			file := string(match[1])
			if !strings.Contains(file, token) && !strings.Contains(file, strings.TrimPrefix(auth[2], "GIT_CONFIG_VALUE_0=Authorization: Basic ")) {
				return PushResult{Workflow: file}, &WorkflowRefusal{File: file}
			}
		}
		return PushResult{}, errors.New("git push failed")
	}
	if current, err = tip(ctx); err != nil {
		return PushResult{}, err
	}
	if current != sha {
		if old != "" {
			return PushResult{}, ErrBranchChanged
		}
		return PushResult{}, errors.New("remote branch does not match reviewed candidate")
	}
	return PushResult{}, nil
}
