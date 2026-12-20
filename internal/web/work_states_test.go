package web

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/store"
)

func workTaskIn(t *testing.T, st *store.Store, status, step string, attempts int) store.Task {
	t.Helper()
	task := running(t, st)
	task.Status, task.Step, task.AttemptsUsed = status, step, attempts
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func hrefs(n *html.Node) []string {
	var out []string
	walk(n, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			out = append(out, attr(n, "href"))
		}
	})
	return out
}

func segmentLabels(n *html.Node) []string {
	var out []string
	walk(n, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "div" && slices.Contains(strings.Fields(attr(n, "class")), "step") {
			out = append(out, strings.TrimSpace(textOf(n))+":"+strings.TrimSpace(strings.TrimPrefix(attr(n, "class"), "step")))
		}
	})
	return out
}

func TestApprovedTaskWaitsInNeedsYou(t *testing.T) {
	st, h := testServer(t)
	task := workTaskIn(t, st, "approved", "ci", 1)
	if err := st.SavePR(t.Context(), store.PR{TaskID: task.ID, Repo: "a/b", Number: 7, URL: "https://github.invalid/a/b/pull/7", HeadSHA: "abc1234", State: "open", CIState: "passed"}); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/").Body.String()
	needs, run := section(t, body, "needs-you"), section(t, body, "running")
	found := false
	for _, href := range hrefs(needs) {
		found = found || href == "/prs/a/b/7#merge"
	}
	if !found || !strings.Contains(textOf(needs), "Merge on the PR page") {
		t.Errorf("no merge link in Needs you: %v", hrefs(needs))
	}
	if strings.Contains(textOf(run), "Hello") {
		t.Error("approved task listed under Running")
	}
}

func TestUpdatingAndMergingSegments(t *testing.T) {
	for _, tc := range []struct {
		status, step string
		attempts     int
		want         []string
		attempt      string
	}{
		{"merging", "ci", 2, []string{"Merging:now"}, "attempt 2 of 4"},
		{"updating", "replay_review", 2, []string{"Replay:done", "Review:now", "Publish:"}, "attempt 2 of 4"},
		{"updating", "publish", 2, []string{"Replay:done", "Review:done", "Publish:now"}, "attempt 2 of 4"},
		{"updating", "implement", 2, []string{"Replay:done", "Review:now", "Publish:"}, "attempt 2 of 4"},
		{"running", "implement", 2, []string{"Implement:now", "Acceptance:", "Review:", "Publish:", "CI:"}, "attempt 2 of 4"},
		{"running", "implement", 0, []string{"Implement:now", "Acceptance:", "Review:", "Publish:", "CI:"}, "no attempt charged yet of 4"},
	} {
		st, h := testServer(t)
		workTaskIn(t, st, tc.status, tc.step, tc.attempts)
		run := section(t, get(identified(h), "/").Body.String(), "running")
		if got := segmentLabels(run); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s/%s segments %v want %v", tc.status, tc.step, got, tc.want)
		}
		if !strings.Contains(textOf(run), tc.attempt) {
			t.Errorf("%s/%s want %q in %q", tc.status, tc.step, tc.attempt, textOf(run))
		}
	}
}

// A replay review that waits for Stageflow capacity must say so, not "Replay".
func TestUpdatingWaitingForCapacityIsNotReplay(t *testing.T) {
	st, h := testServer(t)
	workTaskIn(t, st, "updating", delivery.WaitingForCapacity, 2)
	run := section(t, get(identified(h), "/").Body.String(), "running")
	got := segmentLabels(run)
	if len(got) != 1 || !strings.HasPrefix(got[0], delivery.WaitingForCapacity) || strings.Contains(textOf(run), "Replay") {
		t.Errorf("waiting update row shows %v", got)
	}
}
