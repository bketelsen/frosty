package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/passkey"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type passkeyPage struct {
	pageLayout
	Keys []store.Passkey
}

func (passkeyPage) Title() string { return "Passkeys" }

func (s *Server) settingsPasskeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.st.Passkeys(r.Context())
	if err != nil {
		http.Error(w, "Could not load passkeys", 500)
		return
	}
	owner, _ := tsauth.FromContext(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	if err = s.templates.ExecuteTemplate(w, "layout.html", passkeyPage{pageLayout{owner, s.github != nil, true}, keys}); err != nil {
		s.log.Error("render passkeys")
	}
}

func batchSummary(id int64, n int, digest string) string {
	if len(digest) > 8 {
		digest = digest[:4] + "…" + digest[len(digest)-4:]
	}
	noun := "tasks"
	if n == 1 {
		noun = "task"
	}
	return fmt.Sprintf("Approve %d %s in batch %d (fingerprint %s)", n, noun, id, digest)
}
func (s *Server) prSummary(kind string, p store.PR) string {
	if kind == "send_back" {
		return fmt.Sprintf("Send %s#%d at %.7s back to Frosty with these comments", p.Repo, p.Number, p.HeadSHA)
	}
	verb := "Approve"
	if kind == "approve_merge" || kind == humanapi.KindMergeReviewed {
		verb += " and merge"
	}
	return fmt.Sprintf("%s %s#%d at %.7s as %s", verb, p.Repo, p.Number, p.HeadSHA, s.login)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid request", 400)
		return false
	}
	return true
}
func (s *Server) sendPrompt(w http.ResponseWriter, o json.RawMessage, id, summary string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"options": o, "challenge_id": id, "summary": summary}); err != nil {
		s.log.Error("send passkey prompt")
	}
}
func passkeyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, passkey.ErrNeedsPasskey):
		http.Error(w, "Register a passkey in Settings first.", http.StatusConflict)
	case errors.Is(err, passkey.ErrSetup):
		http.Error(w, "Check the setup code printed at startup. After five failed attempts, wait 15 minutes.", http.StatusForbidden)
	default:
		http.Error(w, "Passkey verification failed or expired. Try again.", http.StatusForbidden)
	}
}
func decisionError(w http.ResponseWriter, err error) {
	if errors.Is(err, humanapi.ErrHeadMoved) {
		w.Header().Set("Frosty-Head-Changed", "true")
		http.Error(w, "New commits; review the new head", http.StatusConflict)
		return
	}
	http.Error(w, err.Error(), http.StatusConflict)
}

func (s *Server) beginRegistration(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"setup_code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	o, id, err := s.keys.BeginRegistration(r.Context(), in.Code)
	if err != nil {
		passkeyError(w, err)
		return
	}
	s.sendPrompt(w, o, id, "Register your first passkey")
}

type finishRequest struct {
	ID        string          `json:"challenge_id"`
	Assertion json.RawMessage `json:"assertion"`
}

