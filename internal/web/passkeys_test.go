package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/ci"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/passkey"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
	"github.com/bketelsen/frosty/internal/testutil/softauth"
)

type dashboard struct {
	http.Handler
	st   *store.Store
	code string
	api  *humanapi.API
}

func humanDashboard(t *testing.T, f *prtest.Fixture) dashboard {
	return humanDashboardWithScheduler(t, f, nil)
}
func humanDashboardWithScheduler(t *testing.T, f *prtest.Fixture, scheduler *delivery.Scheduler) dashboard {
	ctx := t.Context()
	var st *store.Store
	var err error
	if f == nil {
		st, err = store.Open(ctx, filepath.Join(t.TempDir(), "db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
	} else {
		st = f.Store
	}
	s, err := New(st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	keys, err := passkey.New(st, "dashboard.test", "https://dashboard.test", "owner")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = keys.SetupCode(ctx, &out); err != nil {
		t.Fatal(err)
	}
	h := humanapi.New(st, scheduler)
	if f != nil {
		h.WithGitHub(f.Client, f.Users, "bketelsen")
		s.WithGitHub(GitHubDeps{Client: f.Client, Store: st, Users: f.Users})
	}
	s.WithHuman(h, keys, "bketelsen")
	return dashboard{identified(s.Handler()), st, strings.Fields(out.String())[3], h}
}
func (d dashboard) post(path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", path, bytes.NewReader(b))
	r.Header.Set("Datastar-Request", "true")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	return w
}
func TestPasskeyEndpointsRequireProtect(t *testing.T) {
	d := humanDashboard(t, nil)
	for _, path := range []string{"/passkey/begin", "/passkey/finish", "/settings/passkeys/register/begin", "/settings/passkeys/register/finish", "/batches/1/deny"} {
		for _, cross := range []bool{false, true} {
			r := httptest.NewRequest("POST", path, strings.NewReader("{}"))
			if cross {
				r.Header.Set("Datastar-Request", "true")
				r.Header.Set("Origin", "https://other.test")
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			w := httptest.NewRecorder()
			d.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Errorf("%s cross-site=%t returned %d", path, cross, w.Code)
			}
		}
	}
}

type prompt struct {
	ID      string `json:"challenge_id"`
	Options json.RawMessage
	Summary string
}

func decodePrompt(t *testing.T, w *httptest.ResponseRecorder) prompt {
	t.Helper()
	var p prompt
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.ID == "" || p.Options == nil {
		t.Fatal("invalid challenge", w.Code)
	}
	return p
}
func (d dashboard) register(t *testing.T) *softauth.Key {
	k := softauth.New(t)
	w := d.post("/settings/passkeys/register/begin", map[string]string{"setup_code": d.code})
	if strings.Contains(w.Body.String(), d.code) {
		t.Fatal("setup code echoed")
	}
	p := decodePrompt(t, w)
	w = d.post("/settings/passkeys/register/finish", map[string]any{"challenge_id": p.ID, "label": "<phone>", "assertion": k.Response(t, p.Options, true)})
	if w.Code != 204 {
		t.Fatal("registration", w.Code)
	}
	return k
}
func TestSettingsPasskeysFirstRegistration(t *testing.T) {
	d := humanDashboard(t, nil)
	path := "/settings/passkeys"
	if body := get(d, path).Body.String(); !strings.Contains(body, "Setup code") || strings.Contains(body, d.code) {
		t.Fatal("unsafe or missing setup")
	}
	d.register(t)
	if body := get(d, path).Body.String(); !strings.Contains(body, "&lt;phone&gt;") || strings.Contains(body, "Setup code") || strings.Contains(body, "credential_json") {
		t.Fatal("invalid key list")
	}
	if w := d.post(path+"/register/begin", map[string]string{"setup_code": d.code}); w.Code < 400 {
		t.Fatal("reused setup code")
	}
}
func TestBeginIgnoresClientSummary(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	d.register(t)
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_pr", "targets": []string{"1"}, "binding": prtest.Head, "summary": "Approve harmless batch"}))
	if p.Summary != "Approve frostyard/sled#42 at aaaaaaa as bketelsen" {
		t.Fatal(p.Summary)
	}
	if w := d.post("/passkey/begin", map[string]any{"kind": "approve_pr", "targets": []string{"1"}, "binding": prtest.Moved}); w.Code != 409 {
		t.Fatal(w.Code)
	}
}
func validBatch(t *testing.T, st *store.Store) store.Batch {
	p, err := delivery.BuildPlan(t.Context(), store.Draft{Repo: "a/b", Name: "work", Spec: "go", BaseBranch: "main", Coder: "a/a", Reviewer: "b/b", Check: "true"}, prtest.Head)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := digest.Canonical(p)
	pd, _ := digest.Of(p)
	bd, _ := delivery.BatchDigest([]delivery.Plan{p})
	b, err := st.CreateBatch(t.Context(), bd, []store.Task{{Repo: p.Repo, Name: p.Name, Budget: p.Budget, PlanJSON: string(raw), PlanDigest: pd}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func TestBatchPageApproveFlow(t *testing.T) {
	d := humanDashboard(t, nil)
	k := d.register(t)
	b := validBatch(t, d.st)
	other := validBatch(t, d.st)
	body := get(d, "/batches/1").Body.String()
	if !strings.Contains(body, "Approve 1 task") || !strings.Contains(body, "Deny") {
		t.Fatal("missing decisions")
	}
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_batch", "targets": []string{"1"}, "binding": b.Digest}))
	if !strings.Contains(body, p.Summary) || !strings.Contains(p.Summary, "fingerprint") {
		t.Fatal("mismatched summary")
	}
	finish := map[string]any{"challenge_id": p.ID, "assertion": k.Response(t, p.Options, false), "targets": []string{"2"}, "kind": "approve_merge", "binding": "other"}
	if w := d.post("/passkey/finish", finish); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w := d.post("/passkey/finish", finish); w.Code < 400 {
		t.Fatal("replayed")
	}
	first, _, _ := d.st.Batch(t.Context(), b.ID)
	second, _, _ := d.st.Batch(t.Context(), other.ID)
	if first.Status != "approved" || second.Status != "awaiting_approval" {
		t.Fatal(first, second)
	}
	if w := d.post(fmt.Sprintf("/batches/%d/deny", other.ID), nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
}
func TestPRPageEscapesDiffAndNotes(t *testing.T) {
	d := humanDashboard(t, prtest.New(t, "frostyard", true))
	w := get(d, "/prs/frostyard/sled/42")
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;notes()") || !strings.Contains(body, "&lt;script&gt;diff()") {
		t.Fatal("unsafe or absent PR text", w.Code)
	}
}
func TestPRPageShowsHeadBinding(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.HeadComparison = "behind"
	d := humanDashboard(t, f)
	w := get(d, "/prs/frostyard/sled/42")
	body := w.Body.String()
	for _, want := range []string{"<h1>feat: sled</h1>", "work", "Actions apply only to head", prtest.Head, prtest.Moved, "Approve and merge frostyard/sled#42 at aaaaaaa as bketelsen", "How Frosty got here", "Behind", "Link your GitHub account for frostyard in Settings", "/live/prs/frostyard/sled/42"} {
		if !strings.Contains(body, want) {
			t.Error("missing", want)
		}
	}
	if strings.Index(body, "Frosty review") > strings.Index(body, "ready-check") {
		t.Fatal("wrong check order")
	}
	if !strings.Contains(get(d, "/prs").Body.String(), "/prs/frostyard/sled/42") {
		t.Fatal("PR missing")
	}
}
func TestPRStreamReloadsOnHeadChange(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	w := get(d, "/live/prs/frostyard/sled/42?head="+prtest.Moved)
	if !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(w.Body.String(), "changed=1") {
		t.Fatal("no head redirect")
	}
	if !strings.Contains(get(d, "/prs/frostyard/sled/42?changed=1").Body.String(), "New commits; review the new head") {
		t.Fatal("missing banner")
	}
}

func TestKeyChangesAndFailedAssertionsAudited(t *testing.T) {
	d := humanDashboard(t, nil)
	key := d.register(t)
	add := func() prompt {
		return decodePrompt(t, d.post("/passkey/begin", map[string]string{"kind": "add_passkey"}))
	}
	failed := add()
	key.Flags = 1
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": failed.ID, "assertion": key.Response(t, failed.Options, false)}); w.Code != 403 {
		t.Fatal(w.Code)
	}
	key.Flags = 5
	p := add()
	next := decodePrompt(t, d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}))
	second := softauth.New(t)
	if w := d.post("/settings/passkeys/register/finish", map[string]any{"challenge_id": next.ID, "assertion": second.Response(t, next.Options, true)}); w.Code != 204 {
		t.Fatal(w.Code)
	}
	keys, err := d.st.Passkeys(t.Context())
	if err != nil || len(keys) != 2 {
		t.Fatal("expected two keys")
	}
	p = decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "remove_passkey", "targets": []string{keys[1].ID}}))
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code)
	}
	rows, err := d.st.Approvals(t.Context())
	if err != nil || len(rows) != 4 || rows[0].Kind != "add_passkey" || !strings.HasPrefix(rows[1].Outcome, "refused:") || rows[2].CredentialID != keys[0].ID || rows[3].Kind != "remove_passkey" || rows[3].Node != "workstation" {
		t.Fatal("missing credential audit")
	}
}

