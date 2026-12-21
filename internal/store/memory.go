package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/ghrepo"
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
	Key         string    `json:"key"`
	Repo        string    `json:"repo"`
	Title       string    `json:"title"`
	Problem     string    `json:"problem"`
	SourceURL   string    `json:"source_url"`
	Status      string    `json:"status"`
	DeferReason string    `json:"defer_reason"`
	RevisitWhen string    `json:"revisit_when"`
	Resolution  string    `json:"resolution"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type FindingInput struct {
	Key       string `json:"key,omitempty" jsonschema:"Stable record key"`
	Repo      string `json:"repo" jsonschema:"GitHub owner/repo"`
	Title     string `json:"title" jsonschema:"Title"`
	Problem   string `json:"problem" jsonschema:"Problem"`
	SourceURL string `json:"source_url,omitempty" jsonschema:"Source url"`
	Status    string `json:"status,omitempty" jsonschema:"open, in_progress, resolved or dismissed"`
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
}

type InitiativeInput struct {
	Key      string `json:"key" jsonschema:"Stable record key"`
	Title    string `json:"title" jsonschema:"Title"`
	Summary  string `json:"summary" jsonschema:"Summary"`
	DoneWhen string `json:"done_when" jsonschema:"How to verify the outcome"`
	Status   string `json:"status,omitempty" jsonschema:"proposed, active, done or dropped"`
	Position *int   `json:"position,omitempty" jsonschema:"Sort order"`
}

type Milestone struct {
	Key           string    `json:"key"`
	Initiative    string    `json:"initiative"`
	Title         string    `json:"title"`
	Acceptance    string    `json:"acceptance"`
	Evidence      string    `json:"evidence"`
	Status        string    `json:"status"`
	Prerequisites string    `json:"prerequisites"`
	Position      int       `json:"position"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type MilestoneInput struct {
	Key           string `json:"key" jsonschema:"Stable record key"`
	Initiative    string `json:"initiative" jsonschema:"Parent initiative key"`
	Title         string `json:"title" jsonschema:"Title"`
	Acceptance    string `json:"acceptance" jsonschema:"Acceptance"`
	Evidence      string `json:"evidence,omitempty" jsonschema:"Evidence"`
	Status        string `json:"status,omitempty" jsonschema:"planned, in_progress, done or dropped"`
	Prerequisites string `json:"prerequisites,omitempty" jsonschema:"Prerequisites"`
	Position      *int   `json:"position,omitempty" jsonschema:"Sort order"`
}

type Plan struct {
	Initiative Initiative  `json:"initiative"`
	Milestones []Milestone `json:"milestones"`
	Links      []Link      `json:"links"`
}

