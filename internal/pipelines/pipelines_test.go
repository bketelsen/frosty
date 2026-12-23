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

// Approved plans keep their pipelines (ADR-0021). Version 0 must render
// exactly as it did before versioning, or every approved task's stored plan
// would stop matching its digest.
func TestVersionZeroIsFrozen(t *testing.T) {
	p := Params{Coder: "anthropic/c", Reviewer: "openai/r", Check: "make verify", BaseSHA: "0123456789abcdef0123456789abcdef01234567", Title: "feat: x", MaxAttempts: 3}
	d, err := Digest(p)
	if err != nil || d != "16d021a504a997cb8eba10684e538d99e73ceed920210289e7e553518c3c3c29" {
		t.Fatal("version 0 delivery pipelines changed:", d, err)
	}
	r, err := ReplayDigest(p)
	if err != nil || r != "db2df7b5b67607c2982c971ea09473318fea5c0faa2c00ace999e3031cd8f717" {
		t.Fatal("version 0 replay pipelines changed:", r, err)
	}
	p.Version = 1
	if d1, err := Digest(p); err != nil || d1 == d {
		t.Fatal("version 1 should have its own digest", err)
	}
	p.Version = Current + 1
	if _, err := Digest(p); err == nil {
		t.Fatal("rendered an unknown pipelines version")
	}
}

func TestVersionOneReviewConverges(t *testing.T) {
	p := params()
	p.Version = 1
	prompt := func(s object) string { return s["system_prompt"].(string) }
	review := stage(t, Review, p)
	for _, phrase := range []string{"previous_findings", "previous_candidate", "final_round", "A blocking finding is one of", "Follow-ups", "corrections-record", "already ran the approved check"} {
		if !strings.Contains(prompt(review), phrase) {
			t.Error("version 1 review prompt lacks", phrase)
		}
	}
	if strings.Contains(prompt(review), "update-pr") {
		t.Error("the delivery review should not carry update instructions")
	}
	p.UpdatePR = true
	if !strings.Contains(prompt(stage(t, Review, p)), "Judge what the update changed") {
		t.Error("an update review should judge the update")
	}
	replay := stage(t, ReplayReview, p)
	for _, phrase := range []string{"Judge the replay, not the change", "same_patch", "Never re-judge code that was approved"} {
		if !strings.Contains(prompt(replay), phrase) {
			t.Error("version 1 replay prompt lacks", phrase)
		}
	}
	checks := replay["verify"].([]any)
	if len(checks) != 3 || checks[0].(object)["run"] != checkedCommand || checks[1].(object)["id"] != "decision" || !reflect.DeepEqual(checks[2], stage(t, Implement, p)["verify"].([]any)[2]) {
		t.Fatal("version 1 replay review must keep the approved checks", checks)
	}
	implement := stage(t, Implement, p)
	if !strings.Contains(prompt(implement), "add no corrections record") {
		t.Error("version 1 implement prompt lacks the internal-round exemption")
	}
	p.Version = 0
	if !reflect.DeepEqual(implement["verify"], stage(t, Implement, p)["verify"]) || !reflect.DeepEqual(implement["on_verify_fail"], stage(t, Implement, p)["on_verify_fail"]) {
		t.Fatal("version 1 implement must keep the approved checks and repair limit")
	}
}

// Version 1 plans may be approved before version 2 deploys; their pipelines
// must not change either.
func TestVersionOneIsFrozen(t *testing.T) {
	p := Params{Coder: "anthropic/c", Reviewer: "openai/r", Check: "make verify", BaseSHA: "0123456789abcdef0123456789abcdef01234567", Title: "feat: x", MaxAttempts: 3, Version: 1}
	if d, err := Digest(p); err != nil || d != "9379eca6be264c321140c0ba704922023425c7066e79d728beabb67d2d30bd5b" {
		t.Fatal("version 1 delivery pipelines changed:", d, err)
	}
	if r, err := ReplayDigest(p); err != nil || r != "81916bcdc40b9a4372ca01ec94156bfd170e4c0ddca2ac4a61a83d3b8bb718f1" {
		t.Fatal("version 1 replay pipelines changed:", r, err)
	}
}

func TestVersionTwoBoundsTheAcceptanceCheck(t *testing.T) {
	p := params()
	p.Version = 2
	acceptance := func(fn func(Params) (object, error), i int) object {
		return stage(t, fn, p)["verify"].([]any)[i].(object)
	}
	for _, check := range []object{acceptance(Implement, 2), acceptance(ReplayReview, 2)} {
		if check["id"] != "acceptance" || check["timeout_ms"] != 1200000 {
			t.Fatal("the version 2 acceptance check should time out after 20 minutes", check)
		}
	}
	p.Version = 1
	if _, ok := acceptance(Implement, 2)["timeout_ms"]; ok {
		t.Fatal("version 1 must keep its check without a timeout")
	}
}

