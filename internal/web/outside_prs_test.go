package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

func seedOutside(t *testing.T, st *store.Store, stale bool) {
	t.Helper()
	ctx := t.Context()
	on := true
	if _, err := st.SaveWatch(ctx, store.WatchInput{Repo: "example-org/app", Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	obs := func(n int, class, login string) store.ExternalObs {
		return store.ExternalObs{Repo: "example-org/app", Number: n, Class: class, AuthorLogin: login, HeadSHA: head, HeadRepo: "example-org/app",
			Title: fmt.Sprintf("Title %d <b>x</b>", n), GitHubCreatedAt: time.Now().Add(-72 * time.Hour), State: "open"}
	}
	draft := obs(3, store.ClassContributor, "bob")
	draft.Draft = true
	scan := store.ExternalScan{Repo: "example-org/app", At: time.Now(), Complete: true, Seen: []store.ExternalObs{
		obs(1, store.ClassDependabot, "dependabot[bot]"), obs(2, store.ClassContributor, "alice"), draft, obs(4, store.ClassAutomation, "renovate[bot]")}}
	if err := st.SaveExternalScan(ctx, scan); err != nil {
		t.Fatal(err)
	}
	if stale {
		if err := st.FailExternalScan(ctx, "example-org/app", time.Now(), "pull request page 1: GitHub returned HTTP 502"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPRPageListsOutsidePRsContributorsFirst(t *testing.T) {
	st, h := testServer(t)
	seedOutside(t, st, false)
	// A review of an older head must be labelled, never presented as current.
	if _, err := st.QueuePRReview(t.Context(), store.PRReview{Repo: "example-org/app", Number: 1, HeadSHA: strings.Repeat("e", 40), BaseSHA: strings.Repeat("b", 40)}); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/prs").Body.String()
	for _, want := range []string{`id="outside-prs"`, "alice", "dependabot[bot]", "renovate[bot]", "example-org/app#2", `href="https://github.com/example-org/app/pull/2"`,
		"Draft", "3d", "Confirmed", "unknown", "older head eeeeeee", "an opinion", `href="/pr-reviews/1"`, "No advisory review yet", "Title 2 &lt;b&gt;x&lt;/b&gt;", "your passkey"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "<b>x</b>") {
		t.Error("title not escaped")
	}
	contrib, other, dep := strings.Index(body, "alice"), strings.Index(body, "renovate[bot]"), strings.Index(body, "Dependency updates")
	if contrib <= 0 || contrib >= other || other >= dep {
		t.Errorf("order: contributors %d automation %d dependabot %d", contrib, other, dep)
	}
	for _, bad := range []string{"approve_reviewed", "Approve and merge"} {
		if strings.Contains(body, bad) {
			t.Errorf("list must not offer %q", bad)
		}
	}
}

func TestPRPageMarksStaleAndNeverCalls(t *testing.T) {
	st, h := testServer(t)
	seedOutside(t, st, true)
	body := get(identified(h), "/prs").Body.String()
	for _, want := range []string{"Stale: last confirmed", "marked stale, not closed", "GitHub returned HTTP 502", "alice"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "Confirmed 20") {
		t.Error("stale rows must not read as confirmed")
	}
}

func TestPRPageOutsideEmptyStates(t *testing.T) {
	_, h := testServer(t)
	body := get(identified(h), "/prs").Body.String()
	if !strings.Contains(body, "No contributor pull requests.") || !strings.Contains(body, "No Dependabot pull requests.") {
		t.Error("missing empty states")
	}
}

func TestWorkPageSurfacesOutsidePRs(t *testing.T) {
	st, h := testServer(t)
	seedOutside(t, st, false)
	body := get(identified(h), "/").Body.String()
	for _, want := range []string{"Outside PRs", `href="/prs#outside-prs"`, "2 pull requests from contributors", "Review outside PRs", "1 dependency update"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "Nothing needs you.") {
		t.Error("contributor PRs wait on the owner")
	}
}

func TestOutsidePRsAddNoDecisionEndpoint(t *testing.T) {
	_, h := testServer(t)
	for _, path := range []string{"/prs/outside/approve", "/outside/approve", "/prs/example-org/app/2/approve"} {
		if code := send(identified(h), path); code != 404 && code != 405 {
			t.Errorf("%s -> %d", path, code)
		}
	}
}

func send(h http.Handler, path string) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
	return w.Code
}

func TestAdvisoryIsNotCurrentWhenBaseOrObservationChanged(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	v := store.ExternalPRView{HasReview: true}
	v.HeadSHA, v.BaseSHA = head, base
	v.Review = store.PRReview{HeadSHA: head, BaseSHA: base, Status: "done", Verdict: "approve"}
	if _, ok := advisoryText(v); !ok {
		t.Fatal("matching head and base should be current")
	}
	v.Review.BaseSHA = strings.Repeat("c", 40)
	if text, ok := advisoryText(v); ok || !strings.Contains(text, "different base") {
		t.Fatal(text)
	}
	v.Review.BaseSHA = ""
	if _, ok := advisoryText(v); ok {
		t.Fatal("a review with no recorded base is not current")
	}
	v.Review.BaseSHA, v.Stale = base, true
	if text, ok := advisoryText(v); ok || !strings.Contains(text, "stale") {
		t.Fatal(text)
	}
}

func TestFailedFirstReadIsNotAnEmptyInbox(t *testing.T) {
	st, h := testServer(t)
	on := true
	if _, err := st.SaveWatch(t.Context(), store.WatchInput{Repo: "example-org/app", Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if err := st.FailExternalScan(t.Context(), "example-org/app", time.Now(), "pull request page 1: GitHub returned HTTP 502"); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/prs").Body.String()
	if !strings.Contains(body, "HTTP 502") || strings.Contains(body, "No contributor pull requests.") || !strings.Contains(body, "not a confirmed empty list") {
		t.Fatal("failed read presented as empty inbox")
	}
}
