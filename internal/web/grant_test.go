package web

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/store"
)

// exhaustedTask approves a batch and stops its task with every attempt used.
func exhaustedTask(t *testing.T, st *store.Store, verdict string) store.Task {
	t.Helper()
	ctx := t.Context()
	b := validBatch(t, st)
	if err := st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	task, ok, err := st.NextQueued(ctx, 10, 10)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	task.Status, task.Verdict, task.AttemptsUsed, task.Round = "budget_exhausted", verdict, task.Budget, 2
	if err := st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	task, err = st.Task(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestGrantAttemptPasskeyFlow(t *testing.T) {
	d := humanDashboard(t, nil)
	k := d.register(t)
	task := exhaustedTask(t, d.st, "changes_requested")
	summary := fmt.Sprintf("Give task %d (work) one more attempt: 4 of 4 used, 5 allowed after this", task.ID)
	for _, page := range []string{"/", fmt.Sprintf("/tasks/%d", task.ID)} {
		body := get(d, page).Body.String()
		if !strings.Contains(body, summary) || !strings.Contains(body, `data-kind="grant_attempt"`) || !strings.Contains(body, `data-binding="`+store.GrantBinding(task)+`"`) {
			t.Fatal(page, "missing the grant decision")
		}
	}
	if w := d.post("/passkey/begin", map[string]any{"kind": humanapi.KindGrantAttempt, "targets": []string{fmt.Sprint(task.ID)}, "binding": "budget_exhausted:1:1/4"}); w.Code != 409 {
		t.Fatal("began a grant for a state the owner didn't see", w.Code)
	}
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": humanapi.KindGrantAttempt, "targets": []string{fmt.Sprint(task.ID)}, "binding": store.GrantBinding(task)}))
	if p.Summary != summary {
		t.Fatal(p.Summary)
	}
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": k.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	got, err := d.st.Task(t.Context(), task.ID)
	if err != nil || got.Status != "queued" || got.Granted != 1 || got.Allowed() != 5 {
		t.Fatal(got, err)
	}
	if body := get(d, fmt.Sprintf("/tasks/%d", task.ID)).Body.String(); strings.Contains(body, `data-kind="grant_attempt"`) {
		t.Fatal("still offered a grant after it was given")
	}
}

func TestGrantNotOfferedAfterReviewerNeedsScope(t *testing.T) {
	d := humanDashboard(t, nil)
	d.register(t)
	task := exhaustedTask(t, d.st, "needs_scope")
	if body := get(d, fmt.Sprintf("/tasks/%d", task.ID)).Body.String(); strings.Contains(body, `data-kind="grant_attempt"`) {
		t.Fatal("offered a grant after the reviewer asked for a new scope")
	}
	if w := d.post("/passkey/begin", map[string]any{"kind": humanapi.KindGrantAttempt, "targets": []string{fmt.Sprint(task.ID)}, "binding": store.GrantBinding(task)}); w.Code != 409 {
		t.Fatal(w.Code)
	}
}

func TestGrantNeedsPasskeys(t *testing.T) {
	st, h := testServer(t)
	task := exhaustedTask(t, st, "changes_requested")
	if body := get(identified(h), fmt.Sprintf("/tasks/%d", task.ID)).Body.String(); strings.Contains(body, `data-kind="grant_attempt"`) {
		t.Fatal("offered a passkey grant without passkeys")
	}
}
