package gitops

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const updateBranch = "frosty/0123456789abcdef"

func updateFixture(t *testing.T) (m Mirrors, remote, old, candidate string) {
	t.Helper()
	m, remote, old = fixture(t)
	gitTest(t, remote, "branch", updateBranch, old)
	if err := m.Fetch(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	dir, err := m.Path("Owner/Project")
	if err != nil {
		t.Fatal(err)
	}
	if tip, err := m.BranchTip(t.Context(), repo, updateBranch); err != nil || tip != old {
		t.Fatalf("branch tip = %q, %v", tip, err)
	}
	candidate = gitTest(t, dir, "commit-tree", old+"^{tree}", "-p", old, "-m", "replayed")
	if err := m.PinCandidate(t.Context(), repo, candidate); err != nil {
		t.Fatal(err)
	}
	if err := m.VerifyCandidate(t.Context(), repo, old, candidate); err != nil {
		t.Fatal(err)
	}
	return
}

func wrapGit(t *testing.T, script string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("REAL_GIT", real)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/bash\nset -e\n"+script+"\nexec \"$REAL_GIT\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateWithLeaseRefusesForeignPush(t *testing.T) {
	m, remote, old, candidate := updateFixture(t)
	foreign := gitTest(t, remote, "commit-tree", old+"^{tree}", "-p", old, "-m", "foreign")
	t.Setenv("REMOTE", remote)
	t.Setenv("FOREIGN", foreign)
	t.Setenv("REF", "refs/heads/"+updateBranch)
	// Simulate a writer winning the race after ls-remote, before git push.
	wrapGit(t, `if [[ "$1" == push ]]; then "$REAL_GIT" -C "$REMOTE" update-ref "$REF" "$FOREIGN"; fi`)
	for range 2 {
		err := m.UpdateWithLease(t.Context(), repo, old, candidate, updateBranch, "test-token")
		if !errors.Is(err, ErrBranchChanged) || err.Error() != "PR branch changed outside Frosty" {
			t.Fatalf("foreign push error = %v", err)
		}
		if got := gitTest(t, remote, "rev-parse", updateBranch); got != foreign {
			t.Fatalf("remote tip = %s, want %s", got, foreign)
		}
	}
}

func TestUpdateTokenNotInArgs(t *testing.T) {
	m, remote, old, candidate := updateFixture(t)
	const token = "fixture-credential"
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	t.Setenv("EXPECTED", encoded)
	t.Setenv("REF", "refs/heads/"+updateBranch)
	t.Setenv("OLD", old)
	t.Setenv("NEW", candidate)
	t.Setenv("CALLS", filepath.Join(t.TempDir(), "calls"))
	wrapGit(t, `
for arg in "$@"; do
  if [[ "$arg" == *fixture-credential* || "$arg" == *"$EXPECTED"* ]]; then exit 2; fi
done
if [[ "$1" == push || "$1" == ls-remote ]]; then
  [[ "$GIT_CONFIG_COUNT" == 1 && "$GIT_CONFIG_KEY_0" == http.extraHeader && "$GIT_CONFIG_VALUE_0" == "Authorization: Basic $EXPECTED" ]]
  echo "$1" >>"$CALLS"
fi
if [[ "$1" == push ]]; then
  [[ "$2" == "--force-with-lease=$REF:$OLD" && "$4" == "$NEW:$REF" ]]
fi`)
	if err := m.UpdateWithLease(t.Context(), repo, old, candidate, updateBranch, token); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(os.Getenv("CALLS"))
	if err != nil || string(calls) != "ls-remote\npush\nls-remote\n" {
		t.Fatalf("unexpected authenticated commands %q, %v", calls, err)
	}
	if got := gitTest(t, remote, "rev-parse", updateBranch); got != candidate {
		t.Fatalf("remote tip = %q, want %q", got, candidate)
	}
	if err := m.UpdateWithLease(t.Context(), repo, old, candidate, updateBranch, token); err != nil {
		t.Fatalf("already pushed: %v", err)
	}
	config, err := os.ReadFile(filepath.Join(m.Dir, repo+".git", "config"))
	if err != nil || strings.Contains(string(config), token) || strings.Contains(string(config), encoded) {
		t.Fatal("missing config or leaked credential")
	}
}

func TestUpdateRejectsEmptyLeaseAndMissingBranch(t *testing.T) {
	m, remote, old, candidate := updateFixture(t)
	gitTest(t, remote, "branch", "-D", updateBranch)
	if err := m.UpdateWithLease(t.Context(), repo, "", candidate, updateBranch, "token"); err == nil {
		t.Error("empty lease accepted")
	}
	if err := m.UpdateWithLease(t.Context(), repo, old, candidate, updateBranch, "token"); !errors.Is(err, ErrBranchChanged) {
		t.Fatalf("deleted branch error = %v", err)
	}
	if got := gitTest(t, remote, "branch", "--list", updateBranch); got != "" {
		t.Fatal("deleted branch recreated")
	}
}

func TestUpdateRejectsNullCandidate(t *testing.T) {
	m, remote, old, _ := updateFixture(t)
	if err := m.UpdateWithLease(t.Context(), repo, old, strings.Repeat("0", 40), updateBranch, "token"); err == nil {
		t.Fatal("null candidate accepted")
	}
	if got := gitTest(t, remote, "rev-parse", updateBranch); got != old {
		t.Fatalf("remote tip = %q, want %q", got, old)
	}
}

func TestUpdateErrorDoesNotExposeCredential(t *testing.T) {
	m, _, old, candidate := updateFixture(t)
	wrapGit(t, `if [[ "$1" == push ]]; then echo "fixture-credential $GIT_CONFIG_VALUE_0" >&2; exit 1; fi`)
	err := m.UpdateWithLease(t.Context(), repo, old, candidate, updateBranch, "fixture-credential")
	if err == nil || err.Error() != "git push failed" {
		t.Fatal("expected a sanitized transport error")
	}
}

func TestLeaseConfirmsPushAfterCancellation(t *testing.T) {
	m, _, old, candidate := updateFixture(t)
	// Simulate shutdown after the remote accepted the push but before
	// the git client received its reply.
	signal := filepath.Join(t.TempDir(), "pushed")
	t.Setenv("PUSHED", signal)
	wrapGit(t, `if [[ "$1" == push ]]; then
  "$REAL_GIT" "$@"
  touch "$PUSHED"
  exec sleep 10
fi`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.UpdateWithLease(ctx, repo, old, candidate, updateBranch, "token") }()
	for {
		if _, err := os.Stat(signal); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal("push did not reach remote", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal("failed to confirm accepted update", err)
	}
}