type Link struct {
	From      string    `json:"from"`
	To        string    `json:"to"`
	Relation  string    `json:"relation"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

type Note struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Source    string    `json:"source"`
	Scope     string    `json:"scope"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type NoteInput struct {
	ID     int64  `json:"id,omitempty" jsonschema:"Existing note ID, omit to create"`
	Title  string `json:"title" jsonschema:"Title"`
	Body   string `json:"body" jsonschema:"Body"`
	Source string `json:"source,omitempty" jsonschema:"Source"`
	Scope  string `json:"scope,omitempty" jsonschema:"Scope"`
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
	return collect(ctx, s, scanWatch, "SELECT "+watchFields+" FROM watches WHERE enabled AND next_due<=? ORDER BY repo", stamp(now))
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

const findingFields = "key,repo,title,problem,source_url,status,defer_reason,revisit_when,resolution,created_at,updated_at"

func scanFinding(r scanner) (Finding, error) {
	var f Finding
	err := r.Scan(&f.Key, &f.Repo, &f.Title, &f.Problem, &f.SourceURL, &f.Status, &f.DeferReason, &f.RevisitWhen, &f.Resolution, (*timestamp)(&f.CreatedAt), (*timestamp)(&f.UpdatedAt))
	return f, err
}

func (s *Store) SaveFinding(ctx context.Context, in FindingInput) (Finding, error) {
	repo, err := repository(in.Repo)
	if err != nil {
		return Finding{}, err
	}
	if err := required("key", in.Key, "title", in.Title, "problem", in.Problem); err != nil {
		return Finding{}, err
	}
	if err := statusOK(in.Status, "open", "in_progress", "resolved", "dismissed"); err != nil {
		return Finding{}, err
	}
	if err = ensureRepository(ctx, s.db, repo); err != nil {
		return Finding{}, err
	}
	return saved(s, s.db.QueryRowContext(ctx, `INSERT INTO findings(key,repo,title,problem,source_url,status,created_at,updated_at)
 VALUES(?1,?2,?3,?4,?5,coalesce(nullif(?6,''),'open'),?7,?7)
 ON CONFLICT(key) DO UPDATE SET repo=?2,title=?3,problem=?4,source_url=coalesce(nullif(?5,''),source_url),updated_at=?7,
 status=coalesce(nullif(?6,''),status),
 defer_reason=CASE WHEN ?6='' THEN defer_reason ELSE '' END,
 revisit_when=CASE WHEN ?6='' THEN revisit_when ELSE '' END,
 resolution=CASE WHEN ?6='' OR ?6=status THEN resolution ELSE '' END RETURNING `+findingFields,
		in.Key, repo, in.Title, in.Problem, in.SourceURL, in.Status, stamp(time.Now())), scanFinding)
}

func (s *Store) DeferFinding(ctx context.Context, key, reason, revisitWhen string) error {
	if err := required("reason", reason, "revisit_when", revisitWhen); err != nil {
		return err
	}
	return s.change(ctx, `UPDATE findings SET status='deferred',defer_reason=?,revisit_when=?,resolution='',updated_at=? WHERE key=?`, reason, revisitWhen, stamp(time.Now()), key)
}

func (s *Store) ResolveFinding(ctx context.Context, key, status, resolution string) error {
	if status != "resolved" && status != "dismissed" {
		return &ValidationError{"status", "expected resolved or dismissed"}
	}
	return s.change(ctx, `UPDATE findings SET status=?,resolution=?,defer_reason='',revisit_when='',updated_at=? WHERE key=?`, status, resolution, stamp(time.Now()), key)
}

func (s *Store) UndeferFinding(ctx context.Context, key string) error {
	return s.change(ctx, `UPDATE findings SET status='open',defer_reason='',revisit_when='',updated_at=? WHERE key=? AND status='deferred'`, stamp(time.Now()), key)
}

func (s *Store) Findings(ctx context.Context, repo, status string) ([]Finding, error) {
	return collect(ctx, s, scanFinding, `SELECT `+findingFields+` FROM findings WHERE (?1='' OR repo=?1) AND (?2='' OR status=?2) ORDER BY updated_at DESC,key`, repo, status)
}

const initiativeFields = "key,title,summary,done_when,status,position,created_at,updated_at"

func scanInitiative(r scanner) (Initiative, error) {
	var i Initiative
	err := r.Scan(&i.Key, &i.Title, &i.Summary, &i.DoneWhen, &i.Status, &i.Position, (*timestamp)(&i.CreatedAt), (*timestamp)(&i.UpdatedAt))
	return i, err
}

func (s *Store) SaveInitiative(ctx context.Context, in InitiativeInput) (Initiative, error) {
	if err := required("summary", in.Summary, "done_when", in.DoneWhen, "key", in.Key, "title", in.Title); err != nil {
		return Initiative{}, err
	}
	if err := statusOK(in.Status, "proposed", "active", "done", "dropped"); err != nil {
		return Initiative{}, err
	}
	return saved(s, s.db.QueryRowContext(ctx, `INSERT INTO initiatives(`+initiativeFields+`)
 VALUES(?1,?2,?3,?4,coalesce(nullif(?5,''),'proposed'),coalesce(?6,0),?7,?7)
 ON CONFLICT(key) DO UPDATE SET title=?2,summary=?3,done_when=?4,status=coalesce(nullif(?5,''),status),
 position=coalesce(?6,position),updated_at=?7 RETURNING `+initiativeFields,
		in.Key, in.Title, in.Summary, in.DoneWhen, in.Status, in.Position, stamp(time.Now())), scanInitiative)
}

const milestoneFields = "key,initiative,title,acceptance,evidence,status,prerequisites,position,created_at,updated_at"

func scanMilestone(r scanner) (Milestone, error) {
	var m Milestone
	err := r.Scan(&m.Key, &m.Initiative, &m.Title, &m.Acceptance, &m.Evidence, &m.Status, &m.Prerequisites, &m.Position, (*timestamp)(&m.CreatedAt), (*timestamp)(&m.UpdatedAt))
	return m, err
}

func (s *Store) SaveMilestone(ctx context.Context, in MilestoneInput) (Milestone, error) {
	if err := required("initiative", in.Initiative, "key", in.Key, "title", in.Title, "acceptance", in.Acceptance); err != nil {
		return Milestone{}, err
	}
	if err := statusOK(in.Status, "planned", "in_progress", "done", "dropped"); err != nil {
		return Milestone{}, err
	}
	m, err := saved(s, s.db.QueryRowContext(ctx, `INSERT INTO milestones(`+milestoneFields+`)
 SELECT ?1,?2,?3,?4,?5,coalesce(nullif(?6,''),'planned'),?7,coalesce(?8,0),?9,?9 FROM initiatives WHERE key=?2
 ON CONFLICT(key) DO UPDATE SET initiative=?2,title=?3,acceptance=?4,
 evidence=coalesce(nullif(?5,''),evidence),status=coalesce(nullif(?6,''),status),
 prerequisites=coalesce(nullif(?7,''),prerequisites),position=coalesce(?8,position),updated_at=?9 RETURNING `+milestoneFields,
		in.Key, in.Initiative, in.Title, in.Acceptance, in.Evidence, in.Status, in.Prerequisites, in.Position, stamp(time.Now())), scanMilestone)
	if errors.Is(err, ErrNotFound) {
		err = &ValidationError{"initiative", "not found"}
	}
	return m, err
}

func (s *Store) Plans(ctx context.Context, status string) ([]Plan, error) {
	return s.plans(ctx, status, "")
}

func (s *Store) plans(ctx context.Context, status, key string) ([]Plan, error) {
	initiatives, err := collect(ctx, s, scanInitiative, `SELECT `+initiativeFields+` FROM initiatives WHERE (?1='' OR status=?1) AND (?2='' OR key=?2) ORDER BY position,key`, status, key)
	if err != nil {
		return nil, err
	}
	plans := make([]Plan, len(initiatives))
	for i, v := range initiatives {
		p := &plans[i]
		p.Initiative = v
		p.Milestones, err = collect(ctx, s, scanMilestone, "SELECT "+milestoneFields+" FROM milestones WHERE initiative=? ORDER BY position,key", v.Key)
		if err != nil {
			return nil, err
		}
		p.Links, err = collect(ctx, s, scanLink, `WITH refs(ref) AS (SELECT 'initiative:'||?1 UNION ALL SELECT 'milestone:'||key FROM milestones WHERE initiative=?1)
 SELECT `+linkFields+` FROM links WHERE from_ref IN refs OR to_ref IN refs ORDER BY created_at`, v.Key)
		if err != nil {
			return nil, err
		}
	}
	return plans, nil
}

const linkFields = "from_ref,to_ref,relation,url,created_at"

func scanLink(r scanner) (Link, error) {
	var l Link
	err := r.Scan(&l.From, &l.To, &l.Relation, &l.URL, (*timestamp)(&l.CreatedAt))
	return l, err
}

func (s *Store) SaveLink(ctx context.Context, l Link) error {
	if err := required("from", l.From, "to", l.To); err != nil {
		return err
	}
	return s.change(ctx, `INSERT INTO links(`+linkFields+`) VALUES(?,?,?,?,?)
 ON CONFLICT(from_ref,to_ref,relation) DO UPDATE SET url=excluded.url`, l.From, l.To, l.Relation, l.URL, stamp(time.Now()))
}

func (s *Store) LinksFor(ctx context.Context, ref string) ([]Link, error) {
	return collect(ctx, s, scanLink, "SELECT "+linkFields+" FROM links WHERE from_ref=?1 OR to_ref=?1 ORDER BY created_at", ref)
}

const noteFields = "id,title,body,source,scope,created_at,updated_at"

func scanNote(r scanner) (Note, error) {
	var n Note
	err := r.Scan(&n.ID, &n.Title, &n.Body, &n.Source, &n.Scope, (*timestamp)(&n.CreatedAt), (*timestamp)(&n.UpdatedAt))
	return n, err
}

func (s *Store) SaveNote(ctx context.Context, in NoteInput) (Note, error) {
	if err := required("title", in.Title, "body", in.Body); err != nil {
		return Note{}, err
	}
	now := stamp(time.Now())
	if in.ID == 0 {
		return saved(s, s.db.QueryRowContext(ctx, `INSERT INTO notes(title,body,source,scope,created_at,updated_at) VALUES(?,?,?,?,?,?) RETURNING `+noteFields, in.Title, in.Body, in.Source, in.Scope, now, now), scanNote)
	}
	return saved(s, s.db.QueryRowContext(ctx, `UPDATE notes SET title=?,body=?,source=coalesce(nullif(?,''),source),
 scope=coalesce(nullif(?,''),scope),updated_at=? WHERE id=? RETURNING `+noteFields,
		in.Title, in.Body, in.Source, in.Scope, now, in.ID), scanNote)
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
 SELECT 'finding:'||key,title,concat_ws(' ',problem,source_url,defer_reason,revisit_when,resolution,repo),updated_at FROM findings
 UNION ALL SELECT 'initiative:'||key,title,summary||' '||done_when,updated_at FROM initiatives
 UNION ALL SELECT 'milestone:'||key,title,concat_ws(' ',acceptance,evidence,prerequisites),updated_at FROM milestones
 UNION ALL SELECT 'note:'||id,title,concat_ws(' ',body,source,scope),updated_at FROM notes)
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
		return one(s.db.QueryRowContext(ctx, "SELECT "+findingFields+" FROM findings WHERE key=?", key), scanFinding)
	case "initiative":
		plans, err := s.plans(ctx, "", key)
		if err != nil {
			return nil, err
		}
		if len(plans) != 0 {
			return plans[0], nil
		}
	case "milestone":
		return one(s.db.QueryRowContext(ctx, "SELECT "+milestoneFields+" FROM milestones WHERE key=?", key), scanMilestone)
	case "note":
		return one(s.db.QueryRowContext(ctx, "SELECT "+noteFields+" FROM notes WHERE id=?", key), scanNote)
	case "watch":
		return one(s.db.QueryRowContext(ctx, "SELECT "+watchFields+" FROM watches WHERE repo=?", strings.ToLower(key)), scanWatch)
	}
	return nil, ErrNotFound
}
