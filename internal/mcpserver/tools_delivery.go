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
	Name string `json:"name"`
	Spec string `json:"spec" jsonschema:"Outcome, scope and acceptance criteria"`
}

type taskInput struct {
	TaskID int64 `json:"task_id"`
}

func stageflowText(text string) string {
	if text == "" {
		return ""
	}
	return redact.Untrusted("stageflow", text)
}

func wrapWorkText(task *store.Task) {
	task.Summary = stageflowText(task.Summary)
	task.Feedback = stageflowText(task.Feedback)
	task.PRSummary = stageflowText(task.PRSummary)
}

func deliveryTools(s *mcp.Server, a *agentapi.API) {
	add(s, "save_draft", "Save a named spec for a saved target. Branch, check, models and budget can default from the target.", func(ctx context.Context, in draftInput) (string, error) {
		return "Saved.", a.SaveDraft(ctx, store.Draft{Name: in.Name, Spec: in.Spec, Repo: in.Repo, BaseBranch: in.BaseBranch, Check: in.Check, Coder: in.Coder, Reviewer: in.Reviewer, Budget: in.Budget})
	})
	add(s, "delete_draft", "Delete a draft by name.", func(ctx context.Context, in struct {
		Name string `json:"name"`
	}) (string, error) {
		return "Deleted.", a.DeleteDraft(ctx, in.Name)
	})
	add(s, "list_drafts", "List saved drafts.", func(ctx context.Context, in paging) (string, error) { return jsonResult(in.Page)(a.Drafts(ctx)) })
	add(s, "save_target", "Set delivery defaults for an installed repository. Supply a check and distinct models.", func(ctx context.Context, in targetInput) (string, error) {
		return "Saved.", a.SaveTarget(ctx, store.Target{Repo: in.Repo, BaseBranch: in.BaseBranch, Check: in.Check, Coder: in.Coder, Reviewer: in.Reviewer, Budget: in.Budget})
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
	add(s, "list_work", "List delivery tasks, optionally filtered by status.", func(ctx context.Context, in struct {
		paging
		Status string `json:"status,omitempty"`
	}) (string, error) {
		tasks, err := a.ListWork(ctx, in.Status)
		for i := range tasks {
			wrapWorkText(&tasks[i])
		}
		return jsonResult(in.Page)(tasks, err)
	})
	add(s, "get_work", "Read a task and its step evidence.", func(ctx context.Context, in struct {
		paging
		taskInput
	}) (string, error) {
		work, err := a.GetWork(ctx, in.TaskID)
		wrapWorkText(&work.Task)
		for i := range work.Steps {
			work.Steps[i].Outcome = stageflowText(work.Steps[i].Outcome)
		}
		return jsonResult(in.Page)(work, err)
	})
	add(s, "withdraw", "Withdraw a pending batch or stop a task. Supply exactly one ID.", func(ctx context.Context, in agentapi.WorkRef) (string, error) {
		return "Withdrawn.", a.Withdraw(ctx, in)
	})
	add(s, "retry", "Resume a task after an infrastructure error.", func(ctx context.Context, in taskInput) (string, error) { return "Queued.", a.Retry(ctx, in.TaskID) })
}