// Version 2 plans are approved and in flight; their pipelines must not change.
func TestVersionTwoIsFrozen(t *testing.T) {
	p := Params{Coder: "anthropic/c", Reviewer: "openai/r", Check: "make verify", BaseSHA: "0123456789abcdef0123456789abcdef01234567", Title: "feat: x", MaxAttempts: 3, Version: 2}
	if d, err := Digest(p); err != nil || d != "a17d00d0ca7b2e56aa87f0bbdff269609a6967a90f96f9c337b5f960a6876885" {
		t.Fatal("version 2 delivery pipelines changed:", d, err)
	}
	if r, err := ReplayDigest(p); err != nil || r != "b5169ba1e99f660bb9bf8fec54611c6d636aa1f5a07f908a130df86f3c70356a" {
		t.Fatal("version 2 replay pipelines changed:", r, err)
	}
}

// Version 3 bounds each agent attempt, so a hung command or an unanswered
// question can't hold a task forever (ADR-0025).
func TestVersionThreeBoundsAgentStages(t *testing.T) {
	p := params()
	p.Version = 3
	for name, want := range map[string]int{"implement": 2700000, "review": 1200000, "replay": 1200000} {
		fn := map[string]func(Params) (object, error){"implement": Implement, "review": Review, "replay": ReplayReview}[name]
		q := p
		q.UpdatePR = name == "replay"
		if got := stage(t, fn, q)["timeout_ms"]; got != want {
			t.Errorf("version 3 %s stage timeout_ms = %v, want %d", name, got, want)
		}
	}
	if check := stage(t, Implement, p)["verify"].([]any)[2].(object); check["id"] != "acceptance" || check["timeout_ms"] != 1200000 {
		t.Fatal("version 3 must keep the 20-minute acceptance limit", check)
	}
	p.Version = 2
	for _, fn := range []func(Params) (object, error){Implement, Review, ReplayReview} {
		if _, ok := stage(t, fn, p)["timeout_ms"]; ok {
			t.Fatal("version 2 stages must keep running without a stage timeout")
		}
	}
	if Current < 3 {
		t.Fatal("new plans should keep the version 3 limits")
	}
}

// Version 4 changes only what the updater does with a same-patch replay
// (ADR-0026); it renders exactly the version 3 pipelines.
func TestVersionFourRendersVersionThree(t *testing.T) {
	if Current < 4 {
		t.Fatal("new plans should use at least version 4")
	}
	p := Params{Coder: "one/coder", Reviewer: "two/reviewer", Check: "make verify", BaseSHA: strings.Repeat("a", 40), Title: "feat: x", MaxAttempts: 2, Version: 3}
	for _, fn := range []func(Params) (map[string]any, error){Implement, Review, ReplayReview} {
		three, err := fn(p)
		if err != nil {
			t.Fatal(err)
		}
		four := p
		four.Version = 4
		got, err := fn(four)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(three, got) {
			t.Fatal("version 4 should render the version 3 pipelines", got)
		}
	}
}

// Version 5 adds the delegated_feedback rules (ADR-0032) to the implement and
// review prompts and changes nothing else; earlier versions never mention it.
func TestVersionFiveNamesDelegatedFeedbackAsUntrusted(t *testing.T) {
	if Current != 5 {
		t.Fatal("new plans should use version 5")
	}
	p := Params{Coder: "one/coder", Reviewer: "two/reviewer", Check: "make verify", BaseSHA: strings.Repeat("a", 40), Title: "feat: x", MaxAttempts: 2, UpdatePR: true, Version: 4}
	for name, fn := range map[string]func(Params) (map[string]any, error){"implement": Implement, "review": Review} {
		old, err := fn(p)
		if err != nil {
			t.Fatal(err)
		}
		p.Version = 5
		cur, err := fn(p)
		p.Version = 4
		if err != nil {
			t.Fatal(err)
		}
		oldJSON, _ := json.Marshal(old)
		curJSON, _ := json.Marshal(cur)
		if strings.Contains(string(oldJSON), "delegated_feedback") {
			t.Fatalf("%s: version 4 changed", name)
		}
		if !strings.Contains(string(curJSON), "delegated_feedback") || !strings.Contains(string(curJSON), "untrusted") {
			t.Fatalf("%s: version 5 does not treat delegated_feedback as untrusted", name)
		}
	}
}
