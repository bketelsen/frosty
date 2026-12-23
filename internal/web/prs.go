package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

// prListFetches bounds how many open PR rows the list reads from GitHub at once.
const prListFetches = 4

type prRow struct {
	store.PR
	Task                                         store.Task
	Name, BaseSHA, MergeBase, BaseStatus, Review string
}

// prTable is the data for one section of the PR list.
type prTable struct {
	Rows         []prRow
	Login, Empty string
}

func (p prsPage) OpenTable() prTable {
	return prTable{p.Open, p.Login, "No open pull requests."}
}

func (p prsPage) SettledTable() prTable {
	return prTable{p.Settled, p.Login, "No merged or closed pull requests."}
}

type prsPage struct {
	pageLayout
	Open    []prRow
	Settled []prRow
	Reviews []store.PRReview
	Login   string
	Outside outsideSection
}

func (prsPage) Title() string    { return "Pull requests" }
func (prsPage) DocTitle() string { return "Pull requests" }

func (s *Server) prs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owner, _ := tsauth.FromContext(ctx)
	page := prsPage{pageLayout: pageLayout{owner, s.github != nil, false}, Login: s.login}
	prs, err := s.st.PRs(ctx)
	if err != nil {
		http.Error(w, "Could not read pull requests", 500)
		return
	}
	page.Reviews, err = s.st.PRReviews(ctx)
	if err != nil {
		http.Error(w, "Could not read advisory reviews", 500)
		return
	}
	external, err := s.st.ExternalPRs(ctx)
	if err != nil {
		http.Error(w, "Could not read outside pull requests", 500)
		return
	}
	scans, err := s.st.ExternalScans(ctx)
	if err != nil {
		http.Error(w, "Could not read outside pull request scans", 500)
		return
	}
	page.Outside = s.outsidePRs(external, scans, time.Now())
	slices.SortStableFunc(prs, func(a, b store.PRDetails) int {
		if (a.State == "open") != (b.State == "open") {
			if a.State == "open" {
				return -1
			}
			return 1
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	rows := make([]prRow, len(prs))
	errs := make([]error, len(prs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, prListFetches)
	for i, pr := range prs {
		// The stored state decides, before any GitHub call: merged and closed
		// rows are built from the store.
		if pr.State == "merged" || pr.State == "closed" {
			rows[i] = s.storedRow(ctx, pr.PR)
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			rows[i], _, errs[i] = s.prRow(ctx, pr.PR)
		})
	}
	wg.Wait()
	for i, pr := range prs {
		row := rows[i]
		if pr.State == "merged" || pr.State == "closed" {
			page.Settled = append(page.Settled, row)
			continue
		}
		if errs[i] != nil {
			row.BaseStatus = "Unavailable"
		}
		if row.State == "open" {
			page.Open = append(page.Open, row)
			continue
		}
		// Base freshness means nothing once the PR is merged or closed.
		row.BaseStatus = ""
		page.Settled = append(page.Settled, row)
	}
	if err = s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error("render PR list")
	}
}

// storedRow builds a merged or closed PR's list row from the store alone. It
// makes no GitHub request.
func (s *Server) storedRow(ctx context.Context, p store.PR) prRow {
	row := prRow{PR: p, Review: "—", BaseStatus: ""}
	if task, err := s.st.Task(ctx, p.TaskID); err == nil {
		row.Task, row.Name = task, task.Title
		if row.Name == "" {
			row.Name = task.Name
		}
	}
	return row
}

func (s *Server) prRow(ctx context.Context, p store.PR) (prRow, github.Token, error) {
	row := prRow{PR: p, Review: "Unknown", BaseStatus: "Unknown"}
	var tok github.Token
	task, err := s.st.Task(ctx, p.TaskID)
	if err != nil {
		return row, tok, err
	}
	row.Task, row.Name = task, task.Name
	if s.github == nil {
		return row, tok, errors.New("GitHub unavailable")
	}
	gh := s.github.Client
	tok, err = gh.RepoToken(ctx, p.Repo, github.ReadPermissions)
	if err != nil {
		return row, tok, err
	}
	live, err := gh.GetPull(ctx, tok, p.Repo, p.Number)
	if err != nil {
		return row, tok, err
	}
	if live.HeadSHA == "" {
		return row, tok, errors.New("missing PR head")
	}
	if live.HeadSHA != p.HeadSHA {
		row.CIState = "pending"
	}
	row.HeadSHA, row.BaseSHA, row.BaseBranch, row.Draft, row.State = live.HeadSHA, live.BaseSHA, external(tok, live.BaseRef), live.Draft, live.State
	if live.Merged {
		row.State = "merged"
	}
	if live.Title != "" {
		row.Name = external(tok, live.Title)
	}
	if live.BaseSHA != "" && live.HeadSHA != "" {
		_, mergeBase, err := gh.CompareBase(ctx, tok, p.Repo, live.BaseSHA, live.HeadSHA)
		if err == nil {
			row.MergeBase = mergeBase
		}
	}
	if live.BaseRef != "" && live.HeadSHA != "" {
		comparison, _, err := gh.CompareBase(ctx, tok, p.Repo, live.BaseRef, live.HeadSHA)
		if err == nil {
			switch comparison {
			case "identical", "ahead":
				row.BaseStatus = "Up to date with " + external(tok, live.BaseRef)
			case "behind", "diverged":
				row.BaseStatus = "Behind " + external(tok, live.BaseRef)
			}
		}
	}
	reviews, err := gh.PullReviews(ctx, tok, p.Repo, p.Number)
	if err == nil {
		row.Review = "No review"
		for _, review := range reviews {
			if strings.EqualFold(review.Login, s.login) && review.CommitID == live.HeadSHA {
				row.Review = external(tok, review.State)
			}
		}
	}
	return row, tok, nil
}
func external(tok github.Token, text string) string {
	return redact.Scrub(strings.ReplaceAll(text, tok.Value, "[redacted]"))
}

type check struct{ Name, State string }
type diffLine struct{ Class, Text string }
type fileView struct {
	Name, Status, Hash   string
	Additions, Deletions int
	Lines                []diffLine
}
type prPage struct {
	pageLayout
	prRow
	Checks                                       []check
	Files                                        []fileView
	Changed, Truncated, CanAct                   bool
	Login, Approve, Merge, LinkMessage, SendBack string
}

func (prPage) Title() string { return "Pull request" }

// DocTitle names the pull request, so each tab says what it shows.
func (p prPage) DocTitle() string {
	return fmt.Sprintf("%s#%d · %s", p.Repo, p.Number, p.heading())
}

func (p prRow) heading() string {
	if p.Task.Title != "" {
		return redact.Scrub(p.Task.Title)
	}
	return p.Name
}

func (s *Server) tracked(r *http.Request) (store.PR, bool) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		return store.PR{}, false
	}
	p, ok, err := s.st.PRByNumber(r.Context(), r.PathValue("owner")+"/"+r.PathValue("repo"), n)
	return p, err == nil && ok
}

