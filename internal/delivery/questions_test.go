package delivery

import (
	"testing"

	"github.com/bketelsen/frosty/internal/stageflow"
)

func withQuestion(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, 4, successful)
	f.host.GateNext(map[string]any{"id": "prompt-1", "kind": "free_text", "message": "<script>which?</script>"})
	f.run(t, "question")
	return f
}

func TestRunnerRecordsQuestion(t *testing.T) {
	f := withQuestion(t)
	ctx := t.Context()
	rows, err := f.Store.Questions(ctx, f.task.ID)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	q := rows[0]
	if q.RunID != "run-1" || q.StageID != "implement" || q.PromptID != "prompt-1" || q.Kind != "free_text" || q.Message != "<script>which?</script>" || q.Status != "open" {
		t.Fatal(q)
	}
	f.run(t, "question")
	if err = f.SF.AnswerGate(ctx, q.RunID, q.StageID, stageflow.Answer{PromptID: q.PromptID, Kind: q.Kind, Text: "existing API"}); err != nil {
		t.Fatal(err)
	}
	if err = f.Store.CompleteQuestion(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	task := f.run(t, "reviewed")
	if task.AttemptsUsed != 1 || len(f.host.Starts()) != 2 {
		t.Fatal("started another implementation")
	}
}

func TestWithdrawWithOpenQuestion(t *testing.T) {
	f := withQuestion(t)
	ctx := t.Context()
	if err := f.Store.WithdrawTask(ctx, f.task.ID); err != nil {
		t.Fatal(err)
	}
	f.schedule(t)
	waitFor(t, func() bool { return f.host.CancelReason("run-1") != "" })
	rows, err := f.Store.Questions(ctx, f.task.ID)
	if err != nil || len(rows) != 1 || rows[0].Status != "withdrawn" {
		t.Fatal(rows, err)
	}
	if f.Store.CompleteQuestion(ctx, rows[0].ID) == nil {
		t.Fatal("resumed withdrawn task")
	}
}

func TestQuestionResumesPRCorrection(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx := t.Context()
	requireOK(t, f.Store.SendBack(ctx, f.pr.TaskID, f.pr.HeadSHA, "fix the parser"))
	f.host.GateNext(map[string]any{"id": "p2", "kind": "multi_question", "questions": []map[string]string{{"id": "a", "kind": "confirm", "message": "Keep API?"}, {"id": "b", "kind": "free_text", "message": "Which format?"}}})
	f.refresh(t, "question")
	rows, err := f.Store.OpenQuestions(ctx)
	if err != nil || len(rows) != 1 || len(rows[0].SubQuestions) != 2 || rows[0].SubQuestions[1].Message != "Which format?" {
		t.Fatal(rows, err)
	}
	q := rows[0]
	requireOK(t, f.SF.AnswerGate(ctx, q.RunID, q.StageID, stageflow.Answer{PromptID: q.PromptID, Kind: q.Kind, Answers: map[string]stageflow.SubAnswer{"a": {Kind: "confirm", Decision: "accept"}, "b": {Kind: "free_text", Text: "JSON"}}}))
	requireOK(t, f.Store.CompleteQuestion(ctx, q.ID))
	got := f.refresh(t, "ci")
	if got.AttemptsUsed != 2 || len(f.host.Starts()) != 4 {
		t.Fatal("correction was restarted")
	}
}
