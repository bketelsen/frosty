package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/redact"
)

// Scope kinds of a memory.
const (
	scopeOrg        = "org"
	scopeGroup      = "group"
	scopeRepository = "repository"
)

// MemoryScope says where a memory applies: to the whole organization, to a
// group of repositories, or to one repository.
type MemoryScope struct {
	Kind  string `json:"kind" jsonschema:"org, group or repository"`
	Group string `json:"group,omitempty" jsonschema:"Group key, for a group scope"`
	Repo  string `json:"repo,omitempty" jsonschema:"owner/name, for a repository scope"`
}

// Memory is a typed piece of knowledge: a decision, principle, goal,
// question, aspiration or fact. It is never deleted. It ends by being
// retired, superseded by another memory, or promoted to an initiative.
type Memory struct {
	ID           int64         `json:"id"`
	Type         string        `json:"type"`
	Title        string        `json:"title"`
	Body         string        `json:"body"`
	Rationale    string        `json:"rationale"`
	Source       string        `json:"source"`
	Status       string        `json:"status"`
	RevisitWhen  string        `json:"revisit_when"`
	SupersededBy int64         `json:"superseded_by,omitempty"`
	PromotedTo   string        `json:"promoted_to,omitempty"`
	EndedReason  string        `json:"ended_reason,omitempty"`
	EndedAt      time.Time     `json:"ended_at,omitzero"`
	Scopes       []MemoryScope `json:"scopes"`
	CreatedAt    time.Time     `json:"created_at"`
	UpdatedAt    time.Time     `json:"updated_at"`
}

type MemoryInput struct {
	Type        string        `json:"type" jsonschema:"decision, principle or goal (only from Brian's own words), or question, aspiration or fact"`
	Title       string        `json:"title" jsonschema:"Title"`
	Body        string        `json:"body,omitempty" jsonschema:"What the memory says"`
	Rationale   string        `json:"rationale,omitempty" jsonschema:"Why, when known"`
	Source      string        `json:"source" jsonschema:"Where it came from; for a decision, principle or goal, when and where Brian said it"`
	RevisitWhen string        `json:"revisit_when,omitempty" jsonschema:"A concrete condition for revisiting it"`
	Scopes      []MemoryScope `json:"scopes,omitempty" jsonschema:"Where it applies: one org scope, or groups and repositories. Required for a new memory; a replacement without scopes keeps the old memory's."`
}

// AppliedMemory is a memory that applies to a repository, with every route
// by which it does: the org, the repository itself, or a group the
// repository belongs to.
type AppliedMemory struct {
	Memory
	Via []MemoryScope `json:"via"`
}

// memoryFields reads a memory row aliased m, with its scopes as JSON.
const memoryFields = `m.id,m.type,m.title,m.body,m.rationale,m.source,m.status,m.revisit_when,
 coalesce(m.superseded_by,0),coalesce(m.promoted_to,''),m.ended_reason,m.ended_at,m.created_at,m.updated_at,
 (SELECT json_group_array(json_object('kind',kind,'group',group_key,'repo',repo)) FROM memory_scopes WHERE memory_id=m.id)`

func memoryDest(m *Memory, scopes *string) []any {
	return []any{&m.ID, &m.Type, &m.Title, &m.Body, &m.Rationale, &m.Source, &m.Status, &m.RevisitWhen,
		&m.SupersededBy, &m.PromotedTo, &m.EndedReason, (*timestamp)(&m.EndedAt), (*timestamp)(&m.CreatedAt), (*timestamp)(&m.UpdatedAt), scopes}
}

func decodeScopes(m *Memory, data string) error {
	scopes, err := decodeScopeList(data)
	if err != nil {
		return fmt.Errorf("memory %d scopes: %w", m.ID, err)
	}
	m.Scopes = scopes
	return nil
}

