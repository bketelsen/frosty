package web

import (
	"fmt"
	"strconv"
	"time"

	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

// outsideRow is one open pull request that Frosty did not create (ADR-0033).
// Every text field is scrubbed; check and review state are unknown because the
// watch read does not fetch them.
type outsideRow struct {
	Repo, Author, Title, Class string
	Number                     int
	Draft, Stale               bool
	Head, Age, Freshness       string
	Checks, ReviewState        string
	GitHubURL                  string
	Advisory                   string
	AdvisoryID                 int64
	AdvisoryCurrent            bool
	CanRequest                 bool
}

type outsideGroup struct {
	Repo string
	Rows []outsideRow
}

type outsideSection struct {
	Contributors, Automation []outsideRow
	Dependabot               []outsideGroup
	Notes                    []string
	Total                    int
	Incomplete               bool
}

func age(from, now time.Time) string {
	if from.IsZero() {
		return "unknown"
	}
	d := max(0, now.Sub(from))
	switch {
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	default:
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	}
}

func shortHead(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// advisoryText describes the matching advisory and says whether it covers
// what is shown now. It counts as current only for the observed head and the
// observed base, and only while the observation itself is confirmed. The
// owner's decision path applies the same head and base rule against live data.
func advisoryText(v store.ExternalPRView) (text string, current bool) {
	if !v.HasReview {
		return "No advisory review yet", false
	}
	state := v.Review.Status
	if v.Review.Verdict != "" {
		state = "verdict " + v.Review.Verdict
	}
	state = redact.Scrub(state)
	switch {
	case v.Review.HeadSHA != v.HeadSHA:
		return fmt.Sprintf("Advisory review covers older head %s (%s); it says nothing about this head", shortHead(v.Review.HeadSHA), state), false
	case v.Review.BaseSHA == "" || v.Review.BaseSHA != v.BaseSHA:
		return fmt.Sprintf("Advisory review (%s) read a different base branch state; the diff may have changed, so it is not current evidence", state), false
	case v.Stale:
		return fmt.Sprintf("Advisory review of head %s (%s); this row is stale, so head and base are unconfirmed", shortHead(v.Review.HeadSHA), state), false
	}
	return "Advisory review of this head: " + state + " (an opinion, not your approval)", true
}

func (s *Server) outsidePRs(views []store.ExternalPRView, scans []store.ExternalScanRow, now time.Time) outsideSection {
	var out outsideSection
	groups := map[string]int{}
	noted := map[string]bool{}
	// Read coverage comes from the scan record, not from the rows, so a
	// failed first read or an unreadable empty repository still shows.
	for _, sc := range scans {
		reason := ""
		switch {
		case !sc.Read:
			reason = "pull requests have not been read yet"
		case sc.Error != "":
			reason = sc.Error
		case !sc.Complete:
			reason = "the last read was incomplete"
		}
		if reason != "" {
			noted[sc.Repo] = true
			out.Incomplete = true
			out.Notes = append(out.Notes, fmt.Sprintf("%s: %s. Absence of a pull request here is not confirmed; shown rows are marked stale, not closed.", sc.Repo, redact.Scrub(reason)))
		}
	}
	for _, v := range views {
		row := outsideRow{
			Repo: v.Repo, Number: v.Number, Class: v.Class, Draft: v.Draft, Stale: v.Stale,
			Author: redact.Scrub(v.AuthorLogin), Title: redact.Scrub(v.Title), Head: shortHead(v.HeadSHA),
			Age: age(v.GitHubCreatedAt, now), Checks: "unknown", ReviewState: "unknown",
			GitHubURL:  fmt.Sprintf("https://github.com/%s/pull/%d", v.Repo, v.Number),
			AdvisoryID: v.Review.ID,
		}
		row.Advisory, row.AdvisoryCurrent = advisoryText(v)
		active := v.Review.Status == "queued" || v.Review.Status == "running" || v.Review.Status == "cancelling"
		row.CanRequest = s.canReview() && !v.Draft && (!v.HasReview || !row.AdvisoryCurrent || !active)
		if v.Stale {
			row.Freshness = "Stale: last confirmed " + v.LastSeen.UTC().Format("2006-01-02 15:04 UTC")
		} else {
			row.Freshness = "Confirmed " + v.LastSeen.UTC().Format("2006-01-02 15:04 UTC")
		}
		if (v.Stale || v.Scan.Error != "") && !noted[v.Repo] {
			noted[v.Repo] = true
			reason := v.Scan.Error
			if reason == "" {
				reason = "the latest read did not confirm these rows"
			}
			out.Notes = append(out.Notes, fmt.Sprintf("%s: %s. Rows below are marked stale, not closed.", v.Repo, redact.Scrub(reason)))
		}
		out.Total++
		switch v.Class {
		case store.ClassContributor:
			out.Contributors = append(out.Contributors, row)
		case store.ClassDependabot:
			i, ok := groups[v.Repo]
			if !ok {
				i = len(out.Dependabot)
				groups[v.Repo] = i
				out.Dependabot = append(out.Dependabot, outsideGroup{Repo: v.Repo})
			}
			out.Dependabot[i].Rows = append(out.Dependabot[i].Rows, row)
		default:
			out.Automation = append(out.Automation, row)
		}
	}
	return out
}
