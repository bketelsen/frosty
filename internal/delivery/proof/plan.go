// Package proof builds and checks the plans and receipts shared by delivery and publication.
package proof

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/ghrepo"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

type Plan struct {
	Repo            string `json:"repo"`
	BaseBranch      string `json:"base_branch"`
	BaseSHA         string `json:"base_sha"`
	Name            string `json:"name"`
	Spec            string `json:"spec"`
	Check           string `json:"check"`
	Coder           string `json:"coder"`
	Reviewer        string `json:"reviewer"`
	Budget          int    `json:"budget"`
	PipelinesDigest string `json:"pipelines_digest"`
}

func (p Plan) Params(remaining int) pipelines.Params {
	return pipelines.Params{Coder: p.Coder, Reviewer: p.Reviewer, Check: p.Check, BaseSHA: p.BaseSHA, MaxAttempts: remaining}
}

func ValidateDraft(d store.Draft) error {
	if _, err := ghrepo.Normalize(d.Repo); err != nil {
		return err
	}
	for field, v := range map[string]string{"name": d.Name, "repo": d.Repo, "base_branch": d.BaseBranch, "spec": d.Spec, "check": d.Check, "coder": d.Coder, "reviewer": d.Reviewer} {
		if strings.TrimSpace(v) == "" {
			return &store.ValidationError{Field: field, Message: "required"}
		}
		if redact.Scrub(v) != v {
			return errors.New("remove credentials from the draft")
		}
	}
	if strings.Contains(d.BaseBranch, "..") || strings.ContainsAny(d.BaseBranch, " ~^:?*[\\") || strings.HasPrefix(d.BaseBranch, "/") || strings.HasSuffix(d.BaseBranch, "/") || d.BaseBranch == "." {
		return errors.New("invalid base branch")
	}
	for _, v := range []string{d.Coder, d.Reviewer} {
		provider, model, _ := strings.Cut(v, "/")
		if provider == "" || model == "" || strings.ContainsAny(v, " \t\r\n") {
			return errors.New("expected provider/model")
		}
	}
	if strings.EqualFold(d.Coder, d.Reviewer) {
		return errors.New("coder and reviewer must differ")
	}
	if d.Budget < 0 || d.Budget > 10 {
		return errors.New("budget must be between 1 and 10")
	}
	return nil
}

func BuildPlan(ctx context.Context, d store.Draft, baseSHA string) (Plan, error) {
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	if err := ValidateDraft(d); err != nil {
		return Plan{}, err
	}
	if d.Budget == 0 {
		d.Budget = 4
	}
	p := Plan{Repo: strings.ToLower(d.Repo), BaseBranch: d.BaseBranch, BaseSHA: baseSHA, Name: d.Name, Spec: d.Spec, Check: d.Check, Coder: d.Coder, Reviewer: d.Reviewer, Budget: d.Budget}
	var err error
	p.PipelinesDigest, err = pipelines.Digest(p.Params(p.Budget))
	if err != nil {
		return Plan{}, err
	}
	return p, nil
}

func BatchDigest(plans []Plan) (string, error) {
	hashes := make([]string, len(plans))
	for i, p := range plans {
		h, err := digest.Of(p)
		if err != nil {
			return "", err
		}
		hashes[i] = h
	}
	return digest.Of(map[string]any{"plans": hashes})
}

// StoredPlan checks both the canonical plan and the indexed fields used by
// the scheduler. A change to either the plan or the templates needs approval.
func StoredPlan(ctx context.Context, t store.Task) (Plan, error) {
	var p Plan
	if err := json.Unmarshal([]byte(t.PlanJSON), &p); err != nil {
		return Plan{}, errors.New("invalid stored plan")
	}
	rebuilt, err := BuildPlan(ctx, store.Draft{Repo: p.Repo, BaseBranch: p.BaseBranch, Name: p.Name, Spec: p.Spec, Check: p.Check, Coder: p.Coder, Reviewer: p.Reviewer, Budget: p.Budget}, p.BaseSHA)
	if err != nil {
		return Plan{}, err
	}
	hash, err := digest.Of(p)
	raw, rawErr := digest.Of(json.RawMessage(t.PlanJSON))
	if err != nil || rawErr != nil || p != rebuilt || hash != t.PlanDigest || raw != hash || t.Name != p.Name || t.Repo != p.Repo || t.Budget != p.Budget {
		return Plan{}, errors.New("stored plan does not match its fingerprint or pipelines")
	}
	return p, nil
}
