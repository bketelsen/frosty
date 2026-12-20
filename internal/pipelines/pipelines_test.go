package pipelines

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func params() Params {
	return Params{Coder: "provider/coder", Reviewer: "provider/reviewer", BaseSHA: strings.Repeat("a", 40), Check: "go test ./...", MaxAttempts: 3}
}

type object = map[string]any

func stage(t *testing.T, fn func(Params) (object, error), p Params) object {
	t.Helper()
	body, err := fn(p)
	if err != nil {
		t.Fatal(err)
	}
	stages, ok := body["stages"].([]any)
	if !ok || len(stages) != 1 {
		t.Fatalf("stages = %v", body["stages"])
	}
	return stages[0].(object)
}

// Verbatim verify commands from docs/specs/stageflow-integration.md §2b.
const (
	candidateCommand = `set -e
git add -A
tree=$(git write-tree)
if [[ "$tree" == "$(git rev-parse <BASE_SHA>^{tree})" ]]; then
  echo "No changes from approved base" >&2
  exit 1
fi
candidate=$(git commit-tree "$tree" -p <BASE_SHA> -m 'Frosty delivery candidate')
git checkout --quiet --detach "$candidate"
echo "$candidate"`
	changesCommand    = `git diff --name-status <BASE_SHA> HEAD`
	acceptanceCommand = `set -e
candidate=$(git rev-parse HEAD)
clean=$(mktemp -d)
trap 'rm -rf -- "$clean"' EXIT
git -C "$clean" init --quiet
git -C "$clean" fetch --quiet --no-tags --no-write-fetch-head "$PWD" "$candidate"
git -C "$clean" checkout --quiet --detach "$candidate"
cd "$clean"
bash -c '<CHECK>'
git diff --exit-code HEAD
test "$(git rev-parse HEAD)" = "$candidate"`
	checkedCommand = `git diff --exit-code HEAD && git rev-parse HEAD`
)

func TestImplementHasVerifyChecksAndRepair(t *testing.T) {
	p := params()
	s := stage(t, Implement, p)
	if s["model"] != p.Coder || !reflect.DeepEqual(s["gate_kinds"], []any{"free_text"}) {
		t.Errorf("stage = %v", s)
	}
	repair := s["on_verify_fail"].(object)
	if repair["mode"] != "repair" || repair["max_attempts"] != p.MaxAttempts || repair["retry_safety"] != "idempotent" || repair["include_failed_checks"] != true {
		t.Errorf("repair = %v", repair)
	}
	want := []string{
		strings.ReplaceAll(candidateCommand, "<BASE_SHA>", p.BaseSHA),
		strings.ReplaceAll(changesCommand, "<BASE_SHA>", p.BaseSHA),
		strings.ReplaceAll(acceptanceCommand, "<CHECK>", p.Check),
		checkedCommand,
	}
	var names []string
	for i, v := range s["verify"].([]any) {
		check := v.(object)
		names = append(names, check["id"].(string))
		if check["type"] != "command" || i >= len(want) || check["run"] != want[i] {
			t.Errorf("check = %v", check)
		}
	}
	if !reflect.DeepEqual(names, []string{"candidate", "changes", "acceptance", "checked"}) {
		t.Errorf("checks = %v", names)
	}
}

func TestTemplateQuotesHostileCheck(t *testing.T) {
	p := params()
	p.Check = "true\u0085false"
	if _, err := Implement(p); err == nil {
		t.Error("accepted NEL in check")
	}
	p.Check = "echo 'hello'\n{{ .Coder }}: [evil]\n---\nnew: document"
	s := stage(t, Implement, p)
	checks := s["verify"].([]any)
	run := checks[2].(object)["run"].(string)
	if len(checks) != 4 || !strings.Contains(run, "bash -c 'echo '\\''hello'\\''\n{{ .Coder }}: [evil]\n---\nnew: document'\ngit diff") {
		t.Fatalf("acceptance = %q", run)
	}
}

func TestNoScreenshotInstructions(t *testing.T) {
	for _, fn := range []func(Params) (object, error){Implement, Review} {
		s := stage(t, fn, params())
		b, err := json.Marshal(s)
		if err != nil || strings.Contains(strings.ToLower(string(b)), "screenshot") || strings.Contains(string(b), "the publisher") {
			t.Fatalf("unexpected instructions: %s, %v", b, err)
		}
	}
}