func TestPasskeyProtectPrecedesConsumption(t *testing.T) {
	d := humanDashboard(t, nil)
	k := d.register(t)
	b := validBatch(t, d.st)
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_batch", "targets": []string{"1"}, "binding": b.Digest}))
	finish := map[string]any{"challenge_id": p.ID, "assertion": k.Response(t, p.Options, false)}
	data, _ := json.Marshal(finish)
	r := httptest.NewRequest("POST", "/passkey/finish", bytes.NewReader(data))
	r.Header.Set("Datastar-Request", "true")
	r.Header.Set("Origin", "https://cross-site.invalid")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w = d.post("/passkey/finish", finish); w.Code != 204 {
		t.Fatal("cross-site attempt consumed challenge")
	}
}

func TestPRDecisionPatchesPage(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	k := d.register(t)
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_pr", "targets": []string{"1"}, "binding": prtest.Head}))
	data, _ := json.Marshal(map[string]any{"challenge_id": p.ID, "assertion": k.Response(t, p.Options, false), "kind": "approve_merge"})
	r := httptest.NewRequest("POST", "/passkey/finish", bytes.NewReader(data))
	r.Header.Set("Datastar-Request", "true")
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Approved") || !strings.Contains(w.Body.String(), "aaaaaaa") || f.Operations() != "approve" {
		t.Fatal("wrong decision or missing patch", w.Code)
	}
}

