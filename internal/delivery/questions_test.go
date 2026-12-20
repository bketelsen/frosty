package delivery

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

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

func TestSchedulerReconcilesQuestions(t *testing.T) {
	for _, state := range []string{"answered elsewhere", "cancelled", "gone", "interrupted"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t, 4, blocked)
			f.host.GateNext(map[string]any{"id": "p", "kind": "confirm"})
			f.run(t, "question")
			switch state {
			case "answered elsewhere", "interrupted":
				requireOK(t, f.SF.AnswerGate(ctx, "run-1", "implement", stageflow.Answer{Kind: "confirm", PromptID: "p", Decision: "accept"}))
				if state == "interrupted" {
					f.host.Restart()
				}
			case "cancelled":
				requireOK(t, f.SF.CancelRun(ctx, "run-1", "operator"))
			case "gone":
				f.host.ForgetRun("run-1")
			}
			answers := len(f.host.Answers())
			f.schedule(t)
			waitFor(t, func() bool { task, _ := f.Store.Task(ctx, f.task.ID); return task.Status != "question" })
			task, _ := f.Store.Task(ctx, f.task.ID)
			if state == "answered elsewhere" {
				waitFor(t, func() bool { return f.host.WaitCount() >= 2 })
				if task.Status != "running" || len(f.host.Starts()) != 1 {
					t.Fatal(task.Status)
				}
			} else if task.Status != "error" || !strings.Contains(task.Error, state) {
				t.Fatal(task.Status, task.Error)
			}
			rows, err := f.Store.OpenQuestions(ctx)
			if err != nil || len(rows) != 0 || len(f.host.Answers()) != answers {
				t.Fatal(rows, err)
			}
		})
	}
}

func TestPRNoticeCancelsQuestion(t *testing.T) {
	for _, action := range []string{"closed", "synchronize"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			f := newUpdate(t, 3, successful)
			requireOK(t, f.Store.SendBack(ctx, f.pr.TaskID, f.pr.HeadSHA, "fix"))
			f.host.GateNext(map[string]any{"id": "p", "kind": "confirm"})
			f.refresh(t, "question")
			requireOK(t, f.Store.ApplyPRNotice(ctx, f.pr.Repo, f.pr.Number, action, strings.Repeat("a", 40), false))
			f.schedule(t)
			waitFor(t, func() bool { return f.host.CancelReason("run-3") != "" })
		})
	}
}

func TestAnsweredQuestionStillWaiting(t *testing.T) {
	f := withQuestion(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	requireOK(t, f.Store.CompleteQuestion(ctx, 1))
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx, f.task.ID) }()
	waitFor(t, func() bool {
		task, _ := f.Store.Task(ctx, f.task.ID)
		return f.host.WaitCount() >= 3 || task.Status == "error"
	})
	requireOK(t, f.SF.AnswerGate(ctx, "run-1", "implement", stageflow.Answer{Kind: "free_text", PromptID: "prompt-1", Text: "yes"}))
	requireOK(t, <-done)
	f.run(t, "reviewed")
}

func TestQuestionMessageLimit(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.host.GateNext(map[string]any{"id": "p", "kind": "free_text", "message": strings.Repeat("界", 10000)})
	f.run(t, "question")
	q, err := f.Store.Question(t.Context(), 1)
	if err != nil || len(q.Message) > 16<<10 || !utf8.ValidString(q.Message) || !strings.HasSuffix(q.Message, "[truncated]") {
		t.Fatal(len(q.Message), err)
	}
}

func TestArtifactQuestionCancelsRun(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.host.GateNext(map[string]any{"id": "p", "kind": "artifact_backed"})
	task := f.run(t, "error")
	if task.Error != "the stage asked an artifact-backed question, which Frosty cannot show yet" {
		t.Fatal(task.Error)
	}
	if f.host.CancelReason("run-1") == "" {
		t.Fatal("unsupported gate left live run")
	}
}

func TestSchedulerCancelsErrorRun(t *testing.T) {
	f := withQuestion(t)
	ctx := t.Context()
	requireOK(t, f.Store.CompleteQuestion(ctx, 1))
	task, err := f.Store.Task(ctx, f.task.ID)
	requireOK(t, err)
	task.Status, task.Error = "error", "lost worker"
	requireOK(t, f.Store.UpdateTask(ctx, task))
	s := Scheduler{Store: f.Store, Runner: f.Runner}
	requireOK(t, s.schedule(ctx, func(id int64, stop bool) {
		if stop {
			requireOK(t, f.cancelOpen(ctx, id))
		}
	}))
	if f.host.CancelReason("run-1") == "" {
		t.Fatal("error left run active")
	}
}

func TestSchedulerRetiresExistingArtifactGate(t *testing.T) {
	ctx := t.Context()
	f := withQuestion(t)
	requireOK(t, f.Store.CompleteQuestion(ctx, 1))
	q, err := f.Store.Question(ctx, 1)
	requireOK(t, err)
	q.PromptID, q.Kind = "legacy", "artifact_backed"
	requireOK(t, f.Store.RecordQuestion(ctx, q))
	f.schedule(t)
	waitFor(t, func() bool {
		task, _ := f.Store.Task(ctx, q.TaskID)
		return task.Status != "question" || f.host.WaitCount() > 1
	})
	task, _ := f.Store.Task(ctx, q.TaskID)
	if task.Status != "error" || !strings.Contains(task.Error, "artifact-backed") {
		t.Fatal(task.Status, task.Error)
	}
	waitFor(t, func() bool { return f.host.CancelReason(q.RunID) != "" })
}

func TestRetryAfterGateCancellation(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.host.GateNext(map[string]any{"id": "p", "kind": "artifact_backed"})
	f.run(t, "error")
	f.retryTask(t)
	got := f.run(t, "reviewed")
	if got.AttemptsUsed != 1 || len(f.host.Starts()) != 3 {
		t.Fatal(got.AttemptsUsed, len(f.host.Starts()))
	}
}

func TestLateCancellationDoesNotOverwriteRetry(t *testing.T) {
	f := withQuestion(t)
	ctx := t.Context()
	requireOK(t, f.Store.CompleteQuestion(ctx, 1))
	task, err := f.Store.Task(ctx, f.task.ID)
	requireOK(t, err)
	task.Status, task.Error = "error", "lost worker"
	requireOK(t, f.Store.UpdateTask(ctx, task))
	f.retryTask(t)
	// The cancellation worker was scheduled before Retry, but began afterwards.
	requireOK(t, f.cancelOpen(ctx, task.ID))
	steps, err := f.Store.Steps(ctx, task.ID)
	if err != nil || steps[0].Status != "retry_pending" || f.host.CancelReason("run-1") != "" {
		t.Fatal(steps, err)
	}
}