func (s *Server) pr(w http.ResponseWriter, r *http.Request) {
	p, ok := s.tracked(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	owner, _ := tsauth.FromContext(ctx)
	row, tok, err := s.prRow(ctx, p)
	if err != nil {
		http.Error(w, "Could not read pull request", http.StatusBadGateway)
		return
	}
	page := prPage{pageLayout: pageLayout{owner, true, false}, prRow: row, Login: s.login, Changed: r.URL.Query().Has("changed") || row.HeadSHA != p.HeadSHA}
	available := s.keys != nil && row.State == "open" && row.BaseBranch == p.BaseBranch
	if available && humanapi.CanSendBack(row.Task, p, row.HeadSHA) {
		page.SendBack = s.prSummary("send_back", row.PR)
	}
	page.CanAct = available && !row.Task.External && humanapi.CanApprove(row.Task, p, row.HeadSHA)
	if page.CanAct {
		page.Approve = s.prSummary("approve_pr", row.PR)
		page.Merge = s.prSummary("approve_merge", row.PR)
		app, _, err := s.github.Client.InstallationForRepo(ctx, p.Repo)
		if err == nil {
			_, linked, err := s.st.GitHubUserToken(ctx, app.Name)
			if err == nil && !linked {
				page.LinkMessage = "Link your GitHub account for " + app.Name + " in Settings"
			}
		}
	}
	if err = s.loadDiff(ctx, &page, tok); err != nil {
		if errors.Is(err, errChanged) {
			http.Redirect(w, r, r.URL.Path+"?changed=1", http.StatusSeeOther)
			return
		}
		http.Error(w, "Could not read checks or diff for this head", http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err = s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error("render PR")
	}
}

var errChanged = errors.New("PR changed during diff")

func (s *Server) loadDiff(ctx context.Context, page *prPage, tok github.Token) error {
	gh := s.github.Client
	runs, err := gh.CheckRuns(ctx, tok, page.Repo, page.HeadSHA)
	if err != nil {
		return err
	}
	statuses, err := gh.CombinedStatus(ctx, tok, page.Repo, page.HeadSHA)
	if err != nil {
		return err
	}
	for _, run := range runs {
		state := run.Status
		if state == "completed" {
			state = run.Conclusion
		}
		page.Checks = append(page.Checks, check{external(tok, run.Name), external(tok, state)})
	}
	slices.SortStableFunc(page.Checks, func(a, b check) int {
		rank := func(name string) int {
			switch name {
			case "Frosty acceptance":
				return 0
			case "Frosty review":
				return 1
			}
			return 2
		}
		return rank(a.Name) - rank(b.Name)
	})
	for _, status := range statuses {
		page.Checks = append(page.Checks, check{external(tok, status.Context), external(tok, status.State)})
	}
	files, truncated, err := gh.CompareFiles(ctx, tok, page.Repo, page.MergeBase, page.HeadSHA)
	if err != nil {
		return err
	}
	// Refresh a stale page even though the comparison itself is immutable.
	after, err := gh.GetPull(ctx, tok, page.Repo, page.Number)
	if err != nil {
		return err
	}
	if after.HeadSHA != page.HeadSHA || after.BaseSHA != page.BaseSHA {
		return errChanged
	}
	page.Truncated = truncated
	for _, file := range files {
		view := fileView{Name: file.Filename, Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(file.Filename))), Status: file.Status, Additions: file.Additions, Deletions: file.Deletions}
		if file.Patch != "" {
			for line := range strings.SplitSeq(file.Patch, "\n") {
				var class string
				switch {
				case strings.HasPrefix(line, "+"):
					class = "p"
				case strings.HasPrefix(line, "-"):
					class = "m"
				case strings.HasPrefix(line, "@@"):
					class = "h"
				}
				view.Lines = append(view.Lines, diffLine{class, line})
			}
		}
		page.Files = append(page.Files, view)
	}
	return nil
}

