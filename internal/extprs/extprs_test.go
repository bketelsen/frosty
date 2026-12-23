package extprs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
	_ "modernc.org/sqlite"
)

const repo = "example-org/app"

func sha(c byte) string { return strings.Repeat(string(c), 40) }

// fakeGitHub serves read-only pull metadata. It has no write method at all;
// calls records every path read so a test can show nothing else was touched.
type fakeGitHub struct {
	mu      sync.Mutex
	pulls   []pull
	pageErr map[int]error // page number -> failure
	single  map[int]*pull // live read overrides; a nil value fails the read
	calls   []string
	perPage int
}

func (f *fakeGitHub) Text(context.Context, string, string) (string, error) {
	return "", errors.New("unexpected text read")
}

func (f *fakeGitHub) JSON(_ context.Context, r, path string, q url.Values, out any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, path)
	if r != repo {
		return false, &ghread.HTTPError{Status: 404, Path: path}
	}
	if path == "/pulls" {
		page, _ := strconv.Atoi(q.Get("page"))
		if err := f.pageErr[page]; err != nil {
			return false, err
		}
		size := f.perPage
		if size == 0 {
			size = PageSize
		}
		start := min((page-1)*size, len(f.pulls))
		end := min(start+size, len(f.pulls))
		return end < len(f.pulls), assign(f.pulls[start:end], out)
	}
	n, err := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
	if err != nil {
		return false, errors.New("unexpected path " + path)
	}
	if p, ok := f.single[n]; ok {
		if p == nil {
			return false, &ghread.HTTPError{Status: 502, Path: path}
		}
		return false, assign(*p, out)
	}
	for _, p := range f.pulls {
		if p.Number == n {
			return false, assign(p, out)
		}
	}
	return false, &ghread.HTTPError{Status: 404, Path: path}
}

func assign(v, out any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (f *fakeGitHub) setPulls(p ...pull) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls = p
}

func mk(n int, login, kind string, id int64, head byte) pull {
	p := pull{Number: n, State: "open", Title: fmt.Sprintf("Bump dep %d", n), URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, n),
		CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	p.User = user{Login: login, Type: kind, ID: id}
	p.Head.SHA, p.Head.Ref = sha(head), "dependabot/go_modules/x"
	p.Head.Repo = &struct {
		Name string `json:"full_name"`
	}{repo}
	p.Base.SHA = sha('b')
	return p
}

func dependabot(n int, head byte) pull { return mk(n, DependabotLogin, "Bot", DependabotID, head) }

