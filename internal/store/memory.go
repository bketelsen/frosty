package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/ghrepo"
	"github.com/bketelsen/frosty/internal/redact"
)

var ErrNotFound = errors.New("store: not found")

type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

func required(pairs ...string) error {
	for i := 0; i < len(pairs); i += 2 {
		if strings.TrimSpace(pairs[i+1]) == "" {
			return &ValidationError{pairs[i], "required"}
		}
	}
	return nil
}

func statusOK(status string, allowed ...string) error {
	if status != "" && !slices.Contains(allowed, status) {
		return &ValidationError{"status", "expected " + strings.Join(allowed, ", ")}
	}
	return nil
}

func repository(repo string) (string, error) {
	r, err := ghrepo.Normalize(repo)
	if err != nil {
		return "", &ValidationError{"repo", "invalid repository name"}
	}
	return r, nil
}

// Fixed fractional precision keeps RFC3339Nano timestamps sortable in SQLite.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

type timestamp time.Time

func (t *timestamp) Scan(src any) error {
	s, ok := src.(string)
	if !ok {
		return errors.New("invalid timestamp")
	}
	if s == "" {
		*t = timestamp{}
		return nil
	}
	v, err := time.Parse(time.RFC3339Nano, s)
	*t = timestamp(v)
	return err
}

type scanner interface{ Scan(...any) error }

func one[T any](row *sql.Row, scan func(scanner) (T, error)) (T, error) {
	v, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return v, err
}