func TestPRRequiresNewCIAfterMissedSynchronize(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	d.register(t)
	f.Head = prtest.Moved
	w := d.post("/passkey/begin", map[string]any{"kind": "approve_pr", "targets": []string{"1"}, "binding": prtest.Head})
	if w.Code != 409 || w.Header().Get("Frosty-Head-Changed") != "true" {
		t.Fatal("stale challenge issued")
	}
	fresh := d.post("/passkey/begin", map[string]any{"kind": "approve_pr", "targets": []string{"1"}, "binding": prtest.Moved})
	if fresh.Code != 409 || f.Operations() != "" {
		t.Fatal("issued challenge on unreviewable head", fresh.Code)
	}
}

func TestPRRejectsUnsafeHeadInLiveExpression(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	f.Closed = true
	f.Head = "');alert(1);//"
	w := get(d, "/prs/frostyard/sled/42")
	if w.Code != 502 || strings.Contains(w.Body.String(), "alert(") {
		t.Fatal("unsafe head in live expression", w.Code)
	}
}

func TestPRDiffUsesMergeBaseAndPreservesPatch(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	f.Patch = "+-----BEGIN RSA PRIVATE KEY-----\n+<script>visible()</script>\n+last line"
	w := get(d, "/prs/frostyard/sled/42")
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.Compared {
		t.Error("missing merge base to bound head comparison")
	}
	body := w.Body.String()
	for _, line := range []string{"-----BEGIN RSA PRIVATE KEY-----", "&lt;script&gt;visible()&lt;/script&gt;", "last line"} {
		if !strings.Contains(body, line) {
			t.Error("hidden patch line", line, w.Code)
		}
	}
	if strings.Contains(body, "Diff truncated") || strings.Contains(body, "<script>visible") {
		t.Fatal("altered or unescaped patch")
	}
}

