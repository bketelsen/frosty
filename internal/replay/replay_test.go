package replay

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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

func commit(t *testing.T, dir, message string, files map[string]string) string {
	t.Helper()
	for path, data := range files {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-qm", message)
	return gitTest(t, dir, "rev-parse", "HEAD")
}

func clone(t *testing.T, source string) string {
	t.Helper()
	dir := t.TempDir()
	gitTest(t, dir, "clone", "--quiet", "--bare", "--no-local", source, dir)
	return dir
}

func fixture(t *testing.T, upstream map[string]string) (source, base, tip, head string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2021-06-15T02:03:04-04:00")
	source = t.TempDir()
	gitTest(t, source, "init", "-q", "-b", "main")
	gitTest(t, source, "config", "user.name", "Tester")
	gitTest(t, source, "config", "user.email", "test@localhost")
	base = commit(t, source, "base", map[string]string{"code": "original"})
	gitTest(t, source, "checkout", "-qb", "candidate")
	t.Setenv("GIT_AUTHOR_NAME", "snow[bot]")
	t.Setenv("GIT_AUTHOR_EMAIL", "123+snow[bot]@users.noreply.github.com")
	t.Setenv("GIT_COMMITTER_NAME", "Different")
	head = commit(t, source, "feat: café\n\nKeep this body.\nAnd this line.", map[string]string{"code": "reviewed", "new\nfile ": "add"})
	gitTest(t, source, "checkout", "-q", "main")
	tip = commit(t, source, "upstream", upstream)
	t.Setenv("GIT_COMMITTER_DATE", "2026-12-19T00:00:00Z")
	return
}

func TestPreviewCurrent(t *testing.T) {
	src, base, tip, head := fixture(t, map[string]string{"other": "upstream"})
	descendant := commit(t, src, "on tip", map[string]string{"extra": "test"})
	dir := clone(t, src)
	for _, pair := range [][2]string{{base, head}, {tip, descendant}} {
		got, err := Preview(t.Context(), dir, base, pair[0], pair[1])
		if err != nil || got.Kind != "current" || got.Commit != "" || len(got.Paths) != 0 {
			t.Fatalf("current = %+v, %v", got, err)
		}
	}
}

func TestPreviewReplaysDeterministically(t *testing.T) {
	src, base, tip, head := fixture(t, map[string]string{"other": "upstream"})
	first, second := clone(t, src), clone(t, src)
	gitTest(t, second, "config", "user.name", "Other")
	gitTest(t, second, "config", "user.email", "other@example.com")
	gitTest(t, second, "config", "i18n.commitEncoding", "ISO-8859-1")
	t.Setenv("GIT_DIR", src)
	var want string
	for _, dir := range []string{first, first, second} {
		got, err := Preview(t.Context(), dir, base, tip, head)
		if err != nil || got.Kind != "needs_verification" || got.Commit == "" || len(got.Paths) != 0 {
			t.Fatalf("preview = %+v, %v", got, err)
		}
		if want != "" && got.Commit != want {
			t.Fatalf("commit = %s, want %s", got.Commit, want)
		}
		want = got.Commit
	}
	t.Setenv("GIT_DIR", second)
	date := gitTest(t, second, "show", "-s", "--format=%cI", head)
	info := gitTest(t, second, "-c", "i18n.logOutputEncoding=UTF-8", "show", "-s", "--format=%P%n%an <%ae>%n%cn <%ce>%n%aI%n%cI%n%B", want)
	const author = "snow[bot] <123+snow[bot]@users.noreply.github.com>"
	if info != strings.Join([]string{tip, author, author, date, date, "feat: café\n\nKeep this body.\nAnd this line."}, "\n") {
		t.Fatalf("unexpected replay metadata: %q", info)
	}
	for file, data := range map[string]string{"other": "upstream", "code": "reviewed", "new\nfile ": "add"} {
		if got := gitTest(t, second, "show", want+":"+file); got != data {
			t.Fatalf("replayed %q = %q, want %q", file, got, data)
		}
	}
}

func TestPreviewConflictPaths(t *testing.T) {
	src, base, tip, head := fixture(t, map[string]string{"code": "upstream", "new\nfile ": "different"})
	got, err := Preview(t.Context(), clone(t, src), base, tip, head)
	if err != nil || got.Kind != "conflict" || got.Commit != "" || !slices.Equal(got.Paths, []string{"code", "new\nfile "}) {
		t.Fatalf("conflict = %+v, %v", got, err)
	}
}

func TestPreviewAlreadyIncluded(t *testing.T) {
	src, base, tip, head := fixture(t, map[string]string{"code": "reviewed", "new\nfile ": "add", "other": "upstream"})
	got, err := Preview(t.Context(), clone(t, src), base, tip, head)
	if err != nil || got.Kind != "already_included" || got.Commit != "" || len(got.Paths) != 0 {
		t.Fatalf("already included = %+v, %v", got, err)
	}
}

func TestPreviewRewrittenBase(t *testing.T) {
	src, base, tip, head := fixture(t, map[string]string{"other": "upstream"})
	_, err := Preview(t.Context(), clone(t, src), tip, base, head)
	if err == nil || err.Error() != "base branch was rewritten" {
		t.Fatalf("rewritten base error = %v", err)
	}
}

func TestPreviewSamePatch(t *testing.T) {
	// Upstream changes another file: the replayed patch is the reviewed one.
	src, base, tip, head := fixture(t, map[string]string{"other": "upstream"})
	got, err := Preview(t.Context(), clone(t, src), base, tip, head)
	if err != nil || got.Kind != "needs_verification" || !got.SamePatch {
		t.Fatalf("unrelated upstream change: %+v, %v", got, err)
	}
}

func TestPreviewChangedContextIsNotSamePatch(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	src := t.TempDir()
	gitTest(t, src, "init", "-q", "-b", "main")
	gitTest(t, src, "config", "user.name", "Tester")
	gitTest(t, src, "config", "user.email", "test@localhost")
	lines := func(first, last string) string {
		return strings.Join([]string{first, "b", "c", "d", "e", "f", last}, "\n") + "\n"
	}
	base := commit(t, src, "base", map[string]string{"code": lines("a", "g")})
	gitTest(t, src, "checkout", "-qb", "candidate")
	head := commit(t, src, "feat: change the last line", map[string]string{"code": lines("a", "G")})
	gitTest(t, src, "checkout", "-q", "main")
	// The first line is outside the merge conflict but inside the patch's
	// context, so the replay is clean and its patch differs.
	tip := commit(t, src, "upstream", map[string]string{"code": strings.Replace(lines("a", "g"), "e", "E", 1)})
	got, err := Preview(t.Context(), clone(t, src), base, tip, head)
	if err != nil || got.Kind != "needs_verification" || got.SamePatch {
		t.Fatalf("changed context: %+v, %v", got, err)
	}
}