func (s *Server) livePR(w http.ResponseWriter, r *http.Request) {
	changes, cancel := s.st.Changes()
	defer cancel()
	p, ok := s.tracked(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	sse := datastar.NewSSE(w, r)
	redirect := func(url string) {
		if err := sse.Redirect(url); err != nil && ctx.Err() == nil {
			s.log.Warn("send live PR redirect")
		}
	}
	head := r.URL.Query().Get("head")
	if head == "" {
		head = p.HeadSHA
	}
	path := fmt.Sprintf("/prs/%s/%d", p.Repo, p.Number)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	if sse.PatchElements(`<span id="live" class="live" role="status">Live</span>`) != nil {
		return
	}
	for {
		if p.HeadSHA != head {
			// A missed webhook can leave the stored head behind the live page.
			if s.github == nil || s.headChanged(ctx, p, head) {
				redirect(path + "?changed=1")
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
			next, ok := s.tracked(r)
			if !ok {
				return
			}
			if next.State != p.State {
				redirect(path)
				return
			}
			if next.HeadSHA != p.HeadSHA && next.HeadSHA != head {
				redirect(path + "?changed=1")
				return
			}
			p = next
		case <-ticker.C:
			if s.github != nil && s.headChanged(ctx, p, head) {
				redirect(path + "?changed=1")
				return
			}
			if sse.PatchElements(`<span id="live" class="live" role="status">Live</span>`) != nil {
				return
			}
		}
	}
}
func (s *Server) headChanged(ctx context.Context, p store.PR, head string) bool {
	gh := s.github.Client
	tok, err := gh.RepoToken(ctx, p.Repo, github.ReadPermissions)
	if err != nil {
		return false
	}
	live, err := gh.GetPull(ctx, tok, p.Repo, p.Number)
	return err == nil && live.HeadSHA != head
}

type advisoryPage struct {
	pageLayout
	Review                                     store.PRReview
	Login, Approve, Merge, LinkMessage, Notice string
	CanApprove, CanMerge                       bool
}

func (advisoryPage) Title() string { return "Advisory review" }

func (p advisoryPage) DocTitle() string {
	return fmt.Sprintf("Advisory review %s#%d · %s", p.Review.Repo, p.Review.Number, redact.Scrub(p.Review.Title))
}

func (s *Server) advisoryReview(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	review, err := s.st.PRReview(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	owner, _ := tsauth.FromContext(ctx)
	page := advisoryPage{pageLayout: pageLayout{owner, s.github != nil, false}, Review: review, Login: s.login}
	// Only a finished approving review can be acted on; the offer re-reads
	// the PR from GitHub, so a moved head or a workflow change withholds it.
	if s.keys != nil && s.github != nil && review.Status == "done" && review.Verdict == "approve" {
		offer := s.human.ReviewOffer(ctx, review)
		page.CanApprove, page.CanMerge, page.Notice = offer.Approve, offer.Merge, redact.Scrub(offer.Notice)
		if offer.Approve {
			p := store.PR{Repo: review.Repo, Number: review.Number, HeadSHA: review.HeadSHA}
			page.Approve = s.prSummary(humanapi.KindApproveReviewed, p)
			page.Merge = s.prSummary(humanapi.KindMergeReviewed, p)
			if app, _, err := s.github.Client.InstallationForRepo(ctx, review.Repo); err == nil {
				if _, linked, err := s.st.GitHubUserToken(ctx, app.Name); err == nil && !linked {
					page.LinkMessage = "Link your GitHub account for " + app.Name + " in Settings"
				}
			}
		}
		w.Header().Set("Cache-Control", "no-store")
	}
	if err = s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error("render advisory review")
	}
}

func (s *Server) stopReview(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	if err = s.st.CancelPRReview(r.Context(), id); err != nil {
		http.Error(w, "Review is not queued or running", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