func collect[T any](ctx context.Context, s *Store, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func saved[T any](s *Store, row *sql.Row, scan func(scanner) (T, error)) (T, error) {
	v, err := one(row, scan)
	if err == nil {
		s.notify()
	}
	return v, err
}

func (s *Store) change(ctx context.Context, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	s.notify()
	return nil
}

type Watch struct {
	Repo        string    `json:"repo"`
	Enabled     bool      `json:"enabled"`
	EveryHours  int       `json:"every_hours"`
	MinPRs      int       `json:"min_prs"`
	MinFailures int       `json:"min_failures"`
	LastSuccess time.Time `json:"last_success"`
	NextDue     time.Time `json:"next_due"`
	Attention   string    `json:"attention"`
	Error       string    `json:"error"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type WatchInput struct {
	Repo        string `json:"repo" jsonschema:"GitHub owner/repo"`
	Enabled     *bool  `json:"enabled,omitempty" jsonschema:"Enabled"`
	EveryHours  *int   `json:"every_hours,omitempty" jsonschema:"Hours between collections"`
	MinPRs      *int   `json:"min_prs,omitempty" jsonschema:"Open PR threshold, zero disables"`
	MinFailures *int   `json:"min_failures,omitempty" jsonschema:"Failing workflow threshold, zero disables"`
}

type Snapshot struct {
	ID              string    `json:"id"`
	Repo            string    `json:"repo"`
	DefaultBranch   string    `json:"default_branch"`
	State           string    `json:"state"`
	URL             string    `json:"url"`
	ObservedAt      time.Time `json:"observed_at"`
	Issues          int       `json:"issues"`
	PullRequests    int       `json:"pull_requests"`
	Runs            int       `json:"runs"`
	FailedWorkflows int       `json:"failed_workflows"`
	MoreOpen        bool      `json:"more_open"`
	MoreRuns        bool      `json:"more_runs"`
}

type SnapshotItem struct {
	Kind       string    `json:"kind"`
	Ref        string    `json:"ref"`
	URL        string    `json:"url"`
	Title      string    `json:"title"`
	State      string    `json:"state"`
	Branch     string    `json:"branch"`
	SHA        string    `json:"sha"`
	Conclusion string    `json:"conclusion"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Finding struct {
	Key         string        `json:"key"`
	Scopes      []MemoryScope `json:"scopes"`
	Title       string        `json:"title"`
	Problem     string        `json:"problem"`
	SourceURL   string        `json:"source_url"`
	Status      string        `json:"status"`
	DeferReason string        `json:"defer_reason"`
	RevisitWhen string        `json:"revisit_when"`
	Resolution  string        `json:"resolution"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
	// FixedBy lists the PRs that fixed it, as owner/repo#N.
	FixedBy []string `json:"fixed_by"`
}

type FindingInput struct {
	Key       string        `json:"key,omitempty" jsonschema:"Stable record key"`
	Repo      string        `json:"repo,omitempty" jsonschema:"Shorthand for one repository scope (owner/repo); give this or scopes"`
	Scopes    []MemoryScope `json:"scopes,omitempty" jsonschema:"Where it applies: one org scope, or groups and repositories. A new finding needs scopes or repo; an update without either keeps them"`
	Title     string        `json:"title" jsonschema:"Title"`
	Problem   string        `json:"problem" jsonschema:"Problem"`
	SourceURL string        `json:"source_url,omitempty" jsonschema:"Source url"`
	Status    string        `json:"status,omitempty" jsonschema:"open, in_progress, resolved or dismissed"`
}

type Initiative struct {
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Summary   string    `json:"summary"`
	DoneWhen  string    `json:"done_when"`
	Status    string    `json:"status"`
	Position  int       `json:"position"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Scopes is empty for an unscoped initiative.
	Scopes []MemoryScope `json:"scopes"`
	// BlockedBy lists the keys of findings that block it.
	BlockedBy []string `json:"blocked_by"`
}

type InitiativeInput struct {
	Key      string `json:"key" jsonschema:"Stable record key"`
	Title    string `json:"title" jsonschema:"Title"`
	Summary  string `json:"summary" jsonschema:"Summary"`
	DoneWhen string `json:"done_when" jsonschema:"How to verify the outcome"`
	Status   string `json:"status,omitempty" jsonschema:"proposed, active, done or dropped"`
	Position *int   `json:"position,omitempty" jsonschema:"Sort order"`
	// Scopes: nil keeps them, an empty list clears them.
	Scopes []MemoryScope `json:"scopes,omitempty" jsonschema:"Where it applies: one org scope, or groups and repositories. Omit to keep the current scopes; an empty list leaves it unscoped"`
	// BlockedBy: nil keeps the blockers, an empty list clears them.
	BlockedBy []string `json:"blocked_by,omitempty" jsonschema:"Keys of the findings that block it. Omit to keep the current ones; an empty list clears them"`
}

type Milestone struct {
	Key           string    `json:"key"`
	Initiative    string    `json:"initiative"`
	Title         string    `json:"title"`
	Acceptance    string    `json:"acceptance"`
	Evidence      string    `json:"evidence"`
	Status        string    `json:"status"`
	Prerequisites []string  `json:"prerequisites"`
	Position      int       `json:"position"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type MilestoneInput struct {
	Key           string   `json:"key" jsonschema:"Stable record key"`
	Initiative    string   `json:"initiative" jsonschema:"Parent initiative key"`
	Title         string   `json:"title" jsonschema:"Title"`
	Acceptance    string   `json:"acceptance" jsonschema:"Acceptance"`
	Evidence      string   `json:"evidence,omitempty" jsonschema:"Evidence"`
	Status        string   `json:"status,omitempty" jsonschema:"planned, in_progress, done or dropped"`
	Prerequisites []string `json:"prerequisites,omitempty" jsonschema:"Keys of the milestones that must be done first. Omit to keep the current ones; an empty list clears them"`
	Position      *int     `json:"position,omitempty" jsonschema:"Sort order"`
}

type Plan struct {
	Initiative Initiative  `json:"initiative"`
	Milestones []Milestone `json:"milestones"`
}

type MemoryHit struct {
	Ref     string `json:"ref"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
}

const watchFields = "repo, enabled, every_hours, min_prs, min_failures, last_success, next_due, attention, error, updated_at"

func scanWatch(r scanner) (Watch, error) {
	var w Watch
	err := r.Scan(&w.Repo, &w.Enabled, &w.EveryHours, &w.MinPRs, &w.MinFailures, (*timestamp)(&w.LastSuccess), (*timestamp)(&w.NextDue), &w.Attention, &w.Error, (*timestamp)(&w.UpdatedAt))
	return w, err
}

func (s *Store) SaveWatch(ctx context.Context, in WatchInput) (Watch, error) {
	repo, err := repository(in.Repo)
	if err != nil {
		return Watch{}, err
	}
	if in.EveryHours != nil && (*in.EveryHours < 1 || *in.EveryHours > int((1<<63-1)/time.Hour)) {
		return Watch{}, &ValidationError{"every_hours", "invalid interval"}
	}
	if in.MinPRs != nil && *in.MinPRs < 0 {
		return Watch{}, &ValidationError{"min_prs", "must be nonnegative"}
	}
	if in.MinFailures != nil && *in.MinFailures < 0 {
		return Watch{}, &ValidationError{"min_failures", "must be nonnegative"}
	}
	if err = ensureRepository(ctx, s.db, repo); err != nil {
		return Watch{}, err
	}
	return saved(s, s.db.QueryRowContext(ctx, `INSERT INTO watches(repo,enabled,every_hours,min_prs,min_failures,updated_at)
 VALUES(?1,coalesce(?2,1),coalesce(?3,1),coalesce(?4,1),coalesce(?5,1),?6)
 ON CONFLICT(repo) DO UPDATE SET enabled=coalesce(?2,enabled),every_hours=coalesce(?3,every_hours),
 min_prs=coalesce(?4,min_prs),min_failures=coalesce(?5,min_failures),updated_at=?6 RETURNING `+watchFields,
		repo, in.Enabled, in.EveryHours, in.MinPRs, in.MinFailures, stamp(time.Now())), scanWatch)
}

func (s *Store) Watches(ctx context.Context) ([]Watch, error) {
	return collect(ctx, s, scanWatch, "SELECT "+watchFields+" FROM watches ORDER BY repo")
}

func (s *Store) DueWatches(ctx context.Context, now time.Time) ([]Watch, error) {
	return collect(ctx, s, scanWatch, "SELECT "+watchFields+" FROM watches WHERE enabled AND next_due<=? ORDER BY coalesce((SELECT max(v.queued_at) FROM dependabot_vets v WHERE v.repo=watches.repo),''), repo", stamp(now))
}

func (s *Store) UpdateWatchResult(ctx context.Context, repo string, lastSuccess, nextDue time.Time, attention, errText string) error {
	return s.change(ctx, `UPDATE watches SET last_success=?,next_due=?,attention=?,error=?,updated_at=? WHERE repo=?`, stamp(lastSuccess), stamp(nextDue), attention, errText, stamp(time.Now()), repo)
}

func (s *Store) SaveSnapshot(ctx context.Context, snap Snapshot, items []SnapshotItem) (err error) {
	repo, err := repository(snap.Repo)
	if err != nil {
		return err
	}
	snap.Repo = repo
	snap.ObservedAt = snap.ObservedAt.UTC()
	items = slices.Clone(items)
	for i := range items {
		items[i].UpdatedAt = items[i].UpdatedAt.UTC()
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	evidence, err := json.Marshal(items)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	if err = ensureRepository(ctx, tx, repo); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO snapshots(id,repo,observed_at,snapshot,items) VALUES(?,?,?,?,?)`, snap.ID, repo, stamp(snap.ObservedAt), string(data), string(evidence)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM snapshots WHERE rowid IN
 (SELECT rowid FROM snapshots WHERE repo=? ORDER BY observed_at DESC,rowid DESC LIMIT -1 OFFSET 5)`, repo); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *Store) LatestSnapshot(ctx context.Context, repo string) (Snapshot, []SnapshotItem, bool, error) {
	var data, evidence []byte
	var snap Snapshot
	var items []SnapshotItem
	err := s.db.QueryRowContext(ctx, `SELECT snapshot,items FROM snapshots WHERE repo=? ORDER BY observed_at DESC,rowid DESC LIMIT 1`, repo).Scan(&data, &evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return snap, nil, false, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &snap)
	}
	if err == nil {
		err = json.Unmarshal(evidence, &items)
	}
	return snap, items, err == nil, err
}

// findingSelect reads a finding row aliased f, with its scopes as JSON.
// It also reads the PRs that fixed it.
var findingSelect = "f.key,f.title,f.problem,f.source_url,f.status,f.defer_reason,f.revisit_when,f.resolution,f.created_at,f.updated_at," +
	scopesJSON(findingOwner, "f.key") + ",(SELECT json_group_array(repo||'#'||number) FROM finding_fixes WHERE finding_key=f.key)"

func scanFinding(r scanner) (Finding, error) {
	var f Finding
	var scopes, fixes string
	err := r.Scan(&f.Key, &f.Title, &f.Problem, &f.SourceURL, &f.Status, &f.DeferReason, &f.RevisitWhen, &f.Resolution, (*timestamp)(&f.CreatedAt), (*timestamp)(&f.UpdatedAt), &scopes, &fixes)
	if err == nil {
		f.Scopes, err = decodeScopeList(scopes)
	}
	if err == nil {
		f.FixedBy, err = decodeStringList(fixes)
		slices.SortFunc(f.FixedBy, comparePRRefs)
	}
	return f, err
}

// decodeStringList reads a JSON array of strings, sorted; never nil.
func decodeStringList(data string) ([]string, error) {
	out := []string{}
	if data == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(data), &out); err != nil {
		return nil, err
	}
	slices.Sort(out)
	return out, nil
}