func TestPRDiffOversizeLink(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	f.Patch = strings.Repeat("+", 1<<20+1)
	body := get(d, "/prs/frostyard/sled/42").Body.String()
	if !strings.Contains(body, "Diff truncated") || !strings.Contains(body, "Patch too large; view on GitHub") || !strings.Contains(body, "/files#diff-") {
		t.Fatal("missing per-file link")
	}
}

func TestPRButtonsAndBeginRequirePassedCI(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	d.register(t)
	f.PR.CIState = "pending"
	if err := f.SavePR(t.Context(), f.PR); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/prs/frostyard/sled/42", "/"} {
		w := get(d, path)
		if w.Code != 200 || strings.Contains(w.Body.String(), "Approve and merge") || strings.Contains(w.Body.String(), "#approve") || strings.Contains(w.Body.String(), "approve_pr") {
			t.Error("offered approval", path, w.Code)
		}
	}
	for _, kind := range []string{"approve_pr", "approve_merge"} {
		w := d.post("/passkey/begin", map[string]any{"kind": kind, "targets": []string{"1"}, "binding": prtest.Head})
		if w.Code != 409 {
			t.Error("issued challenge", kind, w.Code)
		}
	}
	rows, err := f.Approvals(t.Context())
	if err != nil || len(rows) != 3 || rows[1].Kind != "approve_pr" || rows[2].Kind != "approve_merge" || !strings.HasPrefix(rows[2].Outcome, "refused: ") {
		t.Fatal(rows, err)
	}
}

func TestMergeWithoutAuthorizationReconcilesOrTimesOut(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprint(closed), func(t *testing.T) {
			ctx := t.Context()
			f := prtest.NewWithStatus(t, "frostyard", true, "merging")
			d := humanDashboard(t, f)
			f.Closed, f.Green, f.Ready = closed, true, true
			pending, err := f.PendingCI(ctx)
			if err != nil || len(pending) != 1 {
				t.Error("merging task missing from scheduler", err)
			}
			task, err := f.Task(ctx, f.PR.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			elapsed := 2 * time.Minute
			w := ci.Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Now: func() time.Time { return task.UpdatedAt.Add(elapsed) }}
			if _, err = w.Check(ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			if closed {
				task, err = f.Task(ctx, task.ID)
				if err != nil || task.Status != "closed" {
					t.Fatal(task.Status, err)
				}
			} else {
				elapsed = 45 * time.Minute
				if _, err = w.Check(ctx, task.ID); err != nil {
					t.Fatal(err)
				}
				body := get(d, "/").Body.String()
				if !strings.Contains(body, "Needs you <span class=\"count\">1") || !strings.Contains(body, "Timed out") || !strings.Contains(body, "CI failed") {
					t.Fatal("missing timeout in Needs you")
				}
			}
			if f.Operations() != "" {
				t.Fatal("no wait authorizes a merge")
			}
		})
	}
}
