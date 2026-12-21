package store

import (
	"context"
	"database/sql"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Group is a named set of repositories, such as GUI apps or Go apps. A
// repository can be in several groups.
type Group struct {
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Purpose   string    `json:"purpose"`
	Members   []string  `json:"members"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type GroupInput struct {
	Key, Title, Purpose string
}

// groupKey matches the groups.key CHECK in migration 0019.
var groupKey = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func validGroupKey(key string) error {
	if !groupKey.MatchString(key) {
		return &ValidationError{"key", "use lowercase letters, digits and hyphens, starting with a letter or digit"}
	}
	return nil
}

type membership struct{ group, repo string }

// memberships lists group memberships ordered by group key, for one
// repository or, when repo is empty, for all.
func (s *Store) memberships(ctx context.Context, repo string) ([]membership, error) {
	q, args := "SELECT group_key, repo FROM group_members ORDER BY group_key, repo", []any{}
	if repo != "" {
		q, args = "SELECT group_key, repo FROM group_members WHERE repo=? ORDER BY group_key", []any{repo}
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []membership
	for rows.Next() {
		var m membership
		if err := rows.Scan(&m.group, &m.repo); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Groups lists every group by key, each with its members in order.
func (s *Store) Groups(ctx context.Context) ([]Group, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key,title,purpose,created_at,updated_at FROM groups ORDER BY key")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := []Group{}
	index := map[string]int{}
	for rows.Next() {
		g := Group{Members: []string{}}
		if err := rows.Scan(&g.Key, &g.Title, &g.Purpose, (*timestamp)(&g.CreatedAt), (*timestamp)(&g.UpdatedAt)); err != nil {
			return nil, err
		}
		index[g.Key] = len(groups)
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	members, err := s.memberships(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if i, ok := index[m.group]; ok {
			groups[i].Members = append(groups[i].Members, m.repo)
		}
	}
	return groups, nil
}

// SaveGroup creates a group, or updates the title and purpose of an existing
// one.
func (s *Store) SaveGroup(ctx context.Context, in GroupInput) (Group, error) {
	in.Key, in.Title, in.Purpose = strings.TrimSpace(in.Key), strings.TrimSpace(in.Title), strings.TrimSpace(in.Purpose)
	if err := validGroupKey(in.Key); err != nil {
		return Group{}, err
	}
	if err := required("title", in.Title); err != nil {
		return Group{}, err
	}
	if utf8.RuneCountInString(in.Title) > 100 {
		return Group{}, &ValidationError{"title", "at most 100 characters"}
	}
	if utf8.RuneCountInString(in.Purpose) > maxPurpose {
		return Group{}, &ValidationError{"purpose", "at most 1000 characters"}
	}
	err := s.portfolioWrite(ctx, func(tx *sql.Tx) (Event, error) {
		now := stamp(time.Now())
		if _, err := tx.ExecContext(ctx, `INSERT INTO groups(key,title,purpose,created_at,updated_at) VALUES(?,?,?,?,?)
 ON CONFLICT(key) DO UPDATE SET title=excluded.title, purpose=excluded.purpose, updated_at=excluded.updated_at`,
			in.Key, in.Title, in.Purpose, now, now); err != nil {
			return Event{}, err
		}
		return Event{Kind: "group", Subject: in.Key, Summary: "Saved group " + in.Key}, nil
	})
	if err != nil {
		return Group{}, err
	}
	groups, err := s.Groups(ctx)
	if err != nil {
		return Group{}, err
	}
	for _, g := range groups {
		if g.Key == in.Key {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

// SetRepositoryGroups replaces a registered repository's group memberships.
// An unknown group key is a ValidationError and changes nothing; an empty
// list removes every membership.
func (s *Store) SetRepositoryGroups(ctx context.Context, repo string, keys []string) error {
	full, err := repository(repo)
	if err != nil {
		return err
	}
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	for _, k := range keys {
		if err := validGroupKey(k); err != nil {
			return &ValidationError{"groups", "unknown group " + k}
		}
	}
	return s.portfolioWrite(ctx, func(tx *sql.Tx) (Event, error) {
		if err := repositoryExists(ctx, tx, full); err != nil {
			return Event{}, err
		}
		for _, k := range keys {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM groups WHERE key=?)", k).Scan(&exists); err != nil {
				return Event{}, err
			}
			if !exists {
				return Event{}, &ValidationError{"groups", "unknown group " + k}
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM group_members WHERE repo=?", full); err != nil {
			return Event{}, err
		}
		for _, k := range keys {
			if _, err := tx.ExecContext(ctx, "INSERT INTO group_members(group_key, repo) VALUES(?,?)", k, full); err != nil {
				return Event{}, err
			}
		}
		return Event{Kind: "repository", Subject: full, Summary: "Set groups of " + full}, nil
	})
}
