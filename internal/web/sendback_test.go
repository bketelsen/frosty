package web

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func TestSendBackNeedsPasskeyAndBoundText(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", false)
	d := humanDashboard(t, f)
	key := d.register(t)
	const comments = "  Keep the exported name.\nAdd a regression test. "
	input := map[string]any{"kind": "send_back", "targets": []string{"1"}, "binding": prtest.Head, "comments": comments}
	if w := d.post("/work/1/send_back", input); w.Code != 404 {
		t.Fatal("unprotected action available", w.Code)
	}
	begin := func() prompt { return decodePrompt(t, d.post("/passkey/begin", input)) }
	p := begin()
	body := get(d, "/prs/frostyard/sled/42").Body.String()
	if !strings.Contains(body, `data-kind="send_back"`) || !strings.Contains(body, "<textarea") || !strings.Contains(body, p.Summary) || !strings.Contains(p.Summary, "frostyard/sled#42 at aaaaaaa") {
		t.Fatal("missing send-back form or summary", p.Summary)
	}
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "comments": comments}); w.Code != 403 {
		t.Fatal("missing assertion accepted", w.Code)
	}
	p = begin()
	finish := map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false), "comments": "Different instructions"}
	if w := d.post("/passkey/finish", finish); w.Code < 400 {
		t.Fatal("changed comments accepted", w.Code)
	}
	delete(finish, "comments")
	if w := d.post("/passkey/finish", finish); w.Code != 403 {
		t.Fatal("tampered challenge reusable", w.Code)
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil || task.Status != "your_review" || task.Feedback != "" {
		t.Fatal("unauthorized correction", task.Status, err)
	}
	p = begin()
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	task, err = f.Task(ctx, f.PR.TaskID)
	if err != nil || task.Status != "updating" || task.Feedback != comments || f.Operations() != "" {
		t.Fatal("wrong correction", task.Status, task.Feedback, err)
	}
	if body := get(d, "/").Body.String(); !strings.Contains(body, "updating") || !strings.Contains(body, "/work/1/stop") {
		t.Fatal("missing update or stop action on dashboard")
	}
	rows, err := f.Approvals(ctx)
	if err != nil || len(rows) != 5 {
		t.Fatal("missing audit", rows, err)
	}
	want := fmt.Sprintf("%s:%x", prtest.Head, sha256.Sum256([]byte(comments)))
	for _, i := range []int{1, 2, 4} {
		row := rows[i]
		if row.Kind != "send_back" || row.Targets != `["1"]` || row.Binding != want || (i != 4 && !strings.HasPrefix(row.Outcome, "refused:")) {
			t.Error("incorrect binding or refusal", row)
		}
	}
	if rows[4].Outcome != "done" || rows[4].CredentialID == "" {
		t.Fatal("missing authorization", rows[4])
	}
}

func TestSendBackRechecksHeadAndRejectsInvalidComments(t *testing.T) {
	f := prtest.NewWithStatus(t, "frostyard", false, "ci_failed")
	f.PR.CIState = "failed"
	if err := f.SavePR(t.Context(), f.PR); err != nil {
		t.Fatal(err)
	}
	d := humanDashboard(t, f)
	key := d.register(t)
	body := get(d, "/prs/frostyard/sled/42").Body.String()
	if !strings.Contains(body, `data-kind="send_back"`) || strings.Contains(body, `data-kind="approve_merge"`) {
		t.Fatal("wrong actions for CI failure")
	}
	begin := func(text string) map[string]any {
		return map[string]any{"kind": "send_back", "targets": []string{"1"}, "binding": prtest.Head, "comments": text}
	}
	for _, text := range []string{" \n\t", "ghp_" + strings.Repeat("x", 30), "Bearer exampleabcdef"} {
		if w := d.post("/passkey/begin", begin(text)); w.Code < 400 || strings.Contains(w.Body.String(), text) {
			t.Fatal("invalid text accepted or echoed", w.Code)
		}
	}
	p := decodePrompt(t, d.post("/passkey/begin", begin("Fix CI")))
	f.Mu.Lock()
	f.Head = prtest.Moved
	f.Mu.Unlock()
	w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)})
	if w.Code != 409 || w.Header().Get("Frosty-Head-Changed") != "true" || f.Operations() != "" {
		t.Fatal("stale send-back", w.Code)
	}
}

func TestUpdatedPRReloadsAndRefusesOldMerge(t *testing.T) {
	f := prtest.NewWithStatus(t, "frostyard", true, "approved")
	f.Review = fmt.Sprintf(`{"user":{"login":"bketelsen"},"state":"APPROVED","commit_id":%q}`, prtest.Head)
	d := humanDashboard(t, f)
	key := d.register(t)
	const path = "/prs/frostyard/sled/42"
	if body := get(d, path).Body.String(); !strings.Contains(body, "APPROVED") || !strings.Contains(body, `data-kind="approve_merge"`) {
		t.Fatal("missing original approval")
	}
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "approve_merge", "targets": []string{"1"}, "binding": prtest.Head}))
	stream, cancel := openStreamAt(t, d, "/live"+path+"?head="+prtest.Head)
	defer cancel()
	readPatch(t, stream)
	ctx := t.Context()
	replay := store.Replay{Kind: "needs_verification", Old: prtest.Head, Base: strings.Repeat("d", 40), Commit: prtest.Moved}
	if err := f.BeginUpdate(ctx, f.PR.TaskID, replay); err != nil {
		t.Fatal(err)
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	task.Candidate = replay.Commit
	if err := f.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	f.Mu.Lock()
	f.Head, f.Review, f.Patch = prtest.Moved, "", "+new change"
	f.Base = replay.Base
	f.Mu.Unlock()
	f.PR.HeadSHA = replay.Commit
	if err := f.CompleteUpdate(ctx, f.PR, replay.Old); err != nil {
		t.Fatal(err)
	}
	if frame := readPatch(t, stream); !strings.Contains(frame, path+"?changed=1") {
		t.Fatal("stale page did not redirect", frame)
	}
	w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)})
	if w.Code != 409 || w.Header().Get("Frosty-Head-Changed") != "true" || f.Operations() != "" {
		t.Fatal("stale merge", w.Code)
	}
	w = get(d, path+"?changed=1")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "New commits") || !strings.Contains(body, "?head="+prtest.Moved) || !strings.Contains(body, "new change") || strings.Contains(body, "APPROVED") || strings.Contains(body, "approve_merge") {
		t.Fatal("wrong refreshed PR", w.Code, body)
	}
}

func TestWithdrawDuringUpdatePublish(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	d := humanDashboard(t, f)
	ctx := t.Context()
	if err := f.SendBack(ctx, f.PR.TaskID, prtest.Head, "fix"); err != nil {
		t.Fatal(err)
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	task.Step = "publish"
	if err := f.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	const msg = "the PR is being updated; try again in a moment"
	if w := d.post("/work/1/stop", nil); w.Code != 409 || strings.TrimSpace(w.Body.String()) != msg {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := f.WithdrawTask(ctx, task.ID); err == nil || err.Error() != msg {
		t.Fatal(err)
	}
	if body := get(d, "/").Body.String(); !strings.Contains(body, msg) {
		t.Fatal("missing publish notice")
	}
	task, err = f.Task(ctx, task.ID)
	if err != nil || task.Status != "updating" {
		t.Fatal(task.Status, err)
	}
}
