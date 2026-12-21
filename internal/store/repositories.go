package store

import (
	"context"
	"time"
)

// ensureRepository registers a repository with unset attributes if it is new.
// It uses ON CONFLICT DO NOTHING rather than INSERT OR IGNORE, because OR IGNORE
// would also silently skip a row that fails the name CHECK.
func ensureRepository(ctx context.Context, q executor, fullName string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := q.ExecContext(ctx, `INSERT INTO repositories(full_name, created_at, updated_at) VALUES(?,?,?) ON CONFLICT(full_name) DO NOTHING`, fullName, now, now)
	return err
}