func (f finishRequest) request(r *http.Request) *http.Request {
	body := r.Clone(r.Context())
	body.Body = io.NopCloser(bytes.NewReader(f.Assertion))
	return body
}
func (s *Server) finishRegistration(w http.ResponseWriter, r *http.Request) {
	var in struct {
		finishRequest
		Label string
	}
	if !readJSON(w, r, &in) {
		return
	}
	label := strings.TrimSpace(in.Label)
	if label == "" {
		label = "Passkey"
	}
	if err := s.keys.FinishRegistration(r.Context(), in.ID, label, in.request(r)); err != nil {
		passkeyError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) beginAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind, Binding, Comments string
		Answer                  humanapi.Answer
		Targets                 []string
	}
	if !readJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	a := passkey.Action{Kind: in.Kind}
	switch in.Kind {
	case "add_passkey":
		a.Summary = "Add another passkey"
	case "remove_passkey":
		keys, err := s.st.Passkeys(ctx)
		if err == nil && len(in.Targets) == 1 {
			for _, k := range keys {
				if k.ID == in.Targets[0] {
					a.Targets = []string{k.ID}
					a.Summary = "Remove passkey " + k.Label
					break
				}
			}
		}
	case "change_limits":
		_, summary, err := s.human.LimitsPreview(ctx, in.Binding)
		if err != nil {
			decisionError(w, err)
			return
		}
		a.Binding, a.Summary = in.Binding, summary
	case "approve_pr", "approve_merge", humanapi.KindApproveReviewed, humanapi.KindMergeReviewed, "approve_batch", "send_back", "approve_rerun", "answer_question", humanapi.KindGrantAttempt:
		if len(in.Targets) != 1 {
			break
		}
		id, err := strconv.ParseInt(in.Targets[0], 10, 64)
		if err != nil || id < 1 {
			break
		}
		a.Targets = []string{strconv.FormatInt(id, 10)}
		switch in.Kind {
		case humanapi.KindGrantAttempt:
			task, err := s.human.GrantPreview(ctx, id, in.Binding)
			if err != nil {
				decisionError(w, err)
				return
			}
			a.Binding, a.Summary = store.GrantBinding(task), grantSummary(task)
		case "answer_question":
			q, text, err := s.human.AnswerPreview(ctx, id, in.Answer)
			if err != nil {
				decisionError(w, err)
				return
			}
			a.Text, a.Binding, a.Summary = text, humanapi.AnswerBinding(text), questionSummary(q)
		case "approve_rerun":
			row, err := s.human.RerunPreview(ctx, id, in.Binding)
			if err != nil {
				decisionError(w, err)
				return
			}
			a.Binding, a.Summary = row.Binding(), rerunSummary(row)
		case "approve_batch":
			n, err := s.human.BatchPreview(ctx, id, in.Binding)
			if err != nil {
				decisionError(w, err)
				return
			}
			a.Binding = in.Binding
			a.Summary = batchSummary(id, n, a.Binding)
		case "send_back":
			p, err := s.human.SendBackPreview(ctx, id, in.Binding, in.Comments, approver(r, ""))
			if err != nil {
				decisionError(w, err)
				return
			}
			a.Text = in.Comments
			a.Binding = humanapi.SendBackBinding(p.HeadSHA, a.Text)
			a.Summary = s.prSummary(in.Kind, p)
		case humanapi.KindApproveReviewed, humanapi.KindMergeReviewed:
			// The target is an advisory review, not a task.
			p, err := s.human.ReviewPreview(ctx, in.Kind, id, in.Binding, approver(r, ""))
			if err != nil {
				decisionError(w, err)
				return
			}
			a.Binding = p.HeadSHA
			a.Summary = s.prSummary(in.Kind, p)
		default:
			p, err := s.human.PRPreview(ctx, in.Kind, id, in.Binding, approver(r, ""))
			if err != nil {
				decisionError(w, err)
				return
			}
			a.Binding = p.HeadSHA
			a.Summary = s.prSummary(in.Kind, p)
		}
	}
	if a.Summary == "" {
		http.Error(w, "Unknown action or target", 400)
		return
	}
	o, id, err := s.keys.BeginAction(ctx, a)
	if err != nil {
		passkeyError(w, err)
		return
	}
	s.sendPrompt(w, o, id, a.Summary)
}
func approver(r *http.Request, credential string) humanapi.Approver {
	owner, _ := tsauth.FromContext(r.Context())
	return humanapi.Approver{Login: owner.Login, Node: owner.Node, CredentialID: credential}
}
func (s *Server) finishPasskeyAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		finishRequest
		Comments, Answer json.RawMessage
	}
	if !readJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	a, cred, err := s.keys.FinishAction(ctx, in.ID, in.request(r))
	if err != nil {
		passkeyError(w, err)
		return
	}
	if a.Kind == "add_passkey" {
		s.sendPrompt(w, cred.Registration, cred.RegistrationID, a.Summary)
		return
	}
	if a.Kind == "remove_passkey" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if a.Kind == "change_limits" {
		if err = s.human.ChangeLimits(ctx, a.Binding, approver(r, cred.ID)); err != nil {
			decisionError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	id, err := strconv.ParseInt(a.Targets[0], 10, 64)
	if err != nil {
		http.Error(w, "Invalid target", 400)
		return
	}
	by := approver(r, cred.ID)
	switch a.Kind {
	case "answer_question":
		// This endpoint accepts only an assertion, never a second answer.
		var answer humanapi.Answer
		if in.Answer != nil || a.Binding != humanapi.AnswerBinding(a.Text) || json.Unmarshal([]byte(a.Text), &answer) != nil {
			err = s.human.RefuseChangedText(ctx, a.Kind, id, a.Binding, by)
		} else {
			err = s.human.AnswerQuestion(ctx, id, answer, by)
		}
	case "approve_rerun":
		err = s.human.ApproveRerun(ctx, id, a.Binding, by)
	case humanapi.KindGrantAttempt:
		err = s.human.GrantAttempt(ctx, id, a.Binding, by)
	case "approve_batch":
		err = s.human.ApproveBatch(ctx, id, a.Binding, by)
	case "approve_pr":
		err = s.human.ApprovePR(ctx, id, a.Binding, by)
	case "approve_merge":
		err = s.human.ApproveAndMerge(ctx, id, a.Binding, by)
	case humanapi.KindApproveReviewed:
		err = s.human.ApproveReviewed(ctx, id, a.Binding, by)
	case humanapi.KindMergeReviewed:
		err = s.human.ApproveAndMergeReviewed(ctx, id, a.Binding, by)
	case "send_back":
		head, _, _ := strings.Cut(a.Binding, ":")
		// The browser sends only the assertion. If a client also supplies
		// comments, reject any mismatch and always use the challenge text.
		var supplied string
		if a.Binding != humanapi.SendBackBinding(head, a.Text) ||
			(in.Comments != nil && (json.Unmarshal(in.Comments, &supplied) != nil || supplied != a.Text)) {
			err = s.human.RefuseChangedText(ctx, a.Kind, id, a.Binding, by)
		} else {
			err = s.human.SendBack(ctx, id, head, a.Text, by)
		}
	default:
		http.Error(w, "Unknown action", 400)
		return
	}
	if err != nil {
		decisionError(w, err)
		return
	}
	if a.Kind == "approve_rerun" || a.Kind == "answer_question" || a.Kind == humanapi.KindGrantAttempt {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.decisionResult(w, r, a.Kind, a.Binding)
}

func (s *Server) decisionResult(w http.ResponseWriter, r *http.Request, kind, binding string) {
	if r.Header.Get("Accept") != "text/html" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, "decision-result", struct{ Kind, Binding string }{kind, binding}); err != nil {
		s.log.Error("render decision")
	}
}

func (s *Server) denyBatch(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	if err = s.human.DenyBatch(r.Context(), id, approver(r, "")); err != nil {
		decisionError(w, err)
		return
	}
	s.decisionResult(w, r, "deny_batch", "")
}
