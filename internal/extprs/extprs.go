// Package extprs reads the open pull requests that Frosty did not create in
// watched repositories, classifies their authors, and queues one private
// advisory review for each Dependabot head (ADR-0033). It only reads GitHub.
package extprs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

const (
	// PageSize and MaxPages bound one read to 500 open pull requests.
	PageSize = 100
	MaxPages = 5
	// MaxClosureChecks bounds the single-PR reads that confirm a closure.
	MaxClosureChecks = 20
	// MaxVetsPerPass keeps one repository from taking every review slot.
	MaxVetsPerPass = 2
	// MaxLiveReads bounds the single-PR reads one vetting pass makes, so one
	// unreadable pull request cannot hide the ones behind it.
	MaxLiveReads = 10

	// DependabotLogin and DependabotID identify GitHub's Dependabot account.
	DependabotLogin = "dependabot[bot]"
	DependabotID    = 49699333
)

// VetFocus is the fixed, static focus of an automatic review. It is trusted
// text, so it contains nothing taken from the pull request.
const VetFocus = "Dependabot update vetting, static analysis only; never execute the PR's code. " +
	"State the actual package and version changes from the diff, including grouped and transitive updates. " +
	"Compare manifests with lock files, and check runtime, toolchain and pin compatibility. " +
	"Flag any change outside dependency files and any scope surprise. " +
	"Report the test evidence available and what is unknown. " +
	"Do not call a bump safe because of its author or its semver level."

var gitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

type user struct {
	Login string
	Type  string
	ID    int64
}

type pull struct {
	Number    int
	State     string
	Draft     bool
	Title     string
	Body      string
	URL       string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	User      user
	Head      struct {
		SHA  string
		Ref  string
		Repo *struct {
			Name string `json:"full_name"`
		}
	}
	Base struct{ SHA string }
}

func (p pull) headRepo() string {
	if p.Head.Repo == nil {
		return ""
	}
	return p.Head.Repo.Name
}

// Classify decides from GitHub's author record, never from text. The
// authentic Dependabot is the Bot account with Dependabot's login and ID.
func Classify(login, kind string, id int64) string {
	switch {
	case login == DependabotLogin && kind == "Bot" && id == DependabotID:
		return store.ClassDependabot
	case kind == "Bot":
		return store.ClassAutomation
	default:
		return store.ClassContributor
	}
}

// Scanner is the outside-PR part of the watch loop.
type Scanner struct {
	Store  *store.Store
	Reader ghread.Reader
	Now    func() time.Time
	Log    *slog.Logger
}

func (s *Scanner) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Result summarises one pass for the caller's attention line.
type Result struct {
	Open   int // open outside PRs known for the repository, stale ones included
	Stale  bool
	Queued int
}

func reason(err error) string {
	var e *ghread.HTTPError
	if errors.As(err, &e) {
		return "GitHub returned HTTP " + strconv.Itoa(e.Status)
	}
	return "GitHub request failed"
}

// Run reads the repository's open pull requests, then queues Dependabot
// reviews from fresh observations. A failed read keeps the previous
// observations, marked stale, and queues nothing.
func (s *Scanner) Run(ctx context.Context, repo string) (Result, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return Result{}, err
	}
	readErr, saveErr := s.scan(ctx, repo)
	var res Result
	if n, err := s.Store.OpenExternalCount(ctx, repo); err == nil {
		res.Open = n
	}
	scanErr := errors.Join(readErr, saveErr)
	if scanErr != nil {
		res.Stale = true
	}
	if saveErr != nil {
		return res, scanErr
	}
	// A truncated or interrupted read still confirmed the pull requests it
	// reached. Those rows are fresh; the others are stale and never vetted.
	res.Queued, err = s.Vet(ctx, repo)
	return res, errors.Join(scanErr, err)
}

// Fail records that the repository could not be read at all: every open
// observation stays, marked stale, and none is closed.
func (s *Scanner) Fail(ctx context.Context, repo, why string) error {
	return s.Store.FailExternalScan(ctx, repo, s.now(), why)
}

// Scan reads at most MaxPages pages of open pull requests and saves them.
func (s *Scanner) Scan(ctx context.Context, repo string) error {
	readErr, saveErr := s.scan(ctx, repo)
	return errors.Join(readErr, saveErr)
}

