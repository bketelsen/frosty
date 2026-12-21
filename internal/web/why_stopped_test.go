package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

var whyStoppedTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func whyStoppedByID(doc *html.Node, id string) *html.Node {
	var found *html.Node
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && attr(n, "id") == id {
			found = n
		}
	})
	return found
}

func whyStoppedStop(t *testing.T, st *store.Store, status, reason string) store.Task {
	t.Helper()
	task := running(t, st)
	task.Status, task.Error, task.FinishedAt = status, reason, &whyStoppedTime
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func whyStoppedStep(t *testing.T, st *store.Store, s store.Step) {
	t.Helper()
	s.TaskID = 1
	if s.Round == 0 {
		s.Round = 1
	}
	s.FinishedAt = &whyStoppedTime
	if _, err := st.SaveStep(t.Context(), s); err != nil {
		t.Fatal(err)
	}
}

func whyStoppedPage(t *testing.T, h http.Handler, path string) *html.Node {
	t.Helper()
	return a11yParse(t, get(identified(h), path).Body.String())
}

func TestWhyStoppedShowsExcerptOnlyForLatestFailedAcceptance(t *testing.T) {
	st, h := testServer(t)
	whyStoppedStop(t, st, "budget_exhausted", "Implementation verification failed")
	token := "ghp_" + strings.Repeat("b", 36)
	whyStoppedStep(t, st, store.Step{Name: "acceptance", Status: "failed", Outcome: "failed", Excerpt: "FAIL: <b>boom</b> " + token})
	why := whyStoppedByID(whyStoppedPage(t, h, "/tasks/1"), "why")
	if why == nil {
		t.Fatal("no #why")
	}
	pres := a11yAll(whyStoppedByID(why, "why-excerpt"), "pre")
	if len(pres) != 1 || !strings.Contains(text(pres[0]), "FAIL: <b>boom</b>") || strings.Contains(text(pres[0]), token) {
		t.Fatalf("excerpt %v", pres)
	}
	if !strings.Contains(text(whyStoppedByID(why, "why-excerpt")), "Failing check output") {
		t.Fatal("no label")
	}
	if !strings.Contains(text(why), "Implementation verification failed") || !strings.Contains(text(why), "No review yet") {
		t.Fatal(text(why))
	}
	// A later step of any kind hides the earlier excerpt.
	whyStoppedStep(t, st, store.Step{Name: "replay", Status: "failed", Outcome: "{}"})
	if whyStoppedByID(whyStoppedPage(t, h, "/tasks/1"), "why-excerpt") != nil {
		t.Fatal("stale excerpt shown")
	}
}

func TestWhyStoppedLastReviewIgnoresFeedbackAndSummary(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	task.Status, task.Feedback, task.Summary, task.FinishedAt = "needs_scope", "send-back instructions", "stale task summary", &whyStoppedTime
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	why := whyStoppedByID(whyStoppedPage(t, h, "/tasks/1"), "why")
	if got := text(whyStoppedByID(why, "why-review")); got != "No review yet" || !strings.Contains(text(why), "None recorded") {
		t.Fatal(text(why))
	}
	whyStoppedStep(t, st, store.Step{Name: "review", Status: "done", Outcome: `{"verdict":"changes_requested","summary":"older review","reviewed":"` + fullSHA + `"}`})
	whyStoppedStep(t, st, store.Step{Name: "replay_review", Round: 2, Status: "done", Outcome: `{"verdict":"needs_scope","summary":"latest review","candidate":"def4560000000000000000000000000000000000"}`})
	whyStoppedStep(t, st, store.Step{Name: "acceptance", Round: 2, Status: "passed", Outcome: "passed"})
	doc := whyStoppedPage(t, h, "/tasks/1")
	review := text(whyStoppedByID(whyStoppedByID(doc, "why"), "why-review"))
	for _, want := range []string{"latest review", "needs_scope", "Round 2", "def4560"} {
		if !strings.Contains(review, want) {
			t.Errorf("missing %q in %q", want, review)
		}
	}
	if strings.Contains(review, "send-back") || strings.Contains(review, "stale task summary") || strings.Contains(review, "older review") {
		t.Fatal(review)
	}
}

func TestWhyStoppedStepFieldsShowShortSHA(t *testing.T) {
	st, h := testServer(t)
	whyStoppedStop(t, st, "needs_scope", "")
	whyStoppedStep(t, st, store.Step{Name: "review", Status: "done", Attempts: 1, Outcome: `{"verdict":"approve","summary":"fine","reviewed":"` + fullSHA + `"}`})
	doc := whyStoppedPage(t, h, "/tasks/1")
	fields := a11yAll(whyStoppedByID(doc, "task-steps"), "dl")
	if len(fields) != 1 {
		t.Fatal(len(fields))
	}
	var shas int
	walk(fields[0], func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "code" && attr(n, "class") == "sha" {
			shas++
			if text(n) != fullSHA[:7] || attr(n, "title") != fullSHA {
				t.Fatal(text(n), attr(n, "title"))
			}
		}
	})
	if shas != 1 || !strings.Contains(text(fields[0]), "fine") {
		t.Fatal(shas, text(fields[0]))
	}
	if details := whyStoppedByID(doc, "step-1-outcome"); details == nil || attr(details, "data-preserve-attr") != "open" {
		t.Fatal("raw outcome details missing")
	}
}

func TestWhyStoppedFinishedRowsLinkToWhy(t *testing.T) {
	st, h := testServer(t)
	whyStoppedStop(t, st, "merged", "")
	doc := whyStoppedPage(t, h, "/")
	finished := whyStoppedByID(doc, "finished")
	var link, when string
	walk(finished, func(n *html.Node) {
		if n.Type != html.ElementNode {
			return
		}
		if n.Data == "a" && text(n) == "Why?" {
			link = attr(n, "href")
		}
		if n.Data == "time" {
			when = attr(n, "datetime") + "|" + text(n)
		}
	})
	if link != "/tasks/1#why" || when != "2026-01-02T03:04:05Z|2026-01-02 03:04 UTC" {
		t.Fatal(link, when)
	}
	for _, b := range a11yAll(finished, "button") {
		t.Fatal("unexpected button", text(b))
	}
	if whyStoppedByID(whyStoppedPage(t, h, "/tasks/1"), "why") == nil {
		t.Fatal("merged task has no #why")
	}
}