// decodeScopeList reads the JSON array a scopes subquery returns, sorted.
// It is never nil, so an unscoped record shows an empty list.
func decodeScopeList(data string) ([]MemoryScope, error) {
	scopes := []MemoryScope{}
	if data == "" {
		return scopes, nil
	}
	if err := json.Unmarshal([]byte(data), &scopes); err != nil {
		return nil, err
	}
	sortScopes(scopes)
	return scopes, nil
}

// scopesJSON is the subquery that returns an owner's scopes as a JSON array,
// for a row whose key is the column expression keyExpr.
func scopesJSON(o scopeOwner, keyExpr string) string {
	return "(SELECT json_group_array(json_object('kind',kind,'group',group_key,'repo',repo)) FROM " + o.table + " WHERE " + o.column + "=" + keyExpr + ")"
}

// scopeKeys is the subquery that returns an owner's scope keys as text, for
// SearchMemory.
func scopeKeys(o scopeOwner, keyExpr string) string {
	return "(SELECT group_concat(coalesce(repo,group_key,kind),' ') FROM " + o.table + " WHERE " + o.column + "=" + keyExpr + ")"
}

func scopeRank(kind string) int {
	switch kind {
	case scopeOrg:
		return 0
	case scopeGroup:
		return 1
	}
	return 2
}

// sortScopes orders scopes org first, then groups by key, then repositories
// by name.
func sortScopes(scopes []MemoryScope) {
	slices.SortFunc(scopes, func(a, b MemoryScope) int {
		return cmp.Or(cmp.Compare(scopeRank(a.Kind), scopeRank(b.Kind)), cmp.Compare(a.Group, b.Group), cmp.Compare(a.Repo, b.Repo))
	})
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readMemory(ctx context.Context, q rowQuerier, id int64) (Memory, error) {
	var m Memory
	var scopes string
	err := q.QueryRowContext(ctx, "SELECT "+memoryFields+" FROM memories m WHERE m.id=?", id).Scan(memoryDest(&m, &scopes)...)
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	if err != nil {
		return Memory{}, err
	}
	if err := decodeScopes(&m, scopes); err != nil {
		return Memory{}, err
	}
	return m, nil
}

// Memory reads one memory with its scopes.
func (s *Store) Memory(ctx context.Context, id int64) (Memory, error) {
	return readMemory(ctx, s.db, id)
}

// memoryWrite runs fn in one transaction, records the event fn describes in
// the same transaction, and returns the memory whose id fn returns, as
// committed.
func (s *Store) memoryWrite(ctx context.Context, fn func(*sql.Tx) (int64, Event, error)) (m Memory, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, err
	}
	defer rollback(tx, &err)
	id, event, err := fn(tx)
	if err != nil {
		return Memory{}, err
	}
	event.Kind, event.Summary = "memory.memory", redact.Scrub(event.Summary)
	if _, err = insertEvent(ctx, tx, event); err != nil {
		return Memory{}, err
	}
	if m, err = readMemory(ctx, tx, id); err != nil {
		return Memory{}, err
	}
	if err = tx.Commit(); err != nil {
		return Memory{}, err
	}
	s.notify()
	return m, nil
}

