package gitops

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
)

const repo = "owner/project"

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func fixture(t *testing.T) (Mirrors, string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	gitTest(t, dir, "config", "--global", "user.name", "Test")
	gitTest(t, dir, "config", "--global", "user.email", "test@localhost")
	remote := filepath.Join(dir, "project.git")
	gitTest(t, dir, "init", "-q", "-b", "main", remote)
	gitTest(t, remote, "commit", "--allow-empty", "-qm", "base")
	gitTest(t, dir, "config", "--global", "url.file://"+remote+".insteadOf", "https://github.com/"+repo+".git")
	return Mirrors{Dir: t.TempDir()}, remote, gitTest(t, remote, "rev-parse", "HEAD")
}

func TestFetchGetsUnreachableApprovedSHA(t *testing.T) {
	m, remote, approved := fixture(t)
	gitTest(t, remote, "checkout", "-q", "--orphan", "replacement")
	gitTest(t, remote, "commit", "--allow-empty", "-qm", "replacement")
	gitTest(t, remote, "branch", "-M", "main")
	if got := gitTest(t, remote, "rev-list", "--all"); strings.Contains(got, approved) {
		t.Fatal("approved commit still reachable")
	}
	if err := m.Fetch(t.Context(), "Owner/Project", approved); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.Dir, repo+".git")
	if tip := gitTest(t, dir, "rev-parse", "refs/heads/main"); tip != gitTest(t, remote, "rev-parse", "HEAD") {
		t.Errorf("tip = %s", tip)
	}
	if got := gitTest(t, dir, "cat-file", "-t", approved); got != "commit" {
		t.Fatalf("approved object = %s", got)
	}
}

