package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/ghread"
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

func TestUnknownRerunDismiss(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", false)
	d := humanDashboard(t, f)
	r := store.Rerun{Repo: f.PR.Repo, RunID: 42, HeadSHA: f.PR.HeadSHA, Attempt: 1}
	id, err := f.RequestRerun(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.TransitionRerun(ctx, id, "requested", "unknown"); err != nil {
		t.Fatal(err)
	}
	body := get(d, "/").Body.String()
	if !strings.Contains(body, "GitHub may or may not have rerun this; check the run") || !strings.Contains(body, "/reruns/1/dismiss") || strings.Contains(body, `data-kind="approve_rerun"`) {
		t.Fatal("missing or actionable uncertain rerun")
	}
	if w := d.post("/reruns/1/dismiss", nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if strings.Contains(get(d, "/").Body.String(), "/reruns/1/dismiss") {
		t.Fatal("still visible")
	}
	if _, err = f.RequestRerun(ctx, r); err == nil {
		t.Fatal("dismissal allowed duplicate POST")
	}
}

func TestRerunSummariesIdentifyWorkflow(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	d := humanDashboard(t, f)
	d.register(t)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":42,"head_sha":%q,"run_attempt":1,"status":"completed","conclusion":"failure","name":"Integration tests","event":"pull_request_target"}`, f.PR.HeadSHA)
	}))
	defer gh.Close()
	id, err := delivery.RequestRerun(t.Context(), f.Store, ghread.Anonymous{APIURL: gh.URL}, f.PR.Repo, 42, "flaky", "agent")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := f.Rerun(t.Context(), id)
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_rerun", "targets": []string{"1"}, "binding": r.Binding()}))
	if !strings.Contains(p.Summary, "Integration tests") || !strings.Contains(p.Summary, "pull_request_target") || !strings.Contains(get(d, "/").Body.String(), p.Summary) {
		t.Fatal(p.Summary)
	}
}
