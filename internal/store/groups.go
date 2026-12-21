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
	Key     string `json:"key" jsonschema:"Lowercase letters, digits and hyphens, such as gui-apps"`
	Title   string `json:"title" jsonschema:"Title, such as GUI apps"`
	Purpose string `json:"purpose" jsonschema:"What the members have in common. Saving replaces it: send the current purpose to keep it, or an empty string to clear it"`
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
	return membershipsIn(ctx, s.db, repo)
}

func membershipsIn(ctx context.Context, db querier, repo string) ([]membership, error) {
	q, args := "SELECT group_key, repo FROM group_members ORDER BY group_key, repo", []any{}
	if repo != "" {
		q, args = "SELECT group_key, repo FROM group_members WHERE repo=? ORDER BY group_key", []any{repo}
	}
	rows, err := db.QueryContext(ctx, q, args...)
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
	return groupsIn(ctx, s.db, "")
}

// readGroup reads one group with its members.
func readGroup(ctx context.Context, q querier, key string) (Group, error) {
	groups, err := groupsIn(ctx, q, key)
	if err != nil {
		return Group{}, err
	}
	if len(groups) == 0 {
		return Group{}, ErrNotFound
	}
	return groups[0], nil
}

// groupsIn reads every group, or only the one keyed key, with members.
func groupsIn(ctx context.Context, q querier, key string) ([]Group, error) {
	query, args := "SELECT key,title,purpose,created_at,updated_at FROM groups ORDER BY key", []any{}
	if key != "" {
		query, args = "SELECT key,title,purpose,created_at,updated_at FROM groups WHERE key=?", []any{key}
	}
	rows, err := q.QueryContext(ctx, query, args...)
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
	members, err := membershipsIn(ctx, q, "")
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
	// The result is read inside the write, so it is what this call
	// committed, whatever a concurrent write does next.
	var saved Group
	err := s.portfolioWrite(ctx, func(tx *sql.Tx) (Event, error) {
		now := stamp(time.Now())
		if _, err := tx.ExecContext(ctx, `INSERT INTO groups(key,title,purpose,created_at,updated_at) VALUES(?,?,?,?,?)
 ON CONFLICT(key) DO UPDATE SET title=excluded.title, purpose=excluded.purpose, updated_at=excluded.updated_at`,
			in.Key, in.Title, in.Purpose, now, now); err != nil {
			return Event{}, err
		}
		var err error
		if saved, err = readGroup(ctx, tx, in.Key); err != nil {
			return Event{}, err
		}
		return Event{Kind: "group", Subject: in.Key, Summary: "Saved group " + in.Key}, nil
	})
	if err != nil {
		return Group{}, err
	}
	return saved, nil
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

// SetGroupMembers replaces a group's members. Names are normalized, and a
// repository Frosty hasn't seen is registered with unset attributes, as other
// agent writes do. An unknown group is a ValidationError and changes
// nothing; an empty list empties the group.
func (s *Store) SetGroupMembers(ctx context.Context, key string, repos []string) (Group, error) {
	key = strings.TrimSpace(key)
	if err := validGroupKey(key); err != nil {
		return Group{}, &ValidationError{"group", "unknown group " + key}
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		full, err := repository(strings.TrimSpace(r))
		if err != nil {
			return Group{}, &ValidationError{"repos", "repository " + r + ": use owner/name"}
		}
		names = append(names, full)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	var saved Group // read inside the write, as SaveGroup does
	err := s.portfolioWrite(ctx, func(tx *sql.Tx) (Event, error) {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM groups WHERE key=?)", key).Scan(&exists); err != nil {
			return Event{}, err
		}
		if !exists {
			return Event{}, &ValidationError{"group", "unknown group " + key}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM group_members WHERE group_key=?", key); err != nil {
			return Event{}, err
		}
		for _, name := range names {
			if err := ensureRepository(ctx, tx, name); err != nil {
				return Event{}, err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO group_members(group_key, repo) VALUES(?,?)", key, name); err != nil {
				return Event{}, err
			}
		}
		var err error
		if saved, err = readGroup(ctx, tx, key); err != nil {
			return Event{}, err
		}
		return Event{Kind: "group", Subject: key, Summary: "Set members of group " + key}, nil
	})
	if err != nil {
		return Group{}, err
	}
	return saved, nil
}
