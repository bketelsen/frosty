package web

import (
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func TestDashboardRerunNeedsPasskeyOrDismiss(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	d := humanDashboard(t, f)
	d.register(t)
	r := store.Rerun{Repo: f.PR.Repo, RunID: 42, HeadSHA: f.PR.HeadSHA, Attempt: 2, Reason: "<flaky>", RequestedBy: "agent"}
	if _, err := f.RequestRerun(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"kind": "approve_rerun", "targets": []string{"1"}, "binding": r.Binding()}
	p := decodePrompt(t, d.post("/passkey/begin", in))
	body := get(d, "/").Body.String()
	if !strings.Contains(body, p.Summary) || !strings.Contains(body, "&lt;flaky&gt;") || !strings.Contains(body, `data-kind="approve_rerun"`) {
		t.Fatal("missing rerun")
	}
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID}); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := d.post("/reruns/1/dismiss", nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w := d.post("/passkey/begin", in); w.Code != 409 {
		t.Fatal("dismissed rerun available")
	}
}