// scan separates a failed GitHub read from a failed save: only the save
// failure means the store holds nothing new.
func (s *Scanner) scan(ctx context.Context, repo string) (readErr, saveErr error) {
	at := s.now()
	seen := map[int]pull{}
	complete := false
	for page := 1; page <= MaxPages; page++ {
		var pulls []pull
		more, err := s.Reader.JSON(ctx, repo, "/pulls", url.Values{"state": {"open"}, "sort": {"created"}, "direction": {"asc"},
			"per_page": {strconv.Itoa(PageSize)}, "page": {strconv.Itoa(page)}}, &pulls)
		if err != nil {
			readErr = fmt.Errorf("pull request page %d: %s", page, reason(err))
			break
		}
		for _, p := range pulls {
			// A row missing identity or a valid head is not evidence of anything.
			if p.Number < 1 || p.State != "open" || !gitSHA.MatchString(p.Head.SHA) || p.User.Login == "" {
				continue
			}
			seen[p.Number] = p
		}
		if !more {
			complete = true
			break
		}
		if page == MaxPages {
			readErr = fmt.Errorf("more than %d open pull requests; only the first %d were read", MaxPages*PageSize, MaxPages*PageSize)
		}
	}
	scan := store.ExternalScan{Repo: repo, At: at, Complete: complete}
	if readErr != nil {
		scan.Err = readErr.Error()
	}
	numbers := make([]int, 0, len(seen))
	for n := range seen {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	for _, n := range numbers {
		p := seen[n]
		scan.Seen = append(scan.Seen, store.ExternalObs{
			Repo: repo, Number: n, Class: Classify(p.User.Login, p.User.Type, p.User.ID),
			AuthorLogin: redact.Scrub(p.User.Login), AuthorType: redact.Scrub(p.User.Type), AuthorID: p.User.ID,
			Draft: p.Draft, HeadSHA: p.Head.SHA, HeadRepo: p.headRepo(), BaseSHA: p.Base.SHA,
			Title: oneLine(p.Title), URL: p.URL, GitHubCreatedAt: p.CreatedAt, GitHubUpdatedAt: p.UpdatedAt,
		})
	}
	if complete {
		scan.Closed = s.confirmClosed(ctx, repo, seen)
	}
	return readErr, s.Store.SaveExternalScan(ctx, scan)
}

// confirmClosed asks GitHub about open observations that a complete read did
// not list. Only an explicit closed state closes one.
func (s *Scanner) confirmClosed(ctx context.Context, repo string, seen map[int]pull) []int {
	open, err := s.Store.OpenExternalNumbers(ctx, repo)
	if err != nil {
		return nil
	}
	var closed []int
	checked := 0
	for _, n := range open {
		if _, ok := seen[n]; ok {
			continue
		}
		if checked == MaxClosureChecks || ctx.Err() != nil {
			break
		}
		checked++
		var p pull
		if _, err := s.Reader.JSON(ctx, repo, "/pulls/"+strconv.Itoa(n), nil, &p); err != nil {
			continue
		}
		if p.Number == n && p.State == "closed" {
			closed = append(closed, n)
		}
	}
	return closed
}

func oneLine(text string) string {
	out := make([]rune, 0, len(text))
	space := false
	for _, r := range redact.Scrub(text) {
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' {
			space = len(out) > 0
			continue
		}
		if space {
			out = append(out, ' ')
			space = false
		}
		out = append(out, r)
	}
	if len(out) > 300 {
		out = out[:300]
	}
	return string(out)
}

// Vet queues advisory reviews for fresh Dependabot heads that have none. It
// returns how many it queued. It never retries: a head is recorded once. A
// candidate that cannot be read live is skipped for this pass, not the rest.
func (s *Scanner) Vet(ctx context.Context, repo string) (int, error) {
	target, ok, err := s.Store.Target(ctx, repo)
	if err != nil || !ok {
		return 0, err
	}
	candidates, err := s.Store.VetCandidates(ctx, repo)
	if err != nil {
		return 0, err
	}
	queued, reads := 0, 0
	var firstErr error
	for _, c := range candidates {
		if queued == MaxVetsPerPass || reads == MaxLiveReads || ctx.Err() != nil {
			break
		}
		reads++
		// Record the try first: whatever the outcome short of a queue, later
		// passes reach the candidates after this one.
		if err := s.Store.NoteVetAttempt(ctx, repo, c.Number, c.HeadSHA, s.now()); err != nil {
			return queued, err
		}
		var live pull
		if _, err := s.Reader.JSON(ctx, repo, "/pulls/"+strconv.Itoa(c.Number), nil, &live); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("revalidate %s#%d: %s", repo, c.Number, reason(err))
			}
			continue
		}
		// The observation is a hint. Only the live read can authorise a review.
		// GitHub keeps the case of a repository name; watches store it lowercase.
		if live.Number != c.Number || live.State != "open" || live.Draft ||
			Classify(live.User.Login, live.User.Type, live.User.ID) != store.ClassDependabot ||
			!strings.EqualFold(live.headRepo(), repo) || live.Head.SHA != c.HeadSHA || !gitSHA.MatchString(live.Head.SHA) || !gitSHA.MatchString(live.Base.SHA) {
			continue
		}
		_, res, err := s.Store.QueueVet(ctx, store.PRReview{
			Repo: repo, Number: c.Number, Focus: VetFocus, Reviewer: target.Reviewer,
			Title: redact.Scrub(live.Title), Body: redact.Scrub(live.Body), Branch: redact.Scrub(live.Head.Ref),
			HeadSHA: live.Head.SHA, BaseSHA: live.Base.SHA,
		})
		if err != nil {
			return queued, err
		}
		switch res {
		case store.VetQueued:
			queued++
		case store.VetDeferred, store.VetPaused:
			return queued, firstErr
		}
	}
	return queued, firstErr
}
