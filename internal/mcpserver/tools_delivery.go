package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

type targetInput struct {
	Repo       string `json:"repo" jsonschema:"GitHub owner/repo"`
	BaseBranch string `json:"base_branch,omitempty"`
	Check      string `json:"check,omitempty" jsonschema:"Acceptance command"`
	Coder      string `json:"coder,omitempty" jsonschema:"provider/model"`
	Reviewer   string `json:"reviewer,omitempty" jsonschema:"Independent provider/model"`
	Budget     int    `json:"budget,omitempty" jsonschema:"Implementation attempts from 1 to 10"`
}

type draftInput struct {
	targetInput
	Name  string `json:"name"`
	Title string `json:"title" jsonschema:"Conventional Commits header, e.g. feat(textutil): add Capitalize. Becomes the PR title and commit message."`
	Spec  string `json:"spec" jsonschema:"Outcome, scope and acceptance criteria"`
}

type taskInput struct {
	TaskID int64 `json:"task_id"`
}

func workText(task *agentapi.WorkTask, step, text string) string {
	if text == "" {
		return ""
	}
	source := "stageflow"
	switch step {
	case "ci":
		source = "github:" + task.Repo + "/commits/" + task.HeadSHA
	case "publish":
		source = "github:" + task.Repo + "/publish"
	}
	return redact.Untrusted(source, text)
}

func wrapWorkText(task *agentapi.WorkTask) {
	task.Summary = workText(task, "review", task.Summary)
	task.Feedback = workText(task, "review", task.Feedback)
	task.PRSummary = workText(task, "review", task.PRSummary)
	task.Error = workText(task, task.Step, task.Error)
}

func deliveryTools(s *mcp.Server, a *agentapi.API) {
	add(s, "bridge_queue", "Observe Frosty's scheduler slots and delivery counts as one JSON object: effective limits, occupied and free slots (overall and per repository), nonterminal owned task counts by status and live advisory review counts by status. Read-only; it is not authority to schedule. Slots are Frosty's admission budget, not Stageflow Host availability. Without a scheduler it returns scheduler_configured:false and no capacity.", func(ctx context.Context, _ struct{}) (string, error) {
		return jsonResult(1)(a.Capacity(ctx))
	})
	add(s, "request_rerun", "Ask the owner to rerun failed jobs on a watched repository or tracked Frosty PR head.", func(ctx context.Context, in struct {
		Repo   string `json:"repo"`
		RunID  int64  `json:"run_id"`
		Reason string `json:"reason"`
	}) (string, error) {
		id, err := a.RequestRerun(ctx, in.Repo, in.RunID, in.Reason)
		return jsonResult(1)(map[string]int64{"id": id}, err)
	})
	add(s, "save_draft", "Save a named spec for a saved target. Branch, check, models and budget can default from the target.", func(ctx context.Context, in draftInput) (string, error) {
		return "Saved.", a.SaveDraft(ctx, store.Draft{Name: in.Name, Title: in.Title, Spec: in.Spec, Repo: in.Repo, BaseBranch: in.BaseBranch, Check: in.Check, Coder: in.Coder, Reviewer: in.Reviewer, Budget: in.Budget})
	})
	add(s, "delete_draft", "Delete a draft by name.", func(ctx context.Context, in struct {
		Name string `json:"name"`
	}) (string, error) {
		return "Deleted.", a.DeleteDraft(ctx, in.Name)
	})
	add(s, "list_drafts", "List saved drafts.", func(ctx context.Context, in paging) (string, error) { return jsonResult(in.Page)(a.Drafts(ctx)) })
	add(s, "save_target", "Set delivery defaults for an installed repository. Supply a check and distinct models.", func(ctx context.Context, in struct {
		targetInput
		MergeMethod string `json:"merge_method,omitempty" jsonschema:"squash, merge or rebase"`
	}) (string, error) {
		return "Saved.", a.SaveTarget(ctx, store.Target{MergeMethod: in.MergeMethod, Repo: in.Repo, BaseBranch: in.BaseBranch, Check: in.Check, Coder: in.Coder, Reviewer: in.Reviewer, Budget: in.Budget})
	})
	add(s, "list_targets", "List delivery defaults.", func(ctx context.Context, in paging) (string, error) { return jsonResult(in.Page)(a.Targets(ctx)) })
	add(s, "submit_batch", "Ask Brian to review drafts in the supplied order. Returns a fingerprint and dashboard link.", func(ctx context.Context, in struct {
		Names []string `json:"names"`
	}) (string, error) {
		preview, err := a.SubmitBatch(ctx, in.Names)
		if err != nil {
			return "", err
		}
		// Never truncate a receipt or require a second submission for a large batch.
		if data, err := json.Marshal(preview); err != nil {
			return "", err
		} else if len(data) > 59000 {
			preview.Plans = nil
		}
		return jsonResult(1)(preview, nil)
	})
	add(s, "list_work", "List delivery tasks as compact rows (status, step, attempts, PR number and URL, CI state, error), optionally filtered by task status. Rows leave out the plan, spec, review summaries and feedback; get_work has the full record.", func(ctx context.Context, in struct {
		paging
		Status string `json:"status,omitempty"`
	}) (string, error) {
		tasks, err := a.ListWork(ctx, in.Status)
		for i := range tasks {
			t := &tasks[i]
			t.Error = workText(&agentapi.WorkTask{Task: store.Task{Repo: t.Repo}, HeadSHA: t.HeadSHA}, t.Step, t.Error)
		}
		return jsonResult(in.Page)(tasks, err)
	})
	add(s, "get_work", "Read a task, its step evidence, read-only stage questions, PR URL, head SHA and CI state.", func(ctx context.Context, in struct {
		paging
		taskInput
	}) (string, error) {
		work, err := a.GetWork(ctx, in.TaskID)
		wrapWorkText(&work.Task)
		for i := range work.Steps {
			step := &work.Steps[i]
			step.Outcome = workText(&work.Task, step.Name, step.Outcome)
		}
		for i := range work.Questions {
			q := &work.Questions[i]
			q.Message = workText(&work.Task, "stageflow", q.Message)
			q.PromptID = workText(&work.Task, "stageflow", q.PromptID)
			for j := range q.SubQuestions {
				sub := &q.SubQuestions[j]
				sub.Message = workText(&work.Task, "stageflow", sub.Message)
				sub.ID = workText(&work.Task, "stageflow", sub.ID)
			}
		}
		// A long question may span pages. Keep a complete trust label on
		// every fragment, even when the split is inside a JSON string.
		if err == nil && len(work.Questions) > 0 {
			body, encodeErr := json.Marshal(work)
			if encodeErr != nil {
				return "", encodeErr
			}
			if len(body) > 59000 {
				return untrustedJSONPage("stageflow", body, in.Page)
			}
		}
		return jsonResult(in.Page)(work, err)
	})
	add(s, "withdraw", "Withdraw a pending batch or stop a task. Supply exactly one ID.", func(ctx context.Context, in agentapi.WorkRef) (string, error) {
		return "Withdrawn.", a.Withdraw(ctx, in)
	})
	add(s, "retry", "Resume a task after an infrastructure error.", func(ctx context.Context, in taskInput) (string, error) { return "Queued.", a.Retry(ctx, in.TaskID) })
	add(s, "prioritize", "Move a queued task to the front of the queue, for example a fix for a red main.", func(ctx context.Context, in taskInput) (string, error) {
		return "Moved to the front of the queue.", a.Prioritize(ctx, in.TaskID)
	})
}
