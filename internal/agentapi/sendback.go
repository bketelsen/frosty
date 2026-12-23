package agentapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/bketelsen/frosty/internal/correction"
	"github.com/bketelsen/frosty/internal/store"
)

// Caller is what the MCP layer proves about one request: the node Tailscale
// identified for it and the bearer credential it carried. SendBack verifies
// both against the owner's delegation on every call (ADR-0032).
type Caller struct {
	Node       string
	Credential string
}

// ErrNotDelegate is the one answer to every caller that is not the delegate:
// delegation off, revoked, wrong node, wrong or missing credential.
var ErrNotDelegate = errors.New("send_back is not available to this connection")

// SendBackResult is the sanitized outcome of an accepted send-back.
type SendBackResult struct {
	TaskID  int64  `json:"task_id"`
	Outcome string `json:"outcome"` // queued | waiting_for_owner
	Message string `json:"message"`
	Task    string `json:"task"`
}

// Refusal reasons. Each is a fixed code the audit stores and the tool returns.
var refusals = map[string]string{
	"comments_invalid":  "comments were refused: they must be non-empty, at most 8000 bytes and free of credentials",
	"unknown":           "no open Frosty pull request for this task",
	"external":          "Frosty did not create this pull request",
	"closed":            "the pull request is closed",
	"stale_head":        "head_sha is not the current head of this pull request",
	"already_approved":  "the pull request is already approved or merging",
	"not_in_review":     "the task is not in your_review or ci_failed",
	"legacy_plan":       "this task's approved plan predates delegated corrections; Brian can send it back himself",
	"target_changed":    "the pull request target changed",
	"live_unavailable":  "the live pull request state could not be read; try again later",
	"duplicate":         "this head was already sent back",
	"unavailable":       "the task changed while the request ran; read it again",
	"store_unavailable": "Frosty could not record the request",
}

type refused string

func (r refused) Error() string { return refusals[string(r)] }

var fullSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// RefuseCredentials audits an authenticated delegate's call whose arguments
// carried a recognized credential or the delegate's own credential. The audit
// holds the task id, the head only if it is a full commit id, and a digest of
// the comments when they were a string: never the text. The refusal is the
// same as for any bad comments.
func (a *API) RefuseCredentials(ctx context.Context, c Caller, id int64, head string, comments *string) error {
	if c.Credential == "" || c.Node == "" {
		return ErrNotDelegate
	}
	sum := sha256.Sum256([]byte(c.Credential))
	delegation, ok, err := a.st.VerifyDelegate(ctx, hex.EncodeToString(sum[:]), c.Node)
	if err != nil || !ok {
		return ErrNotDelegate
	}
	auditHead, digest := "invalid", ""
	if fullSHA.MatchString(head) {
		auditHead = head
	}
	if comments != nil {
		digest = correction.Digest(*comments)
	}
	if a.st.AuditDelegate(ctx, delegation, id, auditHead, digest, "refused: comments_invalid") != nil {
		return refused("store_unavailable")
	}
	return refused("comments_invalid")
}

// SendBack sends a Frosty-owned pull request back for corrections on the
// owner's behalf. It approves nothing and merges nothing.
func (a *API) SendBack(ctx context.Context, c Caller, id int64, head, comments string) (SendBackResult, error) {
	if c.Credential == "" || c.Node == "" {
		return SendBackResult{}, ErrNotDelegate
	}
	sum := sha256.Sum256([]byte(c.Credential))
	delegation, ok, err := a.st.VerifyDelegate(ctx, hex.EncodeToString(sum[:]), c.Node)
	if err != nil || !ok {
		return SendBackResult{}, ErrNotDelegate
	}
	digest := correction.Digest(comments)
	// Only a well-formed commit id reaches the audit; anything else is a
	// fixed marker, never the caller's text.
	auditHead := "invalid"
	if fullSHA.MatchString(head) {
		auditHead = head
	}
	refuse := func(code string) (SendBackResult, error) {
		// Fixed codes only: no agent, GitHub or error text reaches the audit.
		if a.st.AuditDelegate(ctx, delegation, id, auditHead, digest, "refused: "+code) != nil {
			return SendBackResult{}, refused("store_unavailable")
		}
		return SendBackResult{}, refused(code)
	}
	if correction.CheckDelegated(comments) != nil || strings.Contains(comments, c.Credential) || strings.Contains(head, c.Credential) {
		return refuse("comments_invalid")
	}
	pr, found, err := a.st.PRByTask(ctx, id)
	if err != nil {
		return refuse("store_unavailable")
	}
	task, terr := a.st.Task(ctx, id)
	if !found || terr != nil {
		return refuse("unknown")
	}
	switch {
	case task.External:
		return refuse("external")
	case pr.State != "open":
		return refuse("closed")
	case head == "" || head != pr.HeadSHA || head != task.Candidate:
		return refuse("stale_head")
	case task.Status == "approved" || task.Status == "merging":
		return refuse("already_approved")
	case !correction.Eligible(task, pr, head, "your_review", "ci_failed"):
		return refuse("not_in_review")
	}
	// Only a plan pinned to version 5 or later tells the stages that
	// delegated_feedback is untrusted. An older plan would hand the text to
	// the coder as ordinary feedback, so it is refused, never upgraded.
	var plan struct {
		Pipelines int `json:"pipelines"`
	}
	if json.Unmarshal([]byte(task.PlanJSON), &plan) != nil || plan.Pipelines < 5 {
		return refuse("legacy_plan")
	}
	feedback := correction.Feedback(comments)
	target := store.DelegateTarget{Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, BaseBranch: pr.BaseBranch, Head: head}
	status, err := a.st.DelegatedSendBack(ctx, delegation, id, target, digest, feedback, func() error { return a.checkLive(ctx, pr) })
	var code string
	var r refused
	switch {
	case err == nil:
	case errors.As(err, &r):
		code = string(r)
	case errors.Is(err, store.ErrDelegationRevoked):
		// No longer the delegate: nothing is audited and nothing is said.
		return SendBackResult{}, ErrNotDelegate
	case errors.Is(err, store.ErrDelegateReplay):
		code = "duplicate"
	case errors.Is(err, store.ErrNotFound):
		code = "unavailable"
	default:
		code = "store_unavailable"
	}
	if code != "" {
		return refuse(code)
	}
	out := SendBackResult{TaskID: id, Outcome: store.DelegateQueued, Task: fmt.Sprintf("/tasks/%d", id),
		Message: "Correction accepted and queued. Frosty will start it when a slot is free; it is not running yet. Brian still reviews and merges."}
	if status == "needs_scope" {
		out.Outcome = store.DelegateWaiting
		out.Message = "No attempts are left. The correction is saved and the task is waiting for Brian to give one more attempt on the task page; nothing is running."
	}
	return out, nil
}

