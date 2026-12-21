package ci

import (
	"strings"
	"testing"
	"time"
)

func TestCheckShowsRetryOnNonAPIError(t *testing.T) {
	w, pr := watchTask(t, time.Minute)
	w.GitHub = fakeGitHub(t, nil, greenRun, nil, "", "<html>not json")
	done, err := w.Check(t.Context(), pr.TaskID)
	if err == nil || done {
		t.Fatalf("done=%t err=%v", done, err)
	}
	got, ok, serr := w.Store.PRByTask(t.Context(), pr.TaskID)
	if serr != nil || !ok || got.CIState != "pending" || !strings.HasPrefix(got.CISummary, "Retrying CI poll: ") {
		t.Fatalf("PR %+v, err=%v", got, serr)
	}
	if task, _ := w.Store.Task(t.Context(), pr.TaskID); task.Status != "ci" {
		t.Errorf("status %s", task.Status)
	}
	w.GitHub = fakeGitHub(t, []string{"build", "lint"}, greenRun, func() string { return `{"context":"lint","state":"success"}` }, "ahead")
	checkState(t, w, pr.TaskID, "your_review", "passed")
	got, _, _ = w.Store.PRByTask(t.Context(), pr.TaskID)
	if strings.Contains(got.CISummary, "Retrying") {
		t.Errorf("summary not replaced: %q", got.CISummary)
	}
}

func TestCheckShowsCandidateMismatch(t *testing.T) {
	w, pr := watchTask(t, time.Minute)
	// The PR head moves off the published candidate.
	pr.HeadSHA = "9999999999999999999999999999999999999999"
	if err := w.Store.SavePR(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	done, err := w.Check(t.Context(), pr.TaskID)
	if err == nil || done {
		t.Fatalf("done=%t err=%v", done, err)
	}
	got, _, _ := w.Store.PRByTask(t.Context(), pr.TaskID)
	if got.CIState != "pending" || got.CISummary != "Retrying CI poll: ci: PR does not match the published candidate" {
		t.Errorf("summary %q (%s)", got.CISummary, got.CIState)
	}
}

func TestCheckAPIErrorSummaryHasNoBody(t *testing.T) {
	w, pr := watchTask(t, 15*time.Minute)
	w.GitHub = fakeGitHubWithErrors(t, func(path string) int {
		if path == "/repos/o/r/rules/branches/main" {
			return 503
		}
		return 0
	}, nil, greenRun, nil, "")
	start := w.Now()
	for _, at := range []time.Duration{0, 11 * time.Minute} {
		w.Now = func() time.Time { return start.Add(at) }
		w.Check(t.Context(), pr.TaskID)
		got, _, _ := w.Store.PRByTask(t.Context(), pr.TaskID)
		if strings.Contains(got.CISummary, "private") || strings.Contains(got.CISummary, "Retrying CI poll") {
			t.Errorf("at %v: %q", at, got.CISummary)
		}
	}
}
