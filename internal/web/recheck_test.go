package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecheckCIButtonAndAction(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	task.Status, task.Step = "ci_failed", "ci"
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	pr := taskPR(task)
	pr.CIState = "failed"
	if err := st.SavePR(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	h = identified(h)
	row := workRow(t, parse(t, get(h, "/").Body.String()), "1")
	got := strings.Join(actionsIn(row), "|")
	if !strings.Contains(got, "Recheck CI -> /work/1/recheck") || !strings.Contains(got, "Review diff -> /prs/"+pr.Repo+"/42") {
		t.Fatalf("actions %q", got)
	}
	post := func() int {
		req := httptest.NewRequest(http.MethodPost, "/work/1/recheck", nil)
		req.Header.Set("Datastar-Request", "true")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	if c := post(); c != 204 {
		t.Fatal("first", c)
	}
	if c := post(); c != 409 {
		t.Fatal("second", c)
	}
	if task, _ := st.Task(t.Context(), 1); task.Status != "ci" {
		t.Fatal(task.Status)
	}
}