func TestFetchPassesTokenPerCommand(t *testing.T) {
	m, _, sha := fixture(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("REAL_GIT", real)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("MARKER", filepath.Join(bin, "header"))
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:fixture-credential"))
	// Other users can read a process's arguments but not its environment, so
	// the credential must arrive through git's environment config only.
	// Record only that the header was seen, never its value.
	script := `#!/bin/bash
expected='` + encoded + `'
for arg in "$@"; do
  if [[ "$arg" == *fixture-credential* || "$arg" == *"$expected"* ]]; then echo "credential in arguments" >&2; exit 2; fi
done
if [[ "$1" == fetch && "$GIT_CONFIG_COUNT" == 1 && "$GIT_CONFIG_KEY_0" == "http.extraHeader" && "$GIT_CONFIG_VALUE_0" == "Authorization: Basic $expected" ]]; then
  touch "$MARKER"
  if [[ -n "$FAIL_FETCH" ]]; then echo "$GIT_CONFIG_VALUE_0" >&2; exit 1; fi
fi
exec "$REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m.Tokens = func(ctx context.Context, name string) (string, error) {
		if name != repo {
			t.Errorf("repo = %q", name)
		}
		return "fixture-credential", nil
	}
	if err := m.Fetch(t.Context(), repo, sha); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(os.Getenv("MARKER")); err != nil {
		t.Fatal("missing per-command authorization header")
	}
	b, err := os.ReadFile(filepath.Join(m.Dir, repo+".git", "config"))
	if err != nil || strings.Contains(string(b), "fixture-credential") || strings.Contains(string(b), encoded) {
		t.Fatal("missing config or leaked credential")
	}
	t.Setenv("FAIL_FETCH", "1")
	if err := m.Fetch(t.Context(), repo); err == nil || strings.Contains(err.Error(), "fixture-credential") || strings.Contains(err.Error(), encoded) {
		t.Fatal("fetch failure missing or leaked credential")
	}
}

func TestHelperCreateCloneBundleRemove(t *testing.T) {
	m, _, base := fixture(t)
	ctx := t.Context()
	if err := m.Fetch(ctx, repo, base); err != nil {
		t.Fatal(err)
	}
	bundle, err := m.Bundle(ctx, repo, base)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	root := t.TempDir()
	h := NewLocalHelper(root)
	const impl = ".frosty/1/implement-1"
	const review = ".frosty/1/review-1"
	if err := h.Create(ctx, impl, base, bundle); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, impl)
	if got := gitTest(t, src, "rev-parse", "HEAD"); got != base || gitTest(t, src, "branch", "--show-current") != "" {
		t.Fatalf("expected detached base, got %s", got)
	}
	if err := os.WriteFile(filepath.Join(src, "hello"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, src, "add", "hello")
	gitTest(t, src, "commit", "-qm", "candidate")
	head := gitTest(t, src, "rev-parse", "HEAD")
	if err := h.CloneLocal(ctx, review, impl, head); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, review)
	if got := gitTest(t, dst, "rev-parse", "HEAD"); got != head || gitTest(t, dst, "branch", "--show-current") != "" {
		t.Fatalf("expected detached candidate, got %s", got)
	}
	handoff, err := h.Bundle(ctx, review, base, head)
	if err != nil {
		t.Fatal(err)
	}
	defer handoff.Close()
	data, err := io.ReadAll(handoff)
	if err != nil || !strings.Contains(string(data), "-"+base) {
		t.Fatalf("missing bundle prerequisite, %v", err)
	}
	file := filepath.Join(root, "handoff.bundle")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(m.Dir, repo+".git")
	gitTest(t, mirror, "fetch", "-q", file, "HEAD")
	if got := gitTest(t, mirror, "rev-list", "--parents", "-1", "FETCH_HEAD"); got != head+" "+base {
		t.Fatalf("candidate and parent = %s", got)
	}
	for _, dir := range []string{impl, review} {
		if err := h.Remove(ctx, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("checkout remains: %v", err)
		}
	}
}

func TestHelperRefusesEscapes(t *testing.T) {
	root, out := t.TempDir(), t.TempDir()
	h := NewLocalHelper(root)
	ctx := t.Context()
	sha := strings.Repeat("a", 40)
	if err := os.MkdirAll(filepath.Join(root, ".frosty", "exists"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(root, ".frosty", "link")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"../x", out, "x", ".frosty/../x", ".frosty/1/..", ".frosty/link/x", ".frosty/link"} {
		if err := h.Remove(ctx, dir); err == nil {
			t.Errorf("remove accepted %s", dir)
		}
		if err := h.Create(ctx, dir, sha, strings.NewReader("")); err == nil {
			t.Errorf("create accepted %s", dir)
		}
		if err := h.CloneLocal(ctx, ".frosty/new", dir, sha); err == nil {
			t.Errorf("clone accepted %s", dir)
		}
		if b, err := h.Bundle(ctx, dir, sha, sha); err == nil {
			b.Close()
			t.Errorf("bundle accepted %s", dir)
		}
	}
	if err := h.Create(ctx, ".frosty/exists", sha, strings.NewReader("")); !errors.Is(err, os.ErrExist) {
		t.Errorf("existing checkout: %v", err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal("outside directory affected")
	}
}

// Exercise the actual embedded commands against detached checkouts. The model
// leaves ignored files behind, which clean acceptance must not see.
func TestPipelineCommandsInCheckout(t *testing.T) {
	m, _, base := fixture(t)
	ctx := t.Context()
	if err := m.Fetch(ctx, repo, base); err != nil {
		t.Fatal(err)
	}
	b, err := m.Bundle(ctx, repo, base)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	root := t.TempDir()
	helper := NewLocalHelper(root)
	const dir = ".frosty/1/implement-1"
	if err := helper.Create(ctx, dir, base, b); err != nil {
		t.Fatal(err)
	}
	url, _ := fakehost.New(t, root, func(ctx context.Context, step fakehost.Step) stageflow.Envelope {
		if step.StageID == "review" {
			return stageflow.Envelope{Status: "success", Summary: "done", Payload: map[string]any{"verdict": "approve"}}
		}
		if step.StageID == "implement" {
			for name, content := range map[string]string{"hello": "it's {{ fine }}", ".gitignore": "scratch\n", "scratch": "ignored"} {
				if err := os.WriteFile(filepath.Join(step.Checkout, name), []byte(content), 0600); err != nil {
					t.Error(err)
				}
			}
		}
		return stageflow.Envelope{Status: "success", Summary: "done"}
	})
	c := stageflow.New(url, "", nil, nil)
	defer c.Close()
	p := pipelines.Params{BaseSHA: base, MaxAttempts: 1, Coder: "test/coder", Reviewer: "test/reviewer", Check: "set -e\ntest ! -e scratch\ngrep -Fx \"it's {{ fine }}\" 'hello'"}
	verify := func(stage, checkout, sha string, render func(pipelines.Params) (map[string]any, error)) stageflow.Attempt {
		t.Helper()
		pipe, err := render(p)
		if err != nil {
			t.Fatal(err)
		}
		result, err := c.StartRun(ctx, stageflow.StartRequest{ProjectRoot: root, Checkout: checkout, GitSHA: sha, Pipeline: pipe, Task: stageflow.Task{ID: "frosty-1-" + stage + "-1", Goal: stage, GitIdentity: &stageflow.GitIdentity{Name: "test[bot]", Email: "1+test[bot]@users.noreply.github.com"}}})
		if err != nil {
			t.Fatal(err)
		}
		w, err := c.WaitRun(ctx, result.RunID, "terminal")
		if err != nil {
			t.Fatal(err)
		}
		v, err := c.Verification(ctx, result.RunID, stage)
		if err != nil || len(v.Attempts) != 1 || w.Run.Status != "succeeded" {
			t.Fatalf("run = %+v, verification = %+v, err = %v", w.Run, v, err)
		}
		return v.Attempts[0]
	}
	a := verify("implement", dir, base, pipelines.Implement)
	candidate, ok := a.PassedStdout("candidate")
	if checked, passed := a.PassedStdout("checked"); !ok || !passed || candidate != checked {
		t.Fatalf("checks = %+v", a.Checks)
	}
	if got := gitTest(t, filepath.Join(root, dir), "rev-list", "--parents", "-1", candidate); got != candidate+" "+base {
		t.Fatalf("parents = %s", got)
	}
	const review = ".frosty/1/review-1"
	if err := helper.CloneLocal(ctx, review, dir, candidate); err != nil {
		t.Fatal(err)
	}
	if got, ok := verify("review", review, candidate, pipelines.Review).PassedStdout("reviewed"); !ok || got != candidate {
		t.Fatalf("reviewed = %s, %v", got, ok)
	}
}

func TestHelperRejectsRedirectedGitDirectory(t *testing.T) {
	root := t.TempDir()
	h := NewLocalHelper(root)
	const dir = ".frosty/1/review-1"
	path := filepath.Join(root, dir)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	_, remote, sha := fixture(t)
	if err := os.Symlink(filepath.Join(remote, ".git"), filepath.Join(path, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := h.CloneLocal(t.Context(), ".frosty/2/review-1", dir, sha); err == nil {
		t.Error("cloned checkout with a redirected git directory")
	}
	if b, err := h.Bundle(t.Context(), dir, sha, sha); err == nil {
		b.Close()
		t.Error("bundled checkout with a redirected git directory")
	}
}

func TestHelperStderr(t *testing.T) {
	bin, root := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for _, prog := range []string{"sudo", "git"} {
		if err := os.WriteFile(filepath.Join(bin, prog), []byte(`#!/bin/bash
printf 'checkout failed: %05000dtrailing message' 0 >&2
exit 42
`), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	sha := strings.Repeat("a", 40)
	const dir = ".frosty/1/checkout"
	if err := os.MkdirAll(filepath.Join(root, dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 42 {
			t.Fatalf("expected exit 42, got %v", err)
		}
		_, diagnostic, ok := strings.Cut(err.Error(), "checkout failed: ")
		if !ok || len(diagnostic)+len("checkout failed: ") > 4096 || strings.Contains(diagnostic, "trailing message") {
			t.Errorf("missing or unbounded stderr (error length %d)", len(err.Error()))
		}
	}
	for name, h := range map[string]Helper{"sudo": NewSudoHelper("frosty", "stage", root), "local": NewLocalHelper(root)} {
		t.Run(name, func(t *testing.T) {
			check(t, h.Create(ctx, ".frosty/1/new", sha, strings.NewReader("")))
			check(t, h.CloneLocal(ctx, ".frosty/1/clone", dir, sha))
			if name == "sudo" {
				check(t, h.Remove(ctx, dir))
			}
			for _, head := range []string{"HEAD", sha} {
				b, err := h.Bundle(ctx, dir, sha, head)
				if err == nil {
					_, err = io.Copy(io.Discard, b)
					b.Close()
				}
				check(t, err)
			}
		})
	}
}

func TestVerifyCandidateRejectsMerge(t *testing.T) {
	m, _, base := fixture(t)
	if err := m.Fetch(t.Context(), repo, base); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.Dir, repo+".git")
	makeCommit := func(parents ...string) string {
		args := []string{"commit-tree", base + "^{tree}", "-m", "candidate"}
		for _, parent := range parents {
			args = append(args, "-p", parent)
		}
		sha := gitTest(t, dir, args...)
		gitTest(t, dir, "update-ref", "refs/frosty/candidates/"+sha, sha)
		return sha
	}
	single := makeCommit(base)
	if err := m.VerifyCandidate(t.Context(), repo, base, single); err != nil {
		t.Fatal(err)
	}
	merge := makeCommit(base, single)
	if m.VerifyCandidate(t.Context(), repo, base, merge) == nil {
		t.Fatal("accepted a second parent")
	}
}

func TestGitNetworkEnvironment(t *testing.T) {
	m, _, base := fixture(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("REAL_GIT", real)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("MARKER", filepath.Join(bin, "calls"))
	t.Setenv("GIT_HTTP_LOW_SPEED_LIMIT", "0")
	t.Setenv("GIT_HTTP_LOW_SPEED_TIME", "0")
	const script = `#!/bin/sh
case "$1" in
  fetch|push|ls-remote) echo "$1 $GIT_HTTP_LOW_SPEED_LIMIT $GIT_HTTP_LOW_SPEED_TIME" >>"$MARKER" ;;
esac
exec "$REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.Fetch(t.Context(), repo, base); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Push(t.Context(), repo, base, "frosty/0123456789abcdef", "test-token"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(os.Getenv("MARKER"))
	if err != nil || string(got) != "fetch 1000 60\nls-remote 1000 60\npush 1000 60\nls-remote 1000 60\n" {
		t.Errorf("git command environment %q, %v", got, err)
	}
}

