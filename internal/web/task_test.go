package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func taskPR(task store.Task) store.PR {
	return store.PR{
		TaskID: task.ID, Repo: task.Repo, Number: 42, URL: "https://example.org/a/b/pull/42",
		HeadSHA: "1234567" + strings.Repeat("c", 33), Branch: "frosty/abc", BaseBranch: "main",
		State: "open", Draft: true, CIState: "passed",
	}
}

func TestWorkPageShowsYourReview(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	task.Status, task.Step = "your_review", "ci"
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	pr := taskPR(task)
	pr.CISummary = "CI passed. Required checks from branch protection could not be read (403)"
	if err := st.SavePR(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/").Body.String()
	needs, _, _ := strings.Cut(body, `id="running"`)
	for _, want := range []string{"Your review", "Hello", "a/b", `href="/tasks/1"`, `href="` + pr.URL + `"`, "CI passed on 1234567", "Required checks from branch protection could not be read (403)",
		`class="n">1</div><div class="t">Open PRs`, `class="n">1</div><div class="t">Need you`} {
		if !strings.Contains(needs, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, pr.HeadSHA) || strings.Contains(body, "/work/1/") {
		t.Error("expected a short head and no work actions")
	}
}

func TestTaskPageEscapesModelText(t *testing.T) {
	st, h := testServer(t)
	ctx := t.Context()
	task := running(t, st)
	task.Summary = "<script>review</script>"
	task.PRSummary = "<img src=x onerror=bad()>"
	task.Verdict = "approve"
	if err := st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveStep(ctx, store.Step{TaskID: task.ID, Name: "review", Round: 2, Attempts: 2, Status: "succeeded", Outcome: "<b>outcome</b>"}); err != nil {
		t.Fatal(err)
	}
	pr := taskPR(task)
	if err := st.SavePR(ctx, pr); err != nil {
		t.Fatal(err)
	}
	if get(h, "/tasks/1").Code != 403 {
		t.Error("anonymous task access")
	}
	h = identified(h)
	for _, path := range []string{"/tasks/0", "/tasks/no", "/tasks/999"} {
		if got := get(h, path).Code; got != 404 {
			t.Errorf("GET %s returned %d", path, got)
		}
	}
	w := get(h, "/tasks/1")
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "<script>") || strings.Contains(body, "<img") || strings.Contains(body, "<b>outcome") {
		t.Fatalf("missing or unsafe task page (HTTP %d)", w.Code)
	}
	for _, want := range []string{"Hello", "plan-fingerprint", "abc123", "go test ./...", "a/coder", "b/reviewer",
		"&lt;script&gt;hello", "&lt;script&gt;review", "&lt;img src=x", "pr-summary.md", "approve",
		"2 attempts", "succeeded", "&lt;b&gt;outcome", pr.URL, pr.HeadSHA, "CI passed"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestWorkPagePublishingStates(t *testing.T) {
	for _, tc := range []struct {
		status, step, message string
		want                  []string
	}{
		{"publishing", "publish", "", []string{`class="step now"><i></i>Publish`, ">CI</div>"}},
		{"ci", "ci", "", []string{`class="step done"><i></i>Publish`, `class="step now"><i></i>CI`, "PR #42", "GitHub API error (503)"}},
		{"publish_refused", "publish", "Refused .github/workflows/lint.yml", []string{"Publish refused", ".github/workflows/lint.yml"}},
		{"ci_failed", "ci", "", []string{"CI failed", `href="https://example.org/jobs/3"`, "lint &amp; test", "no URL"}},
		{"error", "ci", "PR head changed outside Frosty", []string{"PR head changed outside Frosty"}},
		{"stale_base", "ci", "Base changed", []string{"Base changed"}},
	} {
		t.Run(tc.status, func(t *testing.T) {
			st, h := testServer(t)
			task := running(t, st)
			task.Status, task.Step, task.Error = tc.status, tc.step, tc.message
			if tc.status == "ci_failed" {
				task.Status = "ci"
			}
			if err := st.UpdateTask(t.Context(), task); err != nil {
				t.Fatal(err)
			}
			if tc.step == "ci" {
				pr := taskPR(task)
				pr.CIState = "pending"
				pr.CISummary = "GitHub API error (503)"
				if err := st.SavePR(t.Context(), pr); err != nil {
					t.Fatal(err)
				}
				if tc.status == "ci_failed" {
					pr.CIState = "failed"
					failures := []store.CheckFailure{{Name: "lint & test", URL: "https://example.org/jobs/3"}, {Name: "no URL"}}
					if err := st.RecordCI(t.Context(), pr, "ci_failed", "Failed", failures); err != nil {
						t.Fatal(err)
					}
				}
			}
			body := get(identified(h), "/").Body.String()
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q", want)
				}
			}
			if strings.Contains(body, "/work/1/stop") || strings.Contains(body, "/work/1/retry") {
				t.Error("unexpected task action")
			}
		})
	}
}

func TestWorkPageCountsMergesByFinishTime(t *testing.T) {
	st, h := testServer(t)
	now := time.Now().UTC()
	for _, end := range []time.Time{now, now.AddDate(0, 0, -7)} {
		task := running(t, st)
		task.Status, task.FinishedAt = "merged", &end
		if err := st.UpdateTask(t.Context(), task); err != nil {
			t.Fatal(err)
		}
	}
	body := get(identified(h), "/").Body.String()
	if !strings.Contains(body, `class="n">1</div><div class="t">Merged this week`) || !strings.Contains(body, ">merged</span>") {
		t.Error("expected two finished tasks, one merged this week")
	}
}

func TestTaskUsageShowsReportedCoverageAndZero(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	_, err := st.SaveStep(t.Context(), store.Step{TaskID: task.ID, Name: "review", Round: 1, Status: "succeeded", RunID: "r1", Usage: []byte(`{"stage_id":"review","cost_usd":0,"breakdown":{"reported_attempts":1,"attempt_count":2,"models":[{"model":"example","input_tokens":23,"output_tokens":1,"cache_read_tokens":11,"cache_write_tokens":7,"cost_usd":0}]}}`)})
	if err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/tasks/1").Body.String()
	for _, want := range []string{"estimated $0.0000", "1 of 2 attempts with model data", "23 input", "11 cache read", "7 cache written"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestReportedStageCostSummary(t *testing.T) {
	for _, tc := range []struct{ name, usage, want string }{
		{"zero", `{"stage_id":"review","cost_usd":0}`, "Reported usage · estimated $0.0000"},
		{"cost only", `{"stage_id":"review","cost_usd":1.5}`, "Reported usage · estimated $1.5000"},
		{"missing stage cost", `{"stage_id":"review","breakdown":{"reported_attempts":1,"attempt_count":1,"models":[{"model":"example","cost_usd":1.5}]}}`, "Reported usage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, h := testServer(t)
			task := running(t, st)
			step, err := st.SaveStep(t.Context(), store.Step{TaskID: task.ID, Name: "review", Round: 1, Status: "succeeded", RunID: "r1", Usage: []byte(tc.usage)})
			if err != nil {
				t.Fatal(err)
			}
			body := get(identified(h), fmt.Sprintf("/tasks/%d", task.ID)).Body.String()
			details := section(t, body, fmt.Sprintf("step-%d-usage", step.ID))
			rows := findAll(details, func(n *html.Node) bool { return n.Data == "summary" })
			if len(rows) != 1 {
				t.Fatalf("got %d summaries", len(rows))
			}
			if got := text(rows[0]); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
