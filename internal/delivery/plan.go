// Package delivery binds drafts to immutable plans and drives approved work.
package delivery

import (
	"context"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

// Preserve the delivery API while sharing verification with the publisher.
type Plan = proof.Plan

func ValidateTitle(title string) error  { return proof.ValidateTitle(title) }
func ValidateDraft(d store.Draft) error { return proof.ValidateDraft(d) }
func BuildPlan(ctx context.Context, d store.Draft, base string) (Plan, error) {
	return proof.BuildPlan(ctx, d, base)
}
func StoredPlan(ctx context.Context, t store.Task) (Plan, error) { return proof.StoredPlan(ctx, t) }
func BatchDigest(plans []Plan) (string, error)                   { return proof.BatchDigest(plans) }
func PublicationEvidence(ctx context.Context, sf *stageflow.Client, t store.Task, p Plan, steps []store.Step) (string, error) {
	return proof.PublicationEvidence(ctx, sf, t, p, steps)
}