type env struct {
	t  *testing.T
	st *store.Store
	gh *fakeGitHub
	sc *Scanner
	db string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, gh: &fakeGitHub{}, db: filepath.Join(t.TempDir(), "frosty.db")}
	e.open()
	on := true
	if _, err := e.st.SaveWatch(t.Context(), store.WatchInput{Repo: repo, Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SaveTarget(t.Context(), store.Target{Repo: repo, BaseBranch: "main", Check: "make verify", Coder: "c", Reviewer: "r", Budget: 3}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) open() {
	st, err := store.Open(e.t.Context(), e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { st.Close() })
	e.st = st
	e.sc = &Scanner{Store: st, Reader: e.gh, Now: func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }}
}

// raw opens a second connection for seeding and inspecting rows directly.
func (e *env) raw() *sql.DB {
	e.t.Helper()
	db, err := sql.Open("sqlite", e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { db.Close() })
	return db
}

func (e *env) views() map[int]store.ExternalPRView {
	e.t.Helper()
	list, err := e.st.ExternalPRs(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[int]store.ExternalPRView{}
	for _, v := range list {
		out[v.Number] = v
	}
	return out
}

func (e *env) reviews() []store.PRReview {
	e.t.Helper()
	r, err := e.st.PRReviews(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func TestClassifyUsesTrustedAuthorMetadata(t *testing.T) {
	for _, tc := range []struct {
		login, kind string
		id          int64
		want        string
	}{
		{DependabotLogin, "Bot", DependabotID, store.ClassDependabot},
		{DependabotLogin, "User", DependabotID, store.ClassContributor},
		{DependabotLogin, "Bot", 1, store.ClassAutomation},
		{"dependabot", "User", DependabotID, store.ClassContributor},
		{"dependabot-preview[bot]", "Bot", DependabotID, store.ClassAutomation},
		{"renovate[bot]", "Bot", 2, store.ClassAutomation},
		{"alice", "User", 3, store.ClassContributor},
		{"", "", 0, store.ClassContributor},
	} {
		if got := Classify(tc.login, tc.kind, tc.id); got != tc.want {
			t.Errorf("%s/%s/%d = %s, want %s", tc.login, tc.kind, tc.id, got, tc.want)
		}
	}
}

func TestScanIgnoresTitlesAndBranches(t *testing.T) {
	e := newEnv(t)
	spoof := mk(1, "mallory", "User", 9, 'a')
	spoof.Title = "Bump golang.org/x/net from 0.1 to 0.2 (dependabot)"
	wrongID := mk(2, DependabotLogin, "Bot", 12345, 'c')
	renovate := mk(3, "renovate[bot]", "Bot", 77, 'd')
	real := dependabot(4, 'e')
	e.gh.setPulls(spoof, wrongID, renovate, real)
	res, err := e.sc.Run(t.Context(), repo)
	if err != nil || res.Open != 4 || res.Queued != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	v := e.views()
	for n, want := range map[int]string{1: "contributor", 2: "automation", 3: "automation", 4: "dependabot"} {
		if v[n].Class != want {
			t.Errorf("#%d class %s, want %s", n, v[n].Class, want)
		}
	}
	reviews := e.reviews()
	if len(reviews) != 1 || reviews[0].Number != 4 || reviews[0].HeadSHA != sha('e') || reviews[0].Focus != VetFocus {
		t.Fatalf("reviews: %+v", reviews)
	}
}

func TestVetFocusIsStaticAndClean(t *testing.T) {
	for _, want := range []string{"never execute", "lock files", "transitive", "semver", "unknown"} {
		if !strings.Contains(VetFocus, want) {
			t.Errorf("focus lacks %q", want)
		}
	}
}

func TestPagingAndBound(t *testing.T) {
	e := newEnv(t)
	var all []pull
	for i := 1; i <= 230; i++ {
		all = append(all, mk(i, "alice", "User", 3, 'a'))
	}
	e.gh.setPulls(all...)
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	if got := len(e.views()); got != 230 {
		t.Fatalf("saw %d", got)
	}
	if v := e.views()[230]; v.Stale || !v.Scan.Complete {
		t.Fatalf("%+v", v)
	}

	// Beyond the bound the read is incomplete and says so; nothing is closed.
	e = newEnv(t)
	all = nil
	for i := 1; i <= MaxPages*PageSize+20; i++ {
		all = append(all, mk(i, "alice", "User", 3, 'a'))
	}
	e.gh.setPulls(all...)
	_, err := e.sc.Run(t.Context(), repo)
	if err == nil || !strings.Contains(err.Error(), "only the first 500") {
		t.Fatalf("err %v", err)
	}
	v := e.views()
	if len(v) != 500 || v[1].Scan.Complete || !strings.Contains(v[1].Scan.Error, "first 500") {
		t.Fatalf("%d %+v", len(v), v[1].Scan)
	}
	pages := 0
	for _, c := range e.gh.calls {
		if c == "/pulls" {
			pages++
		}
	}
	if pages != MaxPages {
		t.Fatalf("read %d pages", pages)
	}
}

func TestFailingReadKeepsMarkedStaleObservations(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(mk(1, "alice", "User", 3, 'a'), mk(2, "bob", "User", 4, 'b'))
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	e.gh.pageErr = map[int]error{1: &ghread.HTTPError{Status: 502, Path: "/pulls"}}
	e.gh.setPulls() // GitHub "now" shows nothing, but the read failed
	res, err := e.sc.Run(t.Context(), repo)
	if err == nil || !res.Stale {
		t.Fatalf("%+v %v", res, err)
	}
	v := e.views()
	if len(v) != 2 || !v[1].Stale || !v[2].Stale || v[1].Scan.Complete || !strings.Contains(v[1].Scan.Error, "HTTP 502") {
		t.Fatalf("%+v", v)
	}
	if !v[1].LastSeen.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("last seen %v", v[1].LastSeen)
	}
	// A failure of the whole watch read marks stale the same way.
	e.gh.pageErr = nil
	e.gh.setPulls(mk(1, "alice", "User", 3, 'a'), mk(2, "bob", "User", 4, 'b'))
	if _, err = e.sc.Run(t.Context(), repo); err != nil || e.views()[1].Stale {
		t.Fatal("recovery", err)
	}
	if err = e.sc.Fail(t.Context(), repo, "watch collection failed"); err != nil || !e.views()[2].Stale {
		t.Fatal("fail", err)
	}
}

func TestSecondPageFailureIsPartial(t *testing.T) {
	e := newEnv(t)
	var all []pull
	for i := 1; i <= 150; i++ {
		all = append(all, mk(i, "alice", "User", 3, 'a'))
	}
	e.gh.setPulls(all...)
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	// #1..#100 are read again; #101..#150 are not confirmed and become stale.
	all[0].Head.SHA = sha('f')
	e.gh.setPulls(all...)
	e.gh.pageErr = map[int]error{2: errors.New("boom secret-token")}
	if _, err := e.sc.Run(t.Context(), repo); err == nil {
		t.Fatal("want error")
	}
	v := e.views()
	if len(v) != 150 || v[1].Stale || v[1].HeadSHA != sha('f') || !v[101].Stale || !v[150].Stale {
		t.Fatalf("stale pattern wrong: %v %v", v[1].Stale, v[101].Stale)
	}
	if strings.Contains(v[1].Scan.Error, "secret-token") {
		t.Fatalf("raw error stored: %s", v[1].Scan.Error)
	}
}

func TestClosureIsConfirmedNotInferred(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(mk(1, "alice", "User", 3, 'a'), mk(2, "bob", "User", 4, 'b'), mk(3, "carol", "User", 5, 'c'), mk(4, "dan", "User", 6, 'd'))
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	closed := mk(2, "bob", "User", 4, 'b')
	closed.State = "closed"
	reopened := mk(3, "carol", "User", 5, 'c') // still open though the list omitted it
	e.gh.setPulls(mk(1, "alice", "User", 3, 'a'))
	e.gh.single = map[int]*pull{2: &closed, 3: &reopened, 4: nil}
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	v := e.views()
	if _, ok := v[2]; ok {
		t.Error("confirmed closed PR is still shown")
	}
	if v[1].Stale || !v[3].Stale || !v[4].Stale {
		t.Errorf("unconfirmed rows must be stale, not closed: %v %v %v", v[1].Stale, v[3].Stale, v[4].Stale)
	}
	// No duplicates and no revival of a closed row from the same data.
	if _, err := e.sc.Run(t.Context(), repo); err != nil || len(e.views()) != 3 {
		t.Fatalf("%d %v", len(e.views()), err)
	}
}

func TestChangedHeadUpdatesInPlace(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(mk(1, "alice", "User", 3, 'a'))
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	p := mk(1, "alice", "User", 3, 'b')
	p.Title = "Reworked"
	e.gh.setPulls(p, mk(2, "bob", "User", 4, 'c'))
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	v := e.views()
	if len(v) != 2 || v[1].HeadSHA != sha('b') || v[1].Title != "Reworked" || !v[1].FirstSeen.Equal(v[1].LastSeen) && v[1].FirstSeen.After(v[1].LastSeen) {
		t.Fatalf("%+v", v)
	}
}

func TestVetRevalidatesLive(t *testing.T) {
	for name, change := range map[string]func(*pull){
		"head moved":    func(p *pull) { p.Head.SHA = sha('9') },
		"closed":        func(p *pull) { p.State = "closed" },
		"now draft":     func(p *pull) { p.Draft = true },
		"author spoof":  func(p *pull) { p.User.ID = 1 },
		"head in fork":  func(p *pull) { p.Head.Repo.Name = "someone/app" },
		"base unusable": func(p *pull) { p.Base.SHA = "main" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.gh.setPulls(dependabot(1, 'a'))
			if err := e.sc.Scan(t.Context(), repo); err != nil {
				t.Fatal(err)
			}
			live := dependabot(1, 'a')
			change(&live)
			e.gh.single = map[int]*pull{1: &live}
			if n, err := e.sc.Vet(t.Context(), repo); err != nil || n != 0 || len(e.reviews()) != 0 {
				t.Fatalf("queued %d %v", n, err)
			}
			// A live read failure queues nothing and records nothing.
			e.gh.single = map[int]*pull{1: nil}
			if _, err := e.sc.Vet(t.Context(), repo); err == nil || len(e.reviews()) != 0 {
				t.Fatal("want failure and no review")
			}
		})
	}
}

func TestDraftForkAndStaleAreNotVetted(t *testing.T) {
	e := newEnv(t)
	draft := dependabot(1, 'a')
	draft.Draft = true
	fork := dependabot(2, 'b')
	fork.Head.Repo.Name = "someone/app"
	e.gh.setPulls(draft, fork, dependabot(3, 'c'))
	if err := e.sc.Scan(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	e.gh.setPulls() // PR 3 now stale
	e.gh.pageErr = map[int]error{1: errors.New("down")}
	_ = e.sc.Scan(t.Context(), repo)
	if n, err := e.sc.Vet(t.Context(), repo); err != nil || n != 0 || len(e.reviews()) != 0 {
		t.Fatalf("queued %d, %v", n, err)
	}
}

func TestNoTargetNoReview(t *testing.T) {
	e := newEnv(t)
	if _, err := e.raw().ExecContext(t.Context(), "DELETE FROM targets"); err != nil {
		t.Fatal(err)
	}
	e.gh.setPulls(dependabot(1, 'a'))
	res, err := e.sc.Run(t.Context(), repo)
	if err != nil || res.Open != 1 || res.Queued != 0 || len(e.reviews()) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestVetOncePerHeadAcrossFailureCancelAndRestart(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(dependabot(1, 'a'))
	run := func() int {
		t.Helper()
		res, err := e.sc.Run(t.Context(), repo)
		if err != nil {
			t.Fatal(err)
		}
		return res.Queued
	}
	if run() != 1 || run() != 0 {
		t.Fatal("queued once expected")
	}
	// Cancelled while queued: no retry.
	id := e.reviews()[0].ID
	if err := e.st.CancelPRReview(t.Context(), id); err != nil || run() != 0 {
		t.Fatal("retry after cancel", err)
	}
	// Failed: no retry, even after the manual dedup window.
	if _, err := e.raw().ExecContext(t.Context(), "UPDATE pr_reviews SET status='error',finished_at='2020-01-01T00:00:00Z'"); err != nil || run() != 0 {
		t.Fatal("retry after failure", err)
	}
	// Restart.
	e.st.Close()
	e.open()
	if run() != 0 || len(e.reviews()) != 1 {
		t.Fatal("restart requeued")
	}
	// A new head is a new key.
	e.gh.setPulls(dependabot(1, 'd'))
	if run() != 1 || len(e.reviews()) != 2 {
		t.Fatal("new head not queued")
	}
}

func TestPriorManualReviewCounts(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(dependabot(1, 'a'))
	id, err := e.st.QueuePRReview(t.Context(), store.PRReview{Repo: repo, Number: 1, Focus: "mine", HeadSHA: sha('a'), BaseSHA: sha('b')})
	if err != nil {
		t.Fatal(err)
	}
	// Even a manual review older than the manual dedup window blocks it.
	if _, err = e.raw().ExecContext(t.Context(), "UPDATE pr_reviews SET status='done',finished_at='2020-01-01T00:00:00Z' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if res, err := e.sc.Run(t.Context(), repo); err != nil || res.Queued != 0 || len(e.reviews()) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestConcurrentPollsQueueOnce(t *testing.T) {
	e := newEnv(t)
	var ps []pull
	for i := 1; i <= 2; i++ {
		ps = append(ps, dependabot(i, byte('a'+i)))
	}
	e.gh.setPulls(ps...)
	if err := e.sc.Scan(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if _, err := e.sc.Vet(t.Context(), repo); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := e.reviews(); len(got) != 2 {
		t.Fatalf("%d reviews", len(got))
	}
}

func TestSaturationDefersAndRetriesOnLaterWatch(t *testing.T) {
	e := newEnv(t)
	for i := 100; i < 105; i++ {
		if _, err := e.st.QueuePRReview(t.Context(), store.PRReview{Repo: "other/busy", Number: i, HeadSHA: sha('7'), BaseSHA: sha('b')}); err != nil {
			t.Fatal(err)
		}
	}
	e.gh.setPulls(dependabot(1, 'a'))
	if res, err := e.sc.Run(t.Context(), repo); err != nil || res.Queued != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	var ledger int
	if err := e.raw().QueryRowContext(t.Context(), "SELECT count(*) FROM dependabot_vets").Scan(&ledger); err != nil || ledger != 0 {
		t.Fatalf("deferred head was recorded: %d %v", ledger, err)
	}
	if err := e.st.CancelPRReview(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if res, err := e.sc.Run(t.Context(), repo); err != nil || res.Queued != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPerPassCapKeepsRoomForOtherRepositories(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(dependabot(1, 'a'), dependabot(2, 'b'), dependabot(3, 'c'), dependabot(4, 'd'))
	res, err := e.sc.Run(t.Context(), repo)
	if err != nil || res.Queued != MaxVetsPerPass {
		t.Fatalf("%+v %v", res, err)
	}
	if r := e.reviews(); len(r) != 2 || r[0].Number != 2 || r[1].Number != 1 {
		t.Fatalf("first pass should take the oldest two: %+v", r)
	}
	if res, err = e.sc.Run(t.Context(), repo); err != nil || res.Queued != 2 || len(e.reviews()) != 4 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestOnlyReadsPullMetadata(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(dependabot(1, 'a'), mk(2, "alice", "User", 3, 'b'))
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	for _, c := range e.gh.calls {
		if c != "/pulls" && !strings.HasPrefix(c, "/pulls/") {
			t.Errorf("unexpected read %s", c)
		}
	}
	// The only state written is observation, ledger, the queued review and its event.
	events, err := e.raw().QueryContext(t.Context(), "SELECT kind FROM events")
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	for events.Next() {
		var kind string
		if err := events.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(kind, "delivery.") && kind != "delivery.queued.dependabot.review" && kind != "delivery.saved.target" {
			t.Errorf("unexpected event %s", kind)
		}
	}
	var tasks int
	if err := e.raw().QueryRowContext(t.Context(), "SELECT count(*) FROM tasks").Scan(&tasks); err != nil || tasks != 0 {
		t.Fatalf("tasks %d %v", tasks, err)
	}
}

func TestScrubsUntrustedText(t *testing.T) {
	e := newEnv(t)
	p := mk(1, "alice", "User", 3, 'a')
	p.Title = "line one\nline two with ghp_" + strings.Repeat("a", 36)
	e.gh.setPulls(p)
	if _, err := e.sc.Run(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	title := e.views()[1].Title
	if strings.Contains(title, "\n") || strings.Contains(title, "ghp_") {
		t.Fatalf("title %q", title)
	}
}

func (e *env) pause() {
	e.t.Helper()
	off := false
	if _, err := e.st.SaveWatch(e.t.Context(), store.WatchInput{Repo: repo, Enabled: &off}); err != nil {
		e.t.Fatal(err)
	}
}

func TestPausedWatchRefreshesButNeverQueues(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(dependabot(1, 'a'))
	if err := e.sc.Scan(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	e.pause()
	if res, err := e.sc.Run(t.Context(), repo); err != nil || res.Queued != 0 || len(e.reviews()) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	// A pause during the live read is caught when the review is admitted.
	e.gh.setPulls(dependabot(2, 'b'))
	on := true
	if _, err := e.st.SaveWatch(t.Context(), store.WatchInput{Repo: repo, Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if err := e.sc.Scan(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	e.sc.Reader = pausingReader{fakeGitHub: e.gh, pause: e.pause}
	if n, err := e.sc.Vet(t.Context(), repo); err != nil || n != 0 || len(e.reviews()) != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

type pausingReader struct {
	*fakeGitHub
	pause func()
}

func (p pausingReader) JSON(ctx context.Context, r, path string, q url.Values, out any) (bool, error) {
	more, err := p.fakeGitHub.JSON(ctx, r, path, q, out)
	if strings.HasPrefix(path, "/pulls/") {
		p.pause()
	}
	return more, err
}

func TestSameRepositoryPRWithMixedCaseNameIsVetted(t *testing.T) {
	e := newEnv(t)
	p := dependabot(1, 'a')
	p.Head.Repo.Name = "Example-Org/App"
	e.gh.setPulls(p)
	if res, err := e.sc.Run(t.Context(), repo); err != nil || res.Queued != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestUnreadableCandidateDoesNotBlockTheNext(t *testing.T) {
	e := newEnv(t)
	e.gh.setPulls(dependabot(1, 'a'), dependabot(2, 'b'))
	if err := e.sc.Scan(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	e.gh.single = map[int]*pull{1: nil}
	n, err := e.sc.Vet(t.Context(), repo)
	if err == nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if r := e.reviews(); len(r) != 1 || r[0].Number != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestTruncatedScanStillVetsObservedHeads(t *testing.T) {
	e := newEnv(t)
	e.gh.perPage = 1
	e.gh.setPulls(dependabot(1, 'a'), dependabot(2, 'b'), dependabot(3, 'c'), dependabot(4, 'd'), dependabot(5, 'e'), dependabot(6, 'f'))
	res, err := e.sc.Run(t.Context(), repo)
	if err == nil || !res.Stale || res.Queued != MaxVetsPerPass {
		t.Fatalf("%+v %v", res, err)
	}
	for _, r := range e.reviews() {
		if r.Number > MaxPages {
			t.Fatalf("vetted an unseen PR: %+v", r)
		}
	}
}

func TestFailedFirstReadVetsNothing(t *testing.T) {
	e := newEnv(t)
	e.gh.pageErr = map[int]error{1: &ghread.HTTPError{Status: 502, Path: "/pulls"}}
	res, err := e.sc.Run(t.Context(), repo)
	if err == nil || !res.Stale || res.Queued != 0 || len(e.reviews()) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	scans, err := e.st.ExternalScans(t.Context())
	if err != nil || len(scans) != 1 || !scans[0].Read || scans[0].Complete || scans[0].Error == "" {
		t.Fatalf("%+v %v", scans, err)
	}
}

func TestFailingEarlierCandidatesDoNotStarveLaterOnes(t *testing.T) {
	e := newEnv(t)
	tick := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	e.sc.Now = func() time.Time { tick = tick.Add(time.Second); return tick }
	var pulls []pull
	e.gh.single = map[int]*pull{}
	for n := 1; n <= MaxLiveReads; n++ {
		pulls = append(pulls, dependabot(n, "0123456789abcdef"[n]))
		e.gh.single[n] = nil // every live read of the first group fails
	}
	pulls = append(pulls, dependabot(MaxLiveReads+1, 'f'))
	e.gh.setPulls(pulls...)
	for i := 0; i < 3 && len(e.reviews()) == 0; i++ {
		_, _ = e.sc.Run(t.Context(), repo)
	}
	r := e.reviews()
	if len(r) != 1 || r[0].Number != MaxLiveReads+1 {
		t.Fatalf("the healthy later head was never reached: %+v", r)
	}
}