// liveState is the part of a pull request the decision depends on.
type liveState struct {
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	Head   struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// readLive reads the pull request and refuses anything but the stored target
// at the stored head, open.
func (a *API) readLive(ctx context.Context, pr store.PR) error {
	var live liveState
	if _, err := a.gh.JSON(ctx, pr.Repo, fmt.Sprintf("/pulls/%d", pr.Number), nil, &live); err != nil {
		return refused("live_unavailable")
	}
	switch {
	case live.State != "open" || live.Merged:
		return refused("closed")
	case live.Head.SHA != pr.HeadSHA:
		return refused("stale_head")
	case live.Head.Ref != pr.Branch || live.Base.Ref != pr.BaseBranch || !strings.EqualFold(live.Head.Repo.FullName, pr.Repo) || !strings.EqualFold(live.Base.Repo.FullName, pr.Repo):
		return refused("target_changed")
	}
	return nil
}

// checkLive reads the pull request from GitHub and refuses anything but the
// stored head, open and not approved by the owner. It runs under the PR
// decision lock, so an approval cannot start between this read and the move.
// The pull request is read again after the review pages, so a push or a close
// during those reads is seen; the accepting transaction then binds the same
// target (repo, number, branch, base, head) in the local rows.
func (a *API) checkLive(ctx context.Context, pr store.PR) error {
	if a.gh == nil || a.githubLogin == "" {
		return refused("live_unavailable")
	}
	if err := a.readLive(ctx, pr); err != nil {
		return err
	}
	// GitHub keeps an approval in force until a later approval, change request
	// or dismissal replaces it. A comment does not. Any other state fails
	// closed.
	effective := ""
	for page := 1; ; page++ {
		if page > 100 {
			return refused("live_unavailable")
		}
		type review struct {
			User     struct{ Login string }
			State    string
			CommitID string `json:"commit_id"`
		}
		var reviews *[]*review // JSON null leaves it nil: not a review list
		next, err := a.gh.JSON(ctx, pr.Repo, fmt.Sprintf("/pulls/%d/reviews", pr.Number), url.Values{"page": {strconv.Itoa(page)}, "per_page": {"100"}}, &reviews)
		if err != nil || reviews == nil {
			return refused("live_unavailable")
		}
		for _, r := range *reviews {
			// An entry that does not say who reviewed it, or in what state,
			// cannot show whether the owner approved this head.
			if r == nil || r.User.Login == "" || r.State == "" {
				return refused("live_unavailable")
			}
			if !strings.EqualFold(r.User.Login, a.githubLogin) {
				continue
			}
			switch r.State {
			case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
				if !fullSHA.MatchString(r.CommitID) {
					return refused("live_unavailable")
				}
				effective = ""
				if r.CommitID == pr.HeadSHA {
					effective = r.State
				}
			case "COMMENTED", "PENDING":
			default:
				return refused("live_unavailable")
			}
		}
		if !next {
			break
		}
	}
	if effective == "APPROVED" {
		return refused("already_approved")
	}
	return a.readLive(ctx, pr)
}
