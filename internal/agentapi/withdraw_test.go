package agentapi

import (
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func TestWithdrawPublishRefusedTaskWithoutOpenPR(t *testing.T) {
	a, st := setup(t)
	ctx := t.Context()
	b, err := st.CreateBatch(ctx, "fp", []store.Task{{Repo: "o/r", Name: "task", Budget: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	task, ok, err := st.NextQueued(ctx, 1, 1)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	task.Status = "publish_refused"
	if err := st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := a.Withdraw(ctx, WorkRef{TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Task(ctx, task.ID); err != nil || got.Status != "withdrawn" {
		t.Fatal(got, err)
	}
}