func TestStageHelperDisablesLFSAndHooks(t *testing.T) {
	m, _, sha := fixture(t)
	ctx := t.Context()
	if err := m.Fetch(ctx, repo, sha); err != nil {
		t.Fatal(err)
	}
	b, err := m.Bundle(ctx, repo, sha)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("REAL_GIT", real)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GIT_LFS_SKIP_SMUDGE", "0")
	t.Setenv("GIT_LOG", filepath.Join(bin, "log"))
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(`#!/bin/sh
case "$PWD" in */.frosty/*) echo "$GIT_LFS_SKIP_SMUDGE $*" >> "$GIT_LOG";; esac
exec "$REAL_GIT" "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	h := NewLocalHelper(t.TempDir())
	if err := h.Create(ctx, ".frosty/a", sha, b); err != nil {
		t.Fatal(err)
	}
	if err := h.CloneLocal(ctx, ".frosty/b", ".frosty/a", sha); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(os.Getenv("GIT_LOG"))
	if err != nil || !strings.Contains(string(data), " checkout ") {
		t.Fatal(string(data), err)
	}
	for line := range strings.Lines(string(data)) {
		if !strings.HasPrefix(line, "1 -c filter.lfs.smudge= -c filter.lfs.process= -c filter.lfs.required=false -c core.hooksPath=/dev/null ") {
			t.Errorf("unsafe git: %s", line)
		}
	}
}