// normalizeScopes checks the shape of each scope, normalizes repository
// names, and drops duplicates. It doesn't read the database.
func normalizeScopes(scopes []MemoryScope) ([]MemoryScope, error) {
	if len(scopes) == 0 {
		return nil, &ValidationError{"scopes", "a memory needs at least one scope: org, a group or a repository"}
	}
	out := make([]MemoryScope, 0, len(scopes))
	org := false
	for _, sc := range scopes {
		sc = MemoryScope{Kind: strings.TrimSpace(sc.Kind), Group: strings.TrimSpace(sc.Group), Repo: strings.TrimSpace(sc.Repo)}
		switch sc.Kind {
		case scopeOrg:
			if sc.Group != "" || sc.Repo != "" {
				return nil, &ValidationError{"scopes", "an org scope names no group or repository"}
			}
			org = true
		case scopeGroup:
			if sc.Repo != "" {
				return nil, &ValidationError{"scopes", "a group scope names no repository"}
			}
			if err := validGroupKey(sc.Group); err != nil {
				return nil, &ValidationError{"scopes", "unknown group " + sc.Group}
			}
		case scopeRepository:
			if sc.Group != "" {
				return nil, &ValidationError{"scopes", "a repository scope names no group"}
			}
			full, err := repository(sc.Repo)
			if err != nil {
				return nil, &ValidationError{"scopes", "repository " + sc.Repo + ": use owner/name"}
			}
			sc.Repo = full
		default:
			return nil, &ValidationError{"scopes", "unknown scope kind " + sc.Kind + "; use org, group or repository"}
		}
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	if org && len(out) > 1 {
		return nil, &ValidationError{"scopes", "an org scope can't be combined with group or repository scopes"}
	}
	sortScopes(out)
	return out, nil
}

// scopeOwner names a scope table and its owner column. Memories, findings
// and initiatives share one scope shape (migrations 0020 and 0022).
type scopeOwner struct{ noun, table, column string }

var (
	memoryOwner     = scopeOwner{"memory", "memory_scopes", "memory_id"}
	findingOwner    = scopeOwner{"finding", "finding_scopes", "finding_key"}
	initiativeOwner = scopeOwner{"initiative", "initiative_scopes", "initiative_key"}
)

// setScopes replaces an owner's scopes, in the caller's transaction. Every
// scope write goes through it. When required, an owner never ends up with
// no scope; otherwise an empty list clears them. A repository scope
// registers the repository, as other agent writes do; a group must already
// exist.
func setScopes(ctx context.Context, tx *sql.Tx, o scopeOwner, key any, scopes []MemoryScope, required bool) error {
	if len(scopes) == 0 {
		if required {
			return &ValidationError{"scopes", "a " + o.noun + " needs at least one scope: org, a group or a repository"}
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM "+o.table+" WHERE "+o.column+"=?", key)
		return err
	}
	scopes, err := normalizeScopes(scopes)
	if err != nil {
		return err
	}
	for _, sc := range scopes {
		switch sc.Kind {
		case scopeGroup:
			var ok bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM groups WHERE key=?)", sc.Group).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return &ValidationError{"scopes", "unknown group " + sc.Group}
			}
		case scopeRepository:
			if err := ensureRepository(ctx, tx, sc.Repo); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+o.table+" WHERE "+o.column+"=?", key); err != nil {
		return err
	}
	for _, sc := range scopes {
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+o.table+"("+o.column+",kind,group_key,repo) VALUES(?,?,nullif(?,''),nullif(?,''))",
			key, sc.Kind, sc.Group, sc.Repo); err != nil {
			return err
		}
	}
	return nil
}