// parsePRRef reads owner/repo#N, normalizing the repository name.
// The error names the ref by its position, never by its text, which could
// hold a credential that quoting would hide from scrubbing.
func parsePRRef(i int, ref string) (repo string, number int, err error) {
	bad := &ValidationError{"fixed_by", "ref " + strconv.Itoa(i+1) + " isn't owner/repo#N"}
	name, num, ok := strings.Cut(strings.TrimSpace(ref), "#")
	if !ok {
		return "", 0, bad
	}
	if repo, err = repository(name); err != nil {
		return "", 0, bad
	}
	if number, err = strconv.Atoi(num); err != nil || number < 1 || strconv.Itoa(number) != num {
		return "", 0, bad
	}
	return repo, number, nil
}

// comparePRRefs orders owner/repo#N refs by repository, then number.
func comparePRRefs(a, b string) int {
	ar, an, _ := strings.Cut(a, "#")
	br, bn, _ := strings.Cut(b, "#")
	if c := strings.Compare(ar, br); c != 0 {
		return c
	}
	ai, _ := strconv.Atoi(an)
	bi, _ := strconv.Atoi(bn)
	return ai - bi
}

func readFinding(ctx context.Context, q querier, key string) (Finding, error) {
	return one(q.QueryRowContext(ctx, "SELECT "+findingSelect+" FROM findings f WHERE f.key=?", key), scanFinding)
}

