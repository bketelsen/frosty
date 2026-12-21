package web

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// A queued task offers Run next, which moves it to the front (ADR-0023).
func TestRunNextMovesQueuedTaskToFront(t *testing.T) {
	st, h := testServer(t)
	ctx := t.Context()
	b := batchFixture(t, st)
	if err := st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	_, tasks, err := st.Batch(ctx, b.ID)
	if err != nil || len(tasks) == 0 {
		t.Fatal(err)
	}
	id := tasks[0].ID
	click := fmt.Sprintf(`data-action="/work/%d/prioritize"`, id)
	if body := get(identified(h), "/").Body.String(); !strings.Contains(body, click) {
		t.Fatal("a queued task should offer Run next")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", fmt.Sprintf("/work/%d/prioritize", id), nil)
	r.Header.Set("Datastar-Request", "true")
	identified(h).ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	task, err := st.Task(ctx, id)
	if err != nil || task.Priority != 1 {
		t.Fatal(task.Priority, err)
	}
	if body := get(identified(h), "/").Body.String(); strings.Contains(body, click) {
		t.Fatal("a prioritized task should not offer Run next again")
	}
	w = httptest.NewRecorder()
	identified(h).ServeHTTP(w, r.Clone(ctx))
	if w.Code != 409 {
		t.Fatal("prioritizing twice should conflict", w.Code)
	}
}
