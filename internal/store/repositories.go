package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// ensureRepository registers a repository with unset attributes if it is new.
// It uses ON CONFLICT DO NOTHING rather than INSERT OR IGNORE, because OR IGNORE
// would also silently skip a row that fails the name CHECK.
func ensureRepository(ctx context.Context, q executor, fullName string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := q.ExecContext(ctx, `INSERT INTO repositories(full_name, created_at, updated_at) VALUES(?,?,?) ON CONFLICT(full_name) DO NOTHING`, fullName, now, now)
	return err
}

// Repository is one repository in Brian's portfolio. Only Brian sets its
// attributes, on the dashboard; agents can read them.
type Repository struct {
	FullName    string    `json:"full_name"`
	Purpose     string    `json:"purpose"`
	Criticality string    `json:"criticality"`
	Lifecycle   string    `json:"lifecycle"`
	Priority    string    `json:"priority"`
	Groups      []string  `json:"groups"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type RepositoryAttributes struct {
	Purpose, Criticality, Lifecycle, Priority string
}

// RepositoryChoices lists the allowed attribute values in display order.
type RepositoryChoices struct {
	Criticalities, Lifecycles, Priorities []string
}

const maxPurpose = 1000

const repositoryFields = "full_name,purpose,criticality,lifecycle,priority,created_at,updated_at"

func scanRepository(row interface{ Scan(...any) error }) (Repository, error) {
	var r Repository
	err := row.Scan(&r.FullName, &r.Purpose, &r.Criticality, &r.Lifecycle, &r.Priority, (*timestamp)(&r.CreatedAt), (*timestamp)(&r.UpdatedAt))
	r.Groups = []string{}
	return r, err
}

// Repositories lists every registered repository by name, each with its
// group keys in order.
func (s *Store) Repositories(ctx context.Context) ([]Repository, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+repositoryFields+" FROM repositories ORDER BY full_name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	repos := []Repository{}
	index := map[string]int{}
	for rows.Next() {
		r, err := scanRepository(rows)
		if err != nil {
			return nil, err
		}
		index[strings.ToLower(r.FullName)] = len(repos)
		repos = append(repos, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	members, err := s.memberships(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if i, ok := index[strings.ToLower(m.repo)]; ok {
			repos[i].Groups = append(repos[i].Groups, m.group)
		}
	}
	return repos, nil
}

// Repository reads one registered repository, or returns ErrNotFound.
func (s *Store) Repository(ctx context.Context, name string) (Repository, error) {
	full, err := repository(name)
	if err != nil {
		return Repository{}, err
	}
	return readRepository(ctx, s.db, full)
}

// RepositoryWithMemories reads a registered repository and what applies to
// it from one snapshot, so its groups and the routes of its memories agree.
func (s *Store) RepositoryWithMemories(ctx context.Context, name string) (r Repository, applies []AppliedMemory, err error) {
	full, err := repository(name)
	if err != nil {
		return Repository{}, nil, err
	}
	// Read-only begins a deferred transaction: a snapshot, without the write
	// lock every other store transaction takes.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Repository{}, nil, err
	}
	defer rollback(tx, &err)
	if r, err = readRepository(ctx, tx, full); err != nil {
		return Repository{}, nil, err
	}
	if applies, err = appliedMemories(ctx, tx, full); err != nil {
		return Repository{}, nil, err
	}
	return r, applies, nil
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readRepository(ctx context.Context, q querier, full string) (Repository, error) {
	r, err := scanRepository(q.QueryRowContext(ctx, "SELECT "+repositoryFields+" FROM repositories WHERE full_name=?", full))
	if errors.Is(err, sql.ErrNoRows) {
		return Repository{}, ErrNotFound
	} else if err != nil {
		return Repository{}, err
	}
	members, err := membershipsIn(ctx, q, full)
	if err != nil {
		return Repository{}, err
	}
	for _, m := range members {
		r.Groups = append(r.Groups, m.group)
	}
	return r, nil
}

// AddRepository registers a repository with unset attributes and records
// an event, in one transaction. It reports whether the repository was new;
// adding one that exists changes nothing and records nothing.
func (s *Store) AddRepository(ctx context.Context, name string) (Repository, bool, error) {
	full, err := repository(name)
	if err != nil {
		return Repository{}, false, err
	}
	added := false
	err = s.portfolioWrite(ctx, func(tx *sql.Tx) (Event, error) {
		now := time.Now().UTC().Format(time.RFC3339)
		res, err := tx.ExecContext(ctx, `INSERT INTO repositories(full_name, created_at, updated_at) VALUES(?,?,?) ON CONFLICT(full_name) DO NOTHING`, full, now, now)
		if err != nil {
			return Event{}, err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return Event{}, err
		}
		added = true
		return Event{Kind: "repository", Subject: full, Summary: "Added repository " + full}, nil
	})
	if err != nil {
		return Repository{}, false, err
	}
	r, err := s.Repository(ctx, full)
	return r, added, err
}

// portfolioWrite runs fn in a transaction and, when fn returns an event,
// records it in the same transaction, so a change is never kept without its
// audit row. Subscribers are told only after the commit.
func (s *Store) portfolioWrite(ctx context.Context, fn func(*sql.Tx) (Event, error)) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	event, err := fn(tx)
	if err != nil {
		return err
	}
	if event.Kind != "" {
		if _, err = insertEvent(ctx, tx, event); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err == nil && event.Kind != "" {
		s.notify()
	}
	return err
}

// SetRepositoryAttributes sets all four attributes of a registered
// repository. A value outside the lookup tables is a ValidationError and
// changes nothing.
func (s *Store) SetRepositoryAttributes(ctx context.Context, name string, a RepositoryAttributes) error {
	full, err := repository(name)
	if err != nil {
		return err
	}
	a.Purpose = strings.TrimSpace(a.Purpose)
	if utf8.RuneCountInString(a.Purpose) > maxPurpose {
		return &ValidationError{"purpose", "at most 1000 characters"}
	}
	return s.portfolioWrite(ctx, func(tx *sql.Tx) (Event, error) {
		return setAttributes(ctx, tx, full, a)
	})
}

func setAttributes(ctx context.Context, tx *sql.Tx, full string, a RepositoryAttributes) (Event, error) {
	if err := repositoryExists(ctx, tx, full); err != nil {
		return Event{}, err
	}
	for _, c := range []struct{ field, table, value string }{
		{"criticality", "repository_criticalities", a.Criticality},
		{"lifecycle", "repository_lifecycles", a.Lifecycle},
		{"priority", "repository_priorities", a.Priority},
	} {
		var ok bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+c.table+" WHERE value=?)", c.value).Scan(&ok); err != nil {
			return Event{}, err
		}
		if !ok {
			return Event{}, &ValidationError{c.field, "unknown value"}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE repositories SET purpose=?, criticality=?, lifecycle=?, priority=?, updated_at=? WHERE full_name=?`,
		a.Purpose, a.Criticality, a.Lifecycle, a.Priority, stamp(time.Now()), full); err != nil {
		return Event{}, err
	}
	return Event{Kind: "repository", Subject: full, Summary: "Set attributes of " + full}, nil
}

func repositoryExists(ctx context.Context, tx *sql.Tx, full string) error {
	var ok bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM repositories WHERE full_name=?)", full).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// RepositoryChoices reads the allowed attribute values in position order.
func (s *Store) RepositoryChoices(ctx context.Context) (RepositoryChoices, error) {
	var c RepositoryChoices
	for _, l := range []struct {
		table string
		into  *[]string
	}{{"repository_criticalities", &c.Criticalities}, {"repository_lifecycles", &c.Lifecycles}, {"repository_priorities", &c.Priorities}} {
		rows, err := s.db.QueryContext(ctx, "SELECT value FROM "+l.table+" ORDER BY position")
		if err != nil {
			return RepositoryChoices{}, err
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				return RepositoryChoices{}, err
			}
			*l.into = append(*l.into, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return RepositoryChoices{}, err
		}
	}
	return c, nil
}
