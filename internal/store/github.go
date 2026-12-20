package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type GitHubUserToken struct {
	App, Login, Refresh         string
	RefreshExpiresAt, UpdatedAt time.Time
}

func (GitHubUserToken) String() string   { return "[redacted]" }
func (GitHubUserToken) GoString() string { return "[redacted]" }
func (GitHubUserToken) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte("[redacted]"))
}

func (s *Store) SaveGitHubUserToken(ctx context.Context, t GitHubUserToken) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO github_user_tokens
 (app, login, refresh_token, refresh_expires_at, updated_at) VALUES (?, ?, ?, ?, ?)
 ON CONFLICT(app) DO UPDATE SET login=excluded.login, refresh_token=excluded.refresh_token,
 refresh_expires_at=excluded.refresh_expires_at, updated_at=excluded.updated_at`,
		t.App, t.Login, t.Refresh, t.RefreshExpiresAt.UTC().Format(time.RFC3339Nano), t.UpdatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("store: could not save GitHub user token")
	}
	s.notify()
	return nil
}

func (s *Store) GitHubUserToken(ctx context.Context, app string) (GitHubUserToken, bool, error) {
	t := GitHubUserToken{App: app}
	var expiresAt, updatedAt string
	err := s.db.QueryRowContext(ctx, `SELECT login, refresh_token, refresh_expires_at, updated_at
 FROM github_user_tokens WHERE app = ?`, app).Scan(&t.Login, &t.Refresh, &expiresAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return GitHubUserToken{}, false, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return GitHubUserToken{}, false, ctx.Err()
		}
		return GitHubUserToken{}, false, errors.New("store: could not read GitHub user token")
	}
	t.RefreshExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return GitHubUserToken{}, false, errors.New("store: invalid GitHub refresh expiry")
	}
	t.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return GitHubUserToken{}, false, errors.New("store: invalid GitHub token update time")
	}
	return t, true, nil
}

type InstallationRepo struct {
	FullName, App          string
	InstallationID         int64
	Account, DefaultBranch string
	Private                bool
}

func (s *Store) ReplaceInstallationRepos(ctx context.Context, app string, installationID int64, account string, repos []InstallationRepo) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	if _, err := tx.ExecContext(ctx, "DELETE FROM github_installation_repos WHERE app = ? AND installation_id = ?", app, installationID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, repo := range repos {
		if _, err := tx.ExecContext(ctx, `INSERT INTO github_installation_repos
 (full_name, app, installation_id, account, default_branch, private, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(full_name) DO UPDATE SET app=excluded.app, installation_id=excluded.installation_id,
 account=excluded.account, default_branch=excluded.default_branch, private=excluded.private, updated_at=excluded.updated_at`,
			strings.ToLower(repo.FullName), app, installationID, account, repo.DefaultBranch, repo.Private, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *Store) InstallationRepos(ctx context.Context) ([]InstallationRepo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT full_name, app, installation_id, account, default_branch, private
 FROM github_installation_repos ORDER BY full_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var repos []InstallationRepo
	for rows.Next() {
		var repo InstallationRepo
		if err := rows.Scan(&repo.FullName, &repo.App, &repo.InstallationID, &repo.Account, &repo.DefaultBranch, &repo.Private); err != nil {
			return nil, err
		}
		repos = append(repos, repo)
	}
	return repos, rows.Err()
}

func (s *Store) RecordDelivery(ctx context.Context, id, event, repo string) (bool, error) {
	fresh, err := insertDelivery(ctx, s.db, id, event, repo)
	if fresh && err == nil {
		s.notify()
	}
	return fresh, err
}

func insertDelivery(ctx context.Context, db executor, id, event, repo string) (bool, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO webhook_deliveries
 (delivery_id, received_at, event, repo) VALUES (?, ?, ?, ?) ON CONFLICT(delivery_id) DO NOTHING`,
		id, time.Now().UTC().Format(time.RFC3339Nano), event, strings.ToLower(repo))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}

// RecordDeliveryEvent commits the dedupe marker and audit event together.
// A failed write leaves the delivery eligible for redelivery.
func (s *Store) RecordDeliveryEvent(ctx context.Context, id, event string, e Event) (bool, error) {
	return s.recordDeliveryEvent(ctx, id, event, e, "")
}

// RevokeGitHubUserToken only removes the link for a fresh delivery, so a
// redelivery after the user has linked again cannot remove the new link.
func (s *Store) RevokeGitHubUserToken(ctx context.Context, app, deliveryID string) (bool, error) {
	const event = "github_app_authorization"
	e := Event{Kind: "github." + event, Summary: "GitHub authorization revoked for " + app}
	return s.recordDeliveryEvent(ctx, deliveryID, event, e, app)
}

func (s *Store) recordDeliveryEvent(ctx context.Context, id, event string, e Event, revokeApp string) (fresh bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer rollback(tx, &err)
	fresh, err = insertDelivery(ctx, tx, id, event, e.Subject)
	if err != nil || !fresh {
		return false, err
	}
	if revokeApp != "" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM github_user_tokens WHERE app = ?", revokeApp); err != nil {
			return false, err
		}
	}
	if _, err := insertEvent(ctx, tx, e); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.notify()
	return true, nil
}

func (s *Store) PruneDeliveries(ctx context.Context, olderThan time.Time) error {
	// UTC RFC3339Nano omits trailing fractional zeros. Removing Z lets a timestamp
	// with no fraction, or a shorter fractional prefix, sort before a longer one.
	cutoff := strings.TrimSuffix(olderThan.UTC().Format(time.RFC3339Nano), "Z")
	result, err := s.db.ExecContext(ctx, "DELETE FROM webhook_deliveries WHERE rtrim(received_at, 'Z') < ?", cutoff)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if count != 0 {
		s.notify()
	}
	return err
}