// findingWrite runs fn in a write transaction and returns the finding as it
// stands at the end of it. A non-empty summary records an event in the same
// transaction.
func (s *Store) findingWrite(ctx context.Context, key, summary string, fn func(*sql.Tx) error) (f Finding, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Finding{}, err
	}
	defer rollback(tx, &err)
	if err = fn(tx); err != nil {
		return Finding{}, err
	}
	if summary != "" {
		event := Event{Kind: "memory.finding", Subject: redact.Scrub(key), Summary: redact.Scrub(summary)}
		if _, err = insertEvent(ctx, tx, event); err != nil {
			return Finding{}, err
		}
	}
	if f, err = readFinding(ctx, tx, key); err != nil {
		return Finding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Finding{}, err
	}
	s.notify()
	return f, nil
}

// SaveFinding creates or updates a finding. A new finding needs scopes, or
// repo as shorthand for one repository scope; an update with neither keeps
// its scopes.
func (s *Store) SaveFinding(ctx context.Context, in FindingInput) (Finding, error) {
	if err := required("key", in.Key, "title", in.Title, "problem", in.Problem); err != nil {
		return Finding{}, err
	}
	if err := statusOK(in.Status, "open", "in_progress", "resolved", "dismissed"); err != nil {
		return Finding{}, err
	}
	scopes, repo := in.Scopes, ""
	if strings.TrimSpace(in.Repo) != "" {
		if scopes != nil {
			return Finding{}, &ValidationError{"scopes", "give scopes or repo, not both"}
		}
		var err error
		if repo, err = repository(strings.TrimSpace(in.Repo)); err != nil {
			return Finding{}, err
		}
		scopes = []MemoryScope{{Kind: scopeRepository, Repo: repo}}
	}
	return s.findingWrite(ctx, in.Key, "", func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM findings WHERE key=?)", in.Key).Scan(&exists); err != nil {
			return err
		}
		if !exists && scopes == nil {
			return &ValidationError{"scopes", "a new finding needs scopes, or repo for one repository"}
		}
		if exists && repo != "" {
			// Agents send repo on routine updates. A repository the finding
			// already applies to keeps all its scopes; any other would change
			// where it applies, which is set_finding_scopes' job.
			var has bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM finding_scopes WHERE finding_key=? AND kind='repository' AND repo=?)", in.Key, repo).Scan(&has); err != nil {
				return err
			}
			if !has {
				return &ValidationError{"repo", "finding " + in.Key + " doesn't apply to " + repo + "; use set_finding_scopes to change where it applies"}
			}
			scopes = nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO findings(key,title,problem,source_url,status,created_at,updated_at)
 VALUES(?1,?2,?3,?4,coalesce(nullif(?5,''),'open'),?6,?6)
 ON CONFLICT(key) DO UPDATE SET title=?2,problem=?3,source_url=coalesce(nullif(?4,''),source_url),updated_at=?6,
 status=coalesce(nullif(?5,''),status),
 defer_reason=CASE WHEN ?5='' THEN defer_reason ELSE '' END,
 revisit_when=CASE WHEN ?5='' THEN revisit_when ELSE '' END,
 resolution=CASE WHEN ?5='' OR ?5=status THEN resolution ELSE '' END`,
			in.Key, in.Title, in.Problem, in.SourceURL, in.Status, stamp(time.Now())); err != nil {
			return err
		}
		if scopes == nil {
			return nil
		}
		return setScopes(ctx, tx, findingOwner, in.Key, scopes, true)
	})
}

// SetFindingScopes replaces a finding's scopes, recording its event in the
// same transaction. A finding always keeps at least one scope.
func (s *Store) SetFindingScopes(ctx context.Context, key string, scopes []MemoryScope) (Finding, error) {
	return s.findingWrite(ctx, key, "Rescoped finding "+key, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE findings SET updated_at=? WHERE key=?", stamp(time.Now()), key)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return setScopes(ctx, tx, findingOwner, key, scopes, true)
	})
}

func (s *Store) DeferFinding(ctx context.Context, key, reason, revisitWhen string) error {
	if err := required("reason", reason, "revisit_when", revisitWhen); err != nil {
		return err
	}
	return s.change(ctx, `UPDATE findings SET status='deferred',defer_reason=?,revisit_when=?,resolution='',updated_at=? WHERE key=?`, reason, revisitWhen, stamp(time.Now()), key)
}

// ResolveFinding resolves or dismisses a finding and records the PRs that
// fixed it (owner/repo#N), adding to any it already has. A malformed ref
// changes nothing.
func (s *Store) ResolveFinding(ctx context.Context, key, status, resolution string, fixedBy []string) error {
	if status != "resolved" && status != "dismissed" {
		return &ValidationError{"status", "expected resolved or dismissed"}
	}
	type fix struct {
		repo   string
		number int
	}
	fixes := make([]fix, 0, len(fixedBy))
	for i, ref := range fixedBy {
		repo, number, err := parsePRRef(i, ref)
		if err != nil {
			return err
		}
		fixes = append(fixes, fix{repo, number})
	}
	_, err := s.findingWrite(ctx, key, "", func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE findings SET status=?,resolution=?,defer_reason='',revisit_when='',updated_at=? WHERE key=?`, status, resolution, stamp(time.Now()), key)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		for _, f := range fixes {
			if err := ensureRepository(ctx, tx, f.repo); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO finding_fixes(finding_key,repo,number) VALUES(?,?,?)", key, f.repo, f.number); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

func (s *Store) UndeferFinding(ctx context.Context, key string) error {
	return s.change(ctx, `UPDATE findings SET status='open',defer_reason='',revisit_when='',updated_at=? WHERE key=? AND status='deferred'`, stamp(time.Now()), key)
}

// Findings lists findings, newest first. A repository matches findings that
// have it as a repository scope, in any letter case.
func (s *Store) Findings(ctx context.Context, repo, status string) ([]Finding, error) {
	return collect(ctx, s, scanFinding, `SELECT `+findingSelect+` FROM findings f
 WHERE (?1='' OR EXISTS(SELECT 1 FROM finding_scopes fs WHERE fs.finding_key=f.key AND fs.kind='repository' AND fs.repo=?1))
 AND (?2='' OR f.status=?2) ORDER BY f.updated_at DESC,f.key`, strings.TrimSpace(repo), status)
}

// initiativeSelect reads an initiative row aliased i, with its scopes as JSON.
// It also reads the findings that block it.
var initiativeSelect = "i.key,i.title,i.summary,i.done_when,i.status,i.position,i.created_at,i.updated_at," +
	scopesJSON(initiativeOwner, "i.key") + ",(SELECT json_group_array(finding_key) FROM initiative_blockers WHERE initiative=i.key)"

func scanInitiative(r scanner) (Initiative, error) {
	var i Initiative
	var scopes, blockers string
	err := r.Scan(&i.Key, &i.Title, &i.Summary, &i.DoneWhen, &i.Status, &i.Position, (*timestamp)(&i.CreatedAt), (*timestamp)(&i.UpdatedAt), &scopes, &blockers)
	if err == nil {
		i.Scopes, err = decodeScopeList(scopes)
	}
	if err == nil {
		i.BlockedBy, err = decodeStringList(blockers)
	}
	return i, err
}

// keyList drops duplicate keys. Keys are matched exactly, as they were
// saved; a blank key, or one that holds what looks like a credential, is
// refused, since relation keys are shown on the dashboard.
func keyList(field string, keys []string) ([]string, error) {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			return nil, &ValidationError{field, "an empty key"}
		}
		if redact.Scrub(k) != k {
			return nil, &ValidationError{field, "a key that looks like it holds a credential"}
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// setInitiativeBlockers replaces an initiative's blockers, in the caller's
// transaction. Every key must name a finding.
func setInitiativeBlockers(ctx context.Context, tx *sql.Tx, initiative string, findings []string) error {
	findings, err := keyList("blocked_by", findings)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM initiative_blockers WHERE initiative=?", initiative); err != nil {
		return err
	}
	for _, f := range findings {
		res, err := tx.ExecContext(ctx, "INSERT INTO initiative_blockers(initiative,finding_key) SELECT ?,key FROM findings WHERE key=?", initiative, f)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return &ValidationError{"blocked_by", "unknown finding " + f}
		}
	}
	return nil
}

