package store

import (
	"context"
	"time"
)

type Passkey struct {
	ID, Label, CredentialJSON string
	CreatedAt                 time.Time
	LastUsedAt                *time.Time
}

func (s *Store) Passkeys(ctx context.Context) ([]Passkey, error) {
	return collect(ctx, s, func(r scanner) (Passkey, error) {
		var k Passkey
		var last timestamp
		err := r.Scan(&k.ID, &k.Label, &k.CredentialJSON, (*timestamp)(&k.CreatedAt), &last)
		k.LastUsedAt = optionalTime(last)
		return k, err
	}, "SELECT id,label,credential_json,created_at,last_used_at FROM passkeys ORDER BY created_at")
}

func (s *Store) AddPasskey(ctx context.Context, k Passkey) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	if _, err = tx.ExecContext(ctx, "INSERT INTO passkeys(id,label,credential_json,created_at) VALUES(?,?,?,?)", k.ID, k.Label, k.CredentialJSON, stamp(time.Now())); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key='passkey_setup_hash'"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RemovePasskey(ctx context.Context, id string) error {
	return changed(s.db.ExecContext(ctx, "DELETE FROM passkeys WHERE id=?", id))
}
func (s *Store) UsePasskey(ctx context.Context, id, data string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE passkeys SET credential_json=?,last_used_at=? WHERE id=?", data, stamp(time.Now()), id))
}
