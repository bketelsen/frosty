package mcpserver

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func promptText(t *testing.T, cs *mcp.ClientSession, name string) string {
	t.Helper()
	res, err := cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, m := range res.Messages {
		b.WriteString(m.Content.(*mcp.TextContent).Text)
	}
	return b.String()
}

func TestPromptsListedAndServed(t *testing.T) {
	cs := connect(t)
	list, err := cs.ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range list.Prompts {
		got[p.Name] = true
	}
	if len(got) != 2 || !got["write-draft"] || !got["plan-week"] {
		t.Fatalf("prompts = %v", got)
	}

	draft := promptText(t, cs, "write-draft")
	for _, want := range []string{
		"feat, fix, docs, refactor, perf, test, build, ci, chore or revert",
		"type(scope): description", "72 characters", "imperative", "no trailing period",
		"inside the target repository", "Never point the coder at a file, workflow or behaviour in another repository",
		"Say how parity is reached", "same pinned version", "Forbid a hand-written replacement",
		"rather than hunt for edge cases", "real loader or linter", "repository's rule wins",
		".github/workflows/", "acceptance check command", "leave the approach", "reviewer can run tools the coder doesn't have",
		"Name the mechanism", "Accepted outcomes", "For the reviewer", "highest-ID step", "Give a rule with a fallback", "out of layout tasks",
		"Check every claim about today's code", "identifiers keep today's handling", "Make the path rules agree with the tests",
		"Keep the specs in a batch consistent", "Never build an identifier", "starts from the same base",
		"including mid-flight", "last outcome wins", "Name the encoder", "correct by construction",
	} {
		if !strings.Contains(strings.ToLower(draft), strings.ToLower(want)) {
			t.Errorf("write-draft lacks %q", want)
		}
	}
}

func TestPlanWeekSharesInstructionsSource(t *testing.T) {
	plan := promptText(t, connect(t), "plan-week")
	if !strings.Contains(plan, recommendations) || !strings.Contains(instructions, recommendations) {
		t.Fatal("plan-week and the instructions must both contain the shared recommendations text")
	}
	for _, want := range []string{"start read-only", "what can wait", "Ask about capacity", "not a request to do the work"} {
		if !strings.Contains(plan, want) {
			t.Errorf("plan-week lacks %q", want)
		}
	}
}

func TestInstructionsPointAtWriteDraft(t *testing.T) {
	if !strings.Contains(instructions, "write-draft prompt") {
		t.Fatal("instructions must point at the write-draft prompt")
	}
}
