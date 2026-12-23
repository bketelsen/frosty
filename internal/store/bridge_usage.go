package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// MaxUsageSteps bounds one bridge usage read. A larger window is refused
// rather than summarized from a partial set of receipts.
const MaxUsageSteps = 20000

// MaxUsageReceipt bounds one stored receipt, in bytes.
const MaxUsageReceipt = 64 << 10

// MaxUsageBytes bounds the receipts held by one read, in total.
const MaxUsageBytes = 8 << 20

var ErrUsageTooLarge = errors.New("usage records exceed the read bound")

// UsageStep is the minimum a usage summary may read from a step. It carries no
// task, repository, outcome or error text.
type UsageStep struct {
	ID        int64
	Name      string
	RunID     string
	StartedAt time.Time
	Receipt   []byte
}

// UsageSteps returns linked implement, review and replay_review steps that
// started before end, for every run with at least one such step started in
// [start,end). Earlier steps of the same run let the caller keep the run's
// earliest step. One read-only statement gives one snapshot. It never returns
// a partial set: too many rows, an oversize receipt or a scan failure is an
// error.
func (s *Store) UsageSteps(ctx context.Context, start, end time.Time) ([]UsageStep, error) {
	// One read transaction gives one snapshot. Sizes are read and budgeted
	// first, without receipt bodies, so no body is staged by the ORDER BY
	// temporary B-tree; bodies are then fetched by id one at a time.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id,name,run_id,started_at,octet_length(usage)
 FROM steps WHERE name IN ('implement','review','replay_review') AND run_id<>'' AND started_at<>'' AND started_at<?
 AND run_id IN (SELECT run_id FROM steps WHERE name IN ('implement','review','replay_review') AND run_id<>'' AND started_at>=? AND started_at<?)
 ORDER BY started_at,id LIMIT ?`, stamp(end), stamp(start), stamp(end), MaxUsageSteps+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageStep
	var sizes []int
	var total int
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var st UsageStep
		var size *int
		var started timestamp
		if err := rows.Scan(&st.ID, &st.Name, &st.RunID, &started, &size); err != nil {
			return nil, err
		}
		n := 0
		if size != nil {
			n = *size
		}
		if n > MaxUsageReceipt {
			return nil, ErrUsageTooLarge
		}
		total += n
		if total > MaxUsageBytes {
			return nil, ErrUsageTooLarge
		}
		st.StartedAt = time.Time(started)
		if len(out) == MaxUsageSteps {
			return nil, ErrUsageTooLarge
		}
		out = append(out, st)
		sizes = append(sizes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if sizes[i] == 0 {
			continue
		}
		var body []byte
		if err := tx.QueryRowContext(ctx, `SELECT usage FROM steps WHERE id=?`, out[i].ID).Scan(&body); err != nil {
			return nil, err
		}
		if len(body) > MaxUsageReceipt {
			return nil, ErrUsageTooLarge
		}
		out[i].Receipt = body
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