// SaveInitiative creates or updates an initiative. Scopes and blockers are
// optional: nil keeps them and an empty list clears them.
func (s *Store) SaveInitiative(ctx context.Context, in InitiativeInput) (i Initiative, err error) {
	if err := required("summary", in.Summary, "done_when", in.DoneWhen, "key", in.Key, "title", in.Title); err != nil {
		return Initiative{}, err
	}
	if err := statusOK(in.Status, "proposed", "active", "done", "dropped"); err != nil {
		return Initiative{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Initiative{}, err
	}
	defer rollback(tx, &err)
	if _, err = tx.ExecContext(ctx, `INSERT INTO initiatives(key,title,summary,done_when,status,position,created_at,updated_at)
 VALUES(?1,?2,?3,?4,coalesce(nullif(?5,''),'proposed'),coalesce(?6,0),?7,?7)
 ON CONFLICT(key) DO UPDATE SET title=?2,summary=?3,done_when=?4,status=coalesce(nullif(?5,''),status),
 position=coalesce(?6,position),updated_at=?7`,
		in.Key, in.Title, in.Summary, in.DoneWhen, in.Status, in.Position, stamp(time.Now())); err != nil {
		return Initiative{}, err
	}
	if in.Scopes != nil {
		if err = setScopes(ctx, tx, initiativeOwner, in.Key, in.Scopes, false); err != nil {
			return Initiative{}, err
		}
	}
	if in.BlockedBy != nil {
		if err = setInitiativeBlockers(ctx, tx, in.Key, in.BlockedBy); err != nil {
			return Initiative{}, err
		}
	}
	if i, err = one(tx.QueryRowContext(ctx, "SELECT "+initiativeSelect+" FROM initiatives i WHERE i.key=?", in.Key), scanInitiative); err != nil {
		return Initiative{}, err
	}
	if err = tx.Commit(); err != nil {
		return Initiative{}, err
	}
	s.notify()
	return i, nil
}

// milestoneSelect reads a milestone row aliased mi, with its prerequisites.
const milestoneSelect = `mi.key,mi.initiative,mi.title,mi.acceptance,mi.evidence,mi.status,mi.position,mi.created_at,mi.updated_at,
 (SELECT json_group_array(prerequisite) FROM milestone_dependencies WHERE milestone=mi.key)`

func scanMilestone(r scanner) (Milestone, error) {
	var m Milestone
	var prerequisites string
	err := r.Scan(&m.Key, &m.Initiative, &m.Title, &m.Acceptance, &m.Evidence, &m.Status, &m.Position, (*timestamp)(&m.CreatedAt), (*timestamp)(&m.UpdatedAt), &prerequisites)
	if err == nil {
		m.Prerequisites, err = decodeStringList(prerequisites)
	}
	return m, err
}

// SaveMilestone creates or updates a milestone. Prerequisites are milestone
// keys: nil keeps them, an empty list clears them, and an unknown key, the
// milestone itself or a cycle is refused with nothing written.
func (s *Store) SaveMilestone(ctx context.Context, in MilestoneInput) (m Milestone, err error) {
	if err := required("initiative", in.Initiative, "key", in.Key, "title", in.Title, "acceptance", in.Acceptance); err != nil {
		return Milestone{}, err
	}
	if err := statusOK(in.Status, "planned", "in_progress", "done", "dropped"); err != nil {
		return Milestone{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Milestone{}, err
	}
	defer rollback(tx, &err)
	res, err := tx.ExecContext(ctx, `INSERT INTO milestones(key,initiative,title,acceptance,evidence,status,position,created_at,updated_at)
 SELECT ?1,?2,?3,?4,?5,coalesce(nullif(?6,''),'planned'),coalesce(?7,0),?8,?8 FROM initiatives WHERE key=?2
 ON CONFLICT(key) DO UPDATE SET initiative=?2,title=?3,acceptance=?4,
 evidence=coalesce(nullif(?5,''),evidence),status=coalesce(nullif(?6,''),status),
 position=coalesce(?7,position),updated_at=?8`,
		in.Key, in.Initiative, in.Title, in.Acceptance, in.Evidence, in.Status, in.Position, stamp(time.Now()))
	if err != nil {
		return Milestone{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Milestone{}, err
	} else if n == 0 {
		return Milestone{}, &ValidationError{"initiative", "not found"}
	}
	if in.Prerequisites != nil {
		if err = setMilestonePrerequisites(ctx, tx, in.Key, in.Prerequisites); err != nil {
			return Milestone{}, err
		}
	}
	if m, err = one(tx.QueryRowContext(ctx, "SELECT "+milestoneSelect+" FROM milestones mi WHERE mi.key=?", in.Key), scanMilestone); err != nil {
		return Milestone{}, err
	}
	if err = tx.Commit(); err != nil {
		return Milestone{}, err
	}
	s.notify()
	return m, nil
}

// setMilestonePrerequisites replaces a milestone's prerequisites, in the
// caller's transaction, and refuses a cycle.
func setMilestonePrerequisites(ctx context.Context, tx *sql.Tx, key string, prerequisites []string) error {
	prerequisites, err := keyList("prerequisites", prerequisites)
	if err != nil {
		return err
	}
	if slices.Contains(prerequisites, key) {
		return &ValidationError{"prerequisites", key + " can't be its own prerequisite"}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM milestone_dependencies WHERE milestone=?", key); err != nil {
		return err
	}
	for _, p := range prerequisites {
		res, err := tx.ExecContext(ctx, "INSERT INTO milestone_dependencies(milestone,prerequisite) SELECT ?,key FROM milestones WHERE key=?", key, p)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return &ValidationError{"prerequisites", "unknown milestone " + p}
		}
	}
	var cycle bool
	if err := tx.QueryRowContext(ctx, `WITH RECURSIVE reach(k) AS (
 SELECT prerequisite FROM milestone_dependencies WHERE milestone=?1
 UNION SELECT d.prerequisite FROM milestone_dependencies d JOIN reach ON d.milestone=reach.k)
 SELECT EXISTS(SELECT 1 FROM reach WHERE k=?1)`, key).Scan(&cycle); err != nil {
		return err
	}
	if cycle {
		return &ValidationError{"prerequisites", key + " would depend on itself through " + strings.Join(prerequisites, ", ")}
	}
	return nil
}

func (s *Store) Plans(ctx context.Context, status string) ([]Plan, error) {
	return s.plans(ctx, status, "")
}

func (s *Store) plans(ctx context.Context, status, key string) ([]Plan, error) {
	initiatives, err := collect(ctx, s, scanInitiative, `SELECT `+initiativeSelect+` FROM initiatives i WHERE (?1='' OR i.status=?1) AND (?2='' OR i.key=?2) ORDER BY i.position,i.key`, status, key)
	if err != nil {
		return nil, err
	}
	plans := make([]Plan, len(initiatives))
	for i, v := range initiatives {
		p := &plans[i]
		p.Initiative = v
		p.Milestones, err = collect(ctx, s, scanMilestone, "SELECT "+milestoneSelect+" FROM milestones mi WHERE mi.initiative=? ORDER BY mi.position,mi.key", v.Key)
		if err != nil {
			return nil, err
		}
	}
	return plans, nil
}

func (s *Store) SearchMemory(ctx context.Context, query string, limit int) ([]MemoryHit, error) {
	if limit <= 0 {
		limit = 30
	}
	pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(query) + "%"
	return collect(ctx, s, func(r scanner) (MemoryHit, error) {
		var h MemoryHit
		err := r.Scan(&h.Ref, &h.Title, &h.Snippet)
		return h, err
	}, `WITH memory(ref,title,body,updated) AS (
 SELECT 'finding:'||key,title,concat_ws(' ',problem,source_url,defer_reason,revisit_when,resolution,`+scopeKeys(findingOwner, "findings.key")+`,
  (SELECT group_concat(repo||'#'||number,' ') FROM finding_fixes WHERE finding_key=findings.key)),updated_at FROM findings
 UNION ALL SELECT 'initiative:'||key,title,concat_ws(' ',summary,done_when,`+scopeKeys(initiativeOwner, "initiatives.key")+`,
  (SELECT group_concat(finding_key,' ') FROM initiative_blockers WHERE initiative=initiatives.key)),updated_at FROM initiatives
 UNION ALL SELECT 'milestone:'||key,title,concat_ws(' ',acceptance,evidence,
  (SELECT group_concat(prerequisite,' ') FROM milestone_dependencies WHERE milestone=milestones.key)),updated_at FROM milestones
 UNION ALL SELECT 'memory:'||id,title,concat_ws(' ',body,rationale,source,status,type,revisit_when,ended_reason,
  `+scopeKeys(memoryOwner, "memories.id")+`),updated_at FROM memories)
 SELECT ref,title,substr(body,1,240) FROM memory WHERE ref LIKE ?1 ESCAPE '!' OR title LIKE ?1 ESCAPE '!' OR body LIKE ?1 ESCAPE '!'
 ORDER BY updated DESC,ref LIMIT ?2`, pattern, limit)
}

func (s *Store) GetMemory(ctx context.Context, ref string) (any, error) {
	kind, key, _ := strings.Cut(ref, ":")
	if key == "" {
		return nil, ErrNotFound
	}
	switch kind {
	case "finding":
		return readFinding(ctx, s.db, key)
	case "initiative":
		plans, err := s.plans(ctx, "", key)
		if err != nil {
			return nil, err
		}
		if len(plans) != 0 {
			return plans[0], nil
		}
	case "milestone":
		return one(s.db.QueryRowContext(ctx, "SELECT "+milestoneSelect+" FROM milestones mi WHERE mi.key=?", key), scanMilestone)
	case "memory":
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil || id < 1 {
			return nil, ErrNotFound
		}
		return s.Memory(ctx, id)
	case "watch":
		return one(s.db.QueryRowContext(ctx, "SELECT "+watchFields+" FROM watches WHERE repo=?", strings.ToLower(key)), scanWatch)
	}
	return nil, ErrNotFound
}
