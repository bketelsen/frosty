package web

import (
	"strconv"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func TestRefreshNoteShownByStatus(t *testing.T) {
	st, h := testServer(t)
	ctx := t.Context()
	add := func(name, status, note string) int64 {
		t.Helper()
		b, err := st.CreateBatch(ctx, "fp-"+name, []store.Task{{Repo: "a/b", Name: name, Budget: 3, PlanJSON: "{}"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
			t.Fatal(err)
		}
		task, ok, err := st.NextQueued(ctx, 10, 10)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		task.Status = status
		if err := st.UpdateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if err := st.SetRefreshOutcome(ctx, task.ID, note); err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	for _, tc := range []struct {
		status, note, want string
	}{
		{"updating", "GitHub API error (502)", "Last PR refresh failed: GitHub API error (502)"},
		{"updating", "", ""},
		{"merged", "GitHub API error (502)", ""},
		{"closed", "x", ""},
		{"withdrawn", "x", ""},
		{"denied", "x", ""},
	} {
		id := add("n-"+tc.status+tc.note[:min(len(tc.note), 3)], tc.status, tc.note)
		doc := get(identified(h), "/tasks/"+strconv.FormatInt(id, 10)).Body.String()
		got := ""
		if strings.Contains(doc, "refresh-note") {
			got = strings.TrimSpace(textOf(section(t, doc, "refresh-note")))
		}
		if got != tc.want {
			t.Errorf("%s/%q: note %q, want %q", tc.status, tc.note, got, tc.want)
		}
	}
}
