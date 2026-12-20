package web

import (
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/ci"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func reviewedDashboard(t *testing.T) (dashboard, *prtest.Fixture) {
	t.Helper()
	f := prtest.NewExternal(t, "frostyard", true)
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	if _, err := f.AddReview(t.Context(), "approve", prtest.Head); err != nil {
		t.Fatal(err)
	}
	return humanDashboard(t, f), f
}

func TestAdvisoryReviewPageOffersApproveAndMerge(t *testing.T) {
	d, f := reviewedDashboard(t)
	key := d.register(t)
	body := get(d, "/pr-reviews/1").Body.String()
	for _, want := range []string{"Actions apply only to head", "Approve as bketelsen 🔑", "Approve and merge 🔑", `data-kind="approve_reviewed_merge"`, `data-target="1"`} {
		if !strings.Contains(body, want) {
			t.Fatal("missing", want)
		}
	}
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_reviewed_merge", "targets": []string{"1"}, "binding": prtest.Head}))
	if !strings.Contains(p.Summary, "Approve and merge frostyard/sled#43") {
		t.Fatal(p.Summary)
	}
	w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)})
	if w.Code != 204 || f.Operations() != "approve,ready" {
		t.Fatal(w.Code, w.Body.String(), f.Operations())
	}
	pr, ok, err := f.PRByNumber(t.Context(), f.PR.Repo, f.PR.Number)
	if err != nil || !ok {
		t.Fatal(err)
	}
	f.PR.TaskID = pr.TaskID
	m, ok, err := f.MergeWait(t.Context(), pr.TaskID)
	if err != nil || !ok {
		t.Fatal("no merge wait", err)
	}
	watcher := &ci.Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Now: func() time.Time { return m.StartedAt.Add(time.Minute) }}
	if _, err = watcher.Check(t.Context(), pr.TaskID); err != nil || f.Operations() != "approve,ready,merge" {
		t.Fatal(f.Operations(), err)
	}
}

func TestAdvisoryReviewPageOffersNoMergeForWorkflowChange(t *testing.T) {
	d, f := reviewedDashboard(t)
	d.register(t)
	f.Mu.Lock()
	f.Changed = []string{".github/workflows/ci.yml"}
	f.Mu.Unlock()
	body := get(d, "/pr-reviews/1").Body.String()
	if !strings.Contains(body, `data-kind="approve_reviewed_pr"`) || strings.Contains(body, "Approve and merge") || strings.Contains(body, "approve_reviewed_merge") || !strings.Contains(body, "Merge it on GitHub") {
		t.Fatal("workflow change must offer Approve only, with the reason")
	}
	// A hand-made request is refused too.
	w := d.post("/passkey/begin", map[string]any{"kind": "approve_reviewed_merge", "targets": []string{"1"}, "binding": prtest.Head})
	if w.Code != 409 || f.Operations() != "" {
		t.Fatal(w.Code)
	}
}

func TestAdvisoryReviewPageOffersNothingUnlessApproved(t *testing.T) {
	f := prtest.NewExternal(t, "frostyard", true)
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	if _, err := f.AddReview(t.Context(), "changes_requested", prtest.Head); err != nil {
		t.Fatal(err)
	}
	d := humanDashboard(t, f)
	d.register(t)
	if body := get(d, "/pr-reviews/1").Body.String(); strings.Contains(body, "actionbar") || strings.Contains(body, "approve_reviewed") {
		t.Fatal("offered actions without an approving review")
	}
}

func TestAdvisoryReviewPageOffersNothingForNewHead(t *testing.T) {
	d, f := reviewedDashboard(t)
	d.register(t)
	f.Mu.Lock()
	f.Head = prtest.Moved
	f.Mu.Unlock()
	if body := get(d, "/pr-reviews/1").Body.String(); strings.Contains(body, "approve_reviewed") {
		t.Fatal("offered actions for a head no review approved")
	}
}

// Once an external PR is tracked its regular page offers no action: only the
// advisory review applies the review and workflow-file checks.
func TestRegularPRPageOffersNoActionForTrackedExternalPR(t *testing.T) {
	d, f := reviewedDashboard(t)
	key := d.register(t)
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_reviewed_pr", "targets": []string{"1"}, "binding": prtest.Head}))
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	body := get(d, "/prs/"+f.PR.Repo+"/43").Body.String()
	if strings.Contains(body, "Approve and merge") || strings.Contains(body, `data-kind="approve_merge"`) {
		t.Fatal("regular page offers a merge for an external PR")
	}
	if w := d.post("/passkey/begin", map[string]any{"kind": "approve_merge", "targets": []string{"1"}, "binding": prtest.Head}); w.Code == 200 {
		t.Fatal("regular path began a merge for an external PR")
	}
}