func insertMemory(ctx context.Context, tx *sql.Tx, in MemoryInput) (int64, error) {
	in.Type, in.Title, in.Source, in.RevisitWhen = strings.TrimSpace(in.Type), strings.TrimSpace(in.Title), strings.TrimSpace(in.Source), strings.TrimSpace(in.RevisitWhen)
	if err := required("title", in.Title, "source", in.Source); err != nil {
		return 0, err
	}
	var known bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM memory_types WHERE value=?)", in.Type).Scan(&known); err != nil {
		return 0, err
	}
	if !known {
		return 0, &ValidationError{"type", "unknown type " + in.Type + "; use decision, principle, goal, question, aspiration or fact"}
	}
	now := stamp(time.Now())
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO memories(type,title,body,rationale,source,revisit_when,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?) RETURNING id`, in.Type, in.Title, in.Body, in.Rationale, in.Source, in.RevisitWhen, now, now).Scan(&id); err != nil {
		return 0, err
	}
	return id, setScopes(ctx, tx, memoryOwner, id, in.Scopes, true)
}

func memoryEvent(id int64, summary string) Event {
	return Event{Subject: strconv.FormatInt(id, 10), Summary: summary}
}

// SaveMemory records a new active memory with its scopes.
func (s *Store) SaveMemory(ctx context.Context, in MemoryInput) (Memory, error) {
	return s.memoryWrite(ctx, func(tx *sql.Tx) (int64, Event, error) {
		id, err := insertMemory(ctx, tx, in)
		return id, memoryEvent(id, fmt.Sprintf("Saved memory %d", id)), err
	})
}

// memoryStatus reads a memory's status; an unknown id is ErrNotFound.
func memoryStatus(ctx context.Context, tx *sql.Tx, id int64) (string, error) {
	var status string
	err := tx.QueryRowContext(ctx, "SELECT status FROM memories WHERE id=?", id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return status, err
}

// requireActive refuses a memory that has already ended.
func requireActive(ctx context.Context, tx *sql.Tx, id int64) error {
	status, err := memoryStatus(ctx, tx, id)
	if err != nil {
		return err
	}
	if status != "active" {
		return &ValidationError{"status", fmt.Sprintf("memory %d is %s, not active", id, status)}
	}
	return nil
}

// SetMemoryScopes corrects where a memory applies, without superseding it.
// Changing what a memory says is a supersede.
func (s *Store) SetMemoryScopes(ctx context.Context, id int64, scopes []MemoryScope) (Memory, error) {
	return s.memoryWrite(ctx, func(tx *sql.Tx) (int64, Event, error) {
		if _, err := memoryStatus(ctx, tx, id); err != nil {
			return 0, Event{}, err
		}
		if err := setScopes(ctx, tx, memoryOwner, id, scopes, true); err != nil {
			return 0, Event{}, err
		}
		_, err := tx.ExecContext(ctx, "UPDATE memories SET updated_at=? WHERE id=?", stamp(time.Now()), id)
		return id, memoryEvent(id, fmt.Sprintf("Rescoped memory %d", id)), err
	})
}

// RetireMemory ends an active memory that no longer holds. The reason is
// required.
func (s *Store) RetireMemory(ctx context.Context, id int64, reason string) (Memory, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Memory{}, &ValidationError{"reason", "required"}
	}
	return s.memoryWrite(ctx, func(tx *sql.Tx) (int64, Event, error) {
		if err := requireActive(ctx, tx, id); err != nil {
			return 0, Event{}, err
		}
		now := stamp(time.Now())
		_, err := tx.ExecContext(ctx, "UPDATE memories SET status='retired',ended_reason=?,ended_at=?,updated_at=? WHERE id=? AND status='active'",
			reason, now, now, id)
		return id, memoryEvent(id, fmt.Sprintf("Retired memory %d", id)), err
	})
}

// SupersedeMemory replaces an active memory with a new one, in one
// transaction, and returns the new one. The old memory stays, with status
// superseded and a pointer to its replacement. With no scopes in the input,
// the replacement takes the old memory's scopes.
func (s *Store) SupersedeMemory(ctx context.Context, id int64, in MemoryInput, reason string) (Memory, error) {
	return s.memoryWrite(ctx, func(tx *sql.Tx) (int64, Event, error) {
		if err := requireActive(ctx, tx, id); err != nil {
			return 0, Event{}, err
		}
		if len(in.Scopes) == 0 {
			old, err := readMemory(ctx, tx, id)
			if err != nil {
				return 0, Event{}, err
			}
			in.Scopes = old.Scopes
		}
		next, err := insertMemory(ctx, tx, in)
		if err != nil {
			return 0, Event{}, err
		}
		now := stamp(time.Now())
		_, err = tx.ExecContext(ctx, "UPDATE memories SET status='superseded',superseded_by=?,ended_reason=?,ended_at=?,updated_at=? WHERE id=? AND status='active'",
			next, strings.TrimSpace(reason), now, now, id)
		return next, memoryEvent(id, fmt.Sprintf("Superseded memory %d with %d", id, next)), err
	})
}

// PromoteMemory ends an active memory by turning it into work: it points at
// an existing initiative.
func (s *Store) PromoteMemory(ctx context.Context, id int64, initiative, reason string) (Memory, error) {
	// The key is used as given: SaveInitiative stores keys unchanged.
	if strings.TrimSpace(initiative) == "" {
		return Memory{}, &ValidationError{"initiative", "required"}
	}
	return s.memoryWrite(ctx, func(tx *sql.Tx) (int64, Event, error) {
		if err := requireActive(ctx, tx, id); err != nil {
			return 0, Event{}, err
		}
		var ok bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM initiatives WHERE key=?)", initiative).Scan(&ok); err != nil {
			return 0, Event{}, err
		}
		if !ok {
			return 0, Event{}, &ValidationError{"initiative", "unknown initiative " + initiative}
		}
		now := stamp(time.Now())
		_, err := tx.ExecContext(ctx, "UPDATE memories SET status='promoted',promoted_to=?,ended_reason=?,ended_at=?,updated_at=? WHERE id=? AND status='active'",
			initiative, strings.TrimSpace(reason), now, now, id)
		return id, memoryEvent(id, fmt.Sprintf("Promoted memory %d to %s", id, initiative)), err
	})
}

// MemoriesFor answers "what applies to this repository?": the active
// memories scoped to the org, to the repository, or to a group it belongs
// to. Each appears once, with every route in Via, ordered by type (decision,
// principle, goal, question, aspiration, fact) and then newest first. An
// unregistered repository is ErrNotFound.
func (s *Store) MemoriesFor(ctx context.Context, repo string) ([]AppliedMemory, error) {
	full, err := repository(repo)
	if err != nil {
		return nil, err
	}
	var registered bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM repositories WHERE full_name=?)", full).Scan(&registered); err != nil {
		return nil, err
	}
	if !registered {
		return nil, ErrNotFound
	}
	return appliedMemories(ctx, s.db, full)
}

// appliedMemories runs the what-applies query for a registered repository.
func appliedMemories(ctx context.Context, q querier, full string) ([]AppliedMemory, error) {
	rows, err := q.QueryContext(ctx, `WITH routes(memory_id,kind,group_key,repo) AS (
 SELECT memory_id,'org','','' FROM memory_scopes WHERE kind='org'
 UNION ALL SELECT memory_id,'repository','',repo FROM memory_scopes WHERE kind='repository' AND repo=?1
 UNION ALL SELECT ms.memory_id,'group',ms.group_key,'' FROM memory_scopes ms JOIN group_members gm ON gm.group_key=ms.group_key
  WHERE ms.kind='group' AND gm.repo=?1)
 SELECT `+memoryFields+`,r.kind,r.group_key,r.repo
 FROM routes r JOIN memories m ON m.id=r.memory_id JOIN memory_types t ON t.value=m.type
 WHERE m.status='active'
 ORDER BY t.position,m.created_at DESC,m.id DESC,CASE r.kind WHEN 'org' THEN 0 WHEN 'group' THEN 1 ELSE 2 END,r.group_key,r.repo`, full)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppliedMemory{}
	for rows.Next() {
		var a AppliedMemory
		var scopes string
		var via MemoryScope
		if err := rows.Scan(append(memoryDest(&a.Memory, &scopes), &via.Kind, &via.Group, &via.Repo)...); err != nil {
			return nil, err
		}
		if n := len(out); n > 0 && out[n-1].ID == a.ID {
			out[n-1].Via = append(out[n-1].Via, via)
			continue
		}
		if err := decodeScopes(&a.Memory, scopes); err != nil {
			return nil, err
		}
		a.Via = []MemoryScope{via}
		out = append(out, a)
	}
	return out, rows.Err()
}
