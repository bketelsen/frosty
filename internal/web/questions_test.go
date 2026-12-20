package web

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func questionDashboard(t *testing.T, kind string) (dashboard, *fakehost.Host) {
	t.Helper()
	d, h, _ := questionWithClient(t, kind)
	return d, h
}

func questionWithClient(t *testing.T, kind string) (dashboard, *fakehost.Host, *stageflow.Client) {
	t.Helper()
	ctx := t.Context()
	f := prtest.NewWithStatus(t, "frostyard", false, "running")
	root := t.TempDir()
	url, host := fakehost.New(t, root, nil)
	sf := stageflow.New(url, "", nil, nil)
	t.Cleanup(sf.Close)
	q := store.Question{TaskID: f.PR.TaskID, RunID: "run-1", StageID: "implement", PromptID: "p1", Kind: kind, Message: "<script>ask()</script>"}
	if kind == "multi_question" {
		q.SubQuestions = []store.SubQuestion{{ID: "b", Kind: "confirm", Message: "<confirm>"}, {ID: "a", Kind: "free_text", Message: "<name>"}}
	}
	host.GateNext(map[string]any{"id": q.PromptID, "kind": q.Kind, "message": q.Message, "questions": q.SubQuestions})
	_, err := sf.StartRun(ctx, stageflow.StartRequest{ProjectRoot: root, Checkout: ".", Task: stageflow.Task{ID: "test"}, Pipeline: map[string]any{"id": "test", "stages": []any{map[string]string{"id": "implement"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.SaveStep(ctx, store.Step{TaskID: q.TaskID, Round: 1, Name: q.StageID, Status: "running", RunID: q.RunID}); err != nil {
		t.Fatal(err)
	}
	if err = f.RecordQuestion(ctx, q); err != nil {
		t.Fatal(err)
	}
	return humanDashboardWithScheduler(t, f, &delivery.Scheduler{Runner: &delivery.Runner{SF: sf, Store: f.Store}, Store: f.Store}), host, sf
}

func answerBegin(answer any) map[string]any {
	return map[string]any{"kind": "answer_question", "targets": []string{"1"}, "answer": answer}
}

func TestAnswerQuestionNeedsPasskeyAndBoundAnswer(t *testing.T) {
	d, h := questionDashboard(t, "free_text")
	key := d.register(t)
	in := answerBegin(map[string]string{"kind": "free_text", "text": "  keep this\n"})
	for _, path := range []string{"/work/1/answer_question", "/questions/1/answer", "/answer_gate"} {
		if w := d.post(path, in); w.Code < 400 {
			t.Fatal("unprotected endpoint", path)
		}
	}
	begin := func() prompt { return decodePrompt(t, d.post("/passkey/begin", in)) }
	p := begin()
	page := get(d, "/questions/1").Body.String()
	a11yCheckPage(t, page, "Question 1 for task #1", "")
	if !strings.Contains(get(d, "/").Body.String(), "/questions/1") || strings.Contains(page, "<script>ask") || !strings.Contains(page, "&lt;script&gt;ask") || !strings.Contains(page, p.Summary) || !strings.Contains(page, `data-kind="answer_question"`) {
		t.Fatal("missing or unsafe prompt")
	}
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID}); w.Code != 403 {
		t.Fatal(w.Code)
	}
	p = begin()
	finish := map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false), "answer": map[string]string{"kind": "free_text", "text": "altered"}}
	if w := d.post("/passkey/finish", finish); w.Code < 400 {
		t.Fatal("changed answer accepted")
	}
	delete(finish, "answer")
	if w := d.post("/passkey/finish", finish); w.Code != 403 || len(h.Answers()) != 0 {
		t.Fatal("reusable assertion or unauthorized gate")
	}
	p = begin()
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	want := `{"kind":"free_text","promptId":"p1","text":"  keep this\n"}`
	rows, err := d.st.Approvals(t.Context())
	if err != nil || len(rows) < 3 {
		t.Fatal(rows, err)
	}
	row := rows[len(rows)-1]
	if row.Kind != "answer_question" || row.Binding != fmt.Sprintf("%x", sha256.Sum256([]byte(want))) || row.Targets != `["1"]` || row.Outcome != "done" {
		t.Fatal(row)
	}
	answers := h.Answers()
	if len(answers) != 1 {
		t.Fatal("missing answer")
	}
	body, _ := digest.Canonical(answers[0])
	if string(body) != want {
		t.Fatal("answer changed", string(body))
	}
}

func TestAnswerResumesRun(t *testing.T) {
	for _, kind := range []string{"confirm", "multi_question"} {
		d, h := questionDashboard(t, kind)
		key := d.register(t)
		answer := map[string]any{"kind": kind, "decision": "reject", "text": "no"}
		page := get(d, "/questions/1").Body.String()
		if !strings.Contains(page, "reject") {
			t.Fatal("missing confirmation")
		}
		if kind == "multi_question" {
			if !strings.Contains(page, "&lt;confirm&gt;") || !strings.Contains(page, "&lt;name&gt;") {
				t.Fatal("missing subquestions")
			}
			answer = map[string]any{"kind": kind, "answers": map[string]any{"b": answerConfirm(), "a": map[string]string{"kind": "free_text", "text": "yes"}}}
		}
		p := decodePrompt(t, d.post("/passkey/begin", answerBegin(answer)))
		if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
			t.Fatal(w.Code, w.Body.String())
		}
		answer["promptId"] = "p1"
		want, _ := digest.Canonical(answer)
		if len(h.Answers()) != 1 {
			t.Fatal("missing answer")
		}
		got, _ := digest.Canonical(h.Answers()[0])
		task, _ := d.st.Task(t.Context(), 1)
		q, _ := d.st.Question(t.Context(), 1)
		if task.Status != "running" || q.Status != "answered" || string(got) != string(want) || len(h.Starts()) != 1 {
			t.Fatal(task.Status, q.Status, string(got))
		}
	}
}