func TestReviewVerdictEnum(t *testing.T) {
	s := stage(t, Review, params())
	schema := s["io"].(object)["output"].(object)["schema"].(object)
	verdict := schema["properties"].(object)["verdict"].(object)
	if !reflect.DeepEqual(verdict["enum"], []any{"approve", "changes_requested", "needs_scope"}) || !reflect.DeepEqual(schema["required"], []any{"verdict"}) {
		t.Errorf("schema = %v", schema)
	}
	if s["on_verify_fail"] != nil || s["gate_kinds"] != nil || !strings.Contains(s["system_prompt"].(string), "pr-summary.md") || s["model"] != params().Reviewer {
		t.Errorf("review stage = %v", s)
	}
}

func TestDigestPinsBudget(t *testing.T) {
	p := params()
	a, err := Digest(p)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxAttempts++
	b, err := Digest(p)
	if err != nil || a == b {
		t.Fatalf("pipeline digests = %q, %q, %v", a, b, err)
	}
}

func TestDigestRequiresIndependentModels(t *testing.T) {
	for _, name := range []string{"PROVIDER/CODER", "reviewer", "/reviewer", "provider/"} {
		p := params()
		p.Reviewer = name
		if _, err := Digest(p); err == nil {
			t.Errorf("accepted reviewer %q", name)
		}
	}
}

func TestPipelineInterpolation(t *testing.T) {
	for _, s := range []string{"\r", "\x00", "\x7f", "\u009f", "\xff"} {
		p := params()
		p.Check = "true" + s + "false"
		if _, err := Implement(p); err == nil {
			t.Errorf("accepted check %q", p.Check)
		}
	}
	for _, s := range []string{"\t", "\n", "\u2028", "\u2029"} {
		p := params()
		p.Check = "true" + s + "false"
		if body, err := Implement(p); err == nil {
			run := body["stages"].([]any)[0].(object)["verify"].([]any)[2].(object)["run"].(string)
			if !strings.Contains(run, "bash -c '"+p.Check+"'\n") {
				t.Errorf("check %q changed in %q", p.Check, run)
			}
		} else if s == "\t" || s == "\n" {
			t.Errorf("check %q: %v", p.Check, err)
		}
	}
	for _, s := range []string{" ", "\t", "\n", "\x00", "\x7f", "\u0085", "\u00a0", "\u2028", "\u2029", "\xff"} {
		p := params()
		p.Coder += s + "x"
		if _, err := Implement(p); err == nil {
			t.Errorf("accepted coder %q", p.Coder)
		}
		p = params()
		p.Reviewer += s + "x"
		if _, err := Review(p); err == nil {
			t.Errorf("accepted reviewer %q", p.Reviewer)
		}
		p = params()
		p.BaseSHA = p.BaseSHA[:39] + s
		if _, err := Implement(p); err == nil {
			t.Errorf("accepted SHA %q", p.BaseSHA)
		}
	}
}

func TestReplayReviewUsesApprovedChecks(t *testing.T) {
	p := params()
	p.Check = "printf '%s' ok\ntrue"
	r := stage(t, ReplayReview, p)
	checks := r["verify"].([]any)
	if len(checks) != 3 || checks[1].(object)["id"] != "decision" || !strings.Contains(checks[1].(object)["run"].(string), "completion-candidate-envelope.json") || !reflect.DeepEqual(checks[2], stage(t, Implement, p)["verify"].([]any)[2]) {
		t.Fatal(checks)
	}
	r["verify"] = checks[:1]
	if !reflect.DeepEqual(r, stage(t, Review, p)) {
		t.Fatal("replay changed the independent review")
	}
}

func TestPRReviewStageTimeout(t *testing.T) {
	body, err := PRReview("")
	if err != nil {
		t.Fatal(err)
	}
	if got := body["stages"].([]any)[0].(map[string]any)["timeout_ms"]; got != 1800000 {
		t.Fatal(got)
	}
}

func TestCandidatePreservesTitle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+role+"_NAME", "snow[bot]")
		t.Setenv("GIT_"+role+"_EMAIL", "123+snow[bot]@users.noreply.github.com")
	}
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return string(out)
	}
	run("git", "init", "-q")
	run("git", "commit", "--allow-empty", "-qm", "base")
	p := params()
	p.BaseSHA = strings.TrimSpace(run("git", "rev-parse", "HEAD"))
	p.Title = "fix(cli): don't expand \"$HOME\" $(exit 1) \\ `pwd`; echo café"
	if err := os.WriteFile(filepath.Join(dir, "change"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	check := stage(t, Implement, p)["verify"].([]any)[0].(object)
	run("bash", "-c", check["run"].(string))
	_, message, ok := strings.Cut(run("git", "cat-file", "commit", "HEAD"), "\n\n")
	if !ok || message != p.Title+"\n" {
		t.Fatalf("candidate message = %q", message)
	}
}