func answerConfirm() map[string]string {
	return map[string]string{"kind": "confirm", "decision": "accept"}
}

func TestAnswerTooLarge(t *testing.T) {
	d, h := questionDashboard(t, "free_text")
	d.register(t)
	for _, text := range []string{strings.Repeat("x", 64<<10), strings.Repeat("\n", 32768)} {
		in := answerBegin(map[string]string{"kind": "free_text", "text": text})
		if w := d.post("/passkey/begin", in); w.Code < 400 || !strings.Contains(w.Body.String(), "64 KiB") {
			t.Fatal("oversized answer", w.Code)
		}
	}
	if len(h.Answers()) != 0 {
		t.Fatal("oversized answer sent")
	}
}

func TestWithdrawalInvalidatesAnswerChallenge(t *testing.T) {
	d, h := questionDashboard(t, "confirm")
	key := d.register(t)
	p := decodePrompt(t, d.post("/passkey/begin", answerBegin(answerConfirm())))
	if w := d.post("/work/1/withdraw", nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)})
	if w.Code != 409 || len(h.Answers()) != 0 {
		t.Fatal("withdrawn gate was answered")
	}
	rows, err := d.st.Approvals(t.Context())
	want, _ := digest.Of(map[string]string{"kind": "confirm", "decision": "accept", "promptId": "p1"})
	if err != nil || len(rows) == 0 || rows[len(rows)-1].Binding != want {
		t.Fatal("stale action lost its binding")
	}
}

func TestAnswerLostReplyReconciles(t *testing.T) {
	d, h := questionDashboard(t, "confirm")
	key := d.register(t)
	p := decodePrompt(t, d.post("/passkey/begin", answerBegin(answerConfirm())))
	h.LoseNextAnswerReply()
	d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)})
	q, _ := d.st.Question(t.Context(), 1)
	task, _ := d.st.Task(t.Context(), 1)
	if len(h.Answers()) != 1 || q.Status != "answered" || task.Status != "running" {
		t.Fatal(len(h.Answers()), q.Status, task.Status)
	}
}

func TestAnswerAfterDisconnect(t *testing.T) {
	d, h, sf := questionWithClient(t, "confirm")
	api := humanapi.New(d.st, &delivery.Scheduler{Runner: &delivery.Runner{SF: sf}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // The passkey is verified, but the browser has already gone away.
	err := api.AnswerQuestion(ctx, 1, stageflow.Answer{PromptID: "p1", Kind: "confirm", Decision: "accept"}, humanapi.Approver{CredentialID: "key"})
	q, _ := d.st.Question(t.Context(), 1)
	if err != nil || len(h.Answers()) != 1 || q.Status != "answered" {
		t.Fatal(err, len(h.Answers()), q.Status)
	}
}

func TestAnswerAlreadyHandledInInbox(t *testing.T) {
	d, h, sf := questionWithClient(t, "confirm")
	key := d.register(t)
	p := decodePrompt(t, d.post("/passkey/begin", answerBegin(answerConfirm())))
	if err := sf.AnswerGate(t.Context(), "run-1", "implement", stageflow.Answer{PromptID: "p1", Kind: "confirm", Decision: "reject"}); err != nil {
		t.Fatal(err)
	}
	d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)})
	q, _ := d.st.Question(t.Context(), 1)
	task, _ := d.st.Task(t.Context(), 1)
	if len(h.Answers()) != 1 || q.Status != "answered" || task.Status != "running" {
		t.Fatal(len(h.Answers()), q.Status, task.Status)
	}
}
