package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func actionClient(t *testing.T, h http.HandlerFunc) *Client {
	srv := newFakeGitHub(t, h)
	return NewClient(nil, Options{APIURL: srv.URL})
}
func TestApprovePullSendsCommitID(t *testing.T) {
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		if r.Method != "POST" || r.URL.Path != "/repos/org/repo/pulls/42/reviews" || r.Header.Get("Authorization") != "Bearer user" || json.NewDecoder(r.Body).Decode(&b) != nil || b["event"] != "APPROVE" || b["commit_id"] != "bound" {
			t.Error("invalid approval")
		}
	})
	if err := c.ApprovePull(t.Context(), Token{Value: "user"}, "Org/Repo", 42, "bound"); err != nil {
		t.Fatal(err)
	}
}
func TestMergePullSendsExpectedHeadOid(t *testing.T) {
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string
			Variables map[string]string
		}
		if r.URL.Path != "/graphql" || json.NewDecoder(r.Body).Decode(&body) != nil || !strings.Contains(body.Query, "mergePullRequest(") || !strings.Contains(body.Query, "expectedHeadOid:") || body.Variables["head"] != "bound" || body.Variables["method"] != "SQUASH" || body.Variables["id"] != "node" {
			t.Error("unbound mutation")
		}
		fmt.Fprint(w, `{"data":{"mergePullRequest":{"pullRequest":{"merged":true}}}}`)
	})
	tok := Token{Value: "user"}
	if merged, blocked, err := c.MergePull(t.Context(), tok, "node", "bound", "squash", ""); !merged || blocked || err != nil {
		t.Fatal(merged, blocked, err)
	}
}
func TestMergePullSendsSquashMessage(t *testing.T) {
	for _, tc := range []struct {
		method, headline string
		message          bool
	}{{"squash", "feat: sled (#42)", true}, {"squash", "", false}, {"merge", "feat: sled (#42)", false}, {"rebase", "feat: sled (#42)", false}} {
		c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Query     string
				Variables map[string]any
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid request")
			}
			headline, hasHeadline := body.Variables["headline"]
			commitBody, hasBody := body.Variables["body"]
			sent := strings.Contains(body.Query, "commitHeadline:$headline") && strings.Contains(body.Query, "commitBody:$body")
			if sent != tc.message || hasHeadline != tc.message || hasBody != tc.message || tc.message && (headline != tc.headline || commitBody != "") {
				t.Errorf("%s %q: query %q, variables %v", tc.method, tc.headline, body.Query, body.Variables)
			}
			fmt.Fprint(w, `{"data":{"mergePullRequest":{"pullRequest":{"merged":true}}}}`)
		})
		if merged, _, err := c.MergePull(t.Context(), Token{Value: "user"}, "node", "bound", tc.method, tc.headline); !merged || err != nil {
			t.Fatal(merged, err)
		}
	}
}
func TestMergePullBlockedByChecks(t *testing.T) {
	for _, msg := range []string{"Required status checks are expected", "Pull Request is not mergeable", "Head branch was modified"} {
		c := actionClient(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, `{"errors":[{"message":%q}]}`, msg) })
		merged, blocked, err := c.MergePull(t.Context(), Token{}, "n", "sha", "merge", "")
		if merged || blocked == strings.HasPrefix(msg, "Head") || blocked != (err == nil) {
			t.Fatal(msg, merged, blocked, err)
		}
	}
}
func TestCompareFilesTruncates(t *testing.T) {
	for _, count := range []int{1, 300, 301} {
		c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
			files := make([]map[string]any, count)
			for i := range files {
				files[i] = map[string]any{"filename": "a", "patch": "+line", "additions": 1}
			}
			if count == 1 {
				files[0]["patch"] = strings.Repeat("a", 1<<20+1)
			}
			writeFakeJSON(t, w, 200, map[string]any{"files": files})
		})
		files, truncated, err := c.CompareFiles(t.Context(), Token{}, "org/repo", strings.Repeat("a", 40), strings.Repeat("b", 40))
		if err != nil || !truncated || len(files) > 300 || count == 301 && len(files) != 300 {
			t.Fatal(len(files), err)
		}
		size := 0
		for _, f := range files {
			size += len(f.Patch)
		}
		if size > 1<<20 {
			t.Fatal(size)
		}
	}
}
func TestLatestReviewPerUserAcrossPages(t *testing.T) {
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=2>; rel="next"`)
			fmt.Fprint(w, `[{"user":{"login":"Owner"},"state":"APPROVED","commit_id":"a"}]`)
			return
		}
		fmt.Fprint(w, `[{"user":{"login":"owner"},"state":"CHANGES_REQUESTED","commit_id":"b"}]`)
	})
	reviews, err := c.PullReviews(t.Context(), Token{}, "org/repo", 42)
	if err != nil || len(reviews) != 1 || reviews[0].State != "CHANGES_REQUESTED" || reviews[0].CommitID != "b" {
		t.Fatal(reviews, err)
	}
}

func TestWorkflowRunsRejectsIncompleteList(t *testing.T) {
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("head_sha") != "bound" {
			t.Error("missing head filter")
		}
		fmt.Fprint(w, `{"total_count":2,"workflow_runs":[{"status":"completed","conclusion":"success","created_at":"2026-12-01T12:00:00Z"}]}`)
	})
	if _, err := c.WorkflowRuns(t.Context(), Token{}, "org/repo", "bound"); err == nil {
		t.Fatal("accepted incomplete workflow list")
	}
}

// A read-only installation token gets no allow_* fields from REST
// GET /repos/{repo}, so merge settings must come from GraphQL.
func TestRepoMergeSettingsReadsGraphQL(t *testing.T) {
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			writeFakeJSON(t, w, 200, map[string]any{"full_name": "org/repo"})
			return
		}
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Variables["owner"] != "org" || body.Variables["name"] != "repo" || !strings.Contains(body.Query, "squashMergeAllowed") {
			t.Error("unexpected merge settings query")
		}
		fmt.Fprint(w, `{"data":{"repository":{"squashMergeAllowed":false,"mergeCommitAllowed":true,"rebaseMergeAllowed":false}}}`)
	})
	squash, merge, rebase, err := c.RepoMergeSettings(t.Context(), Token{Value: "read"}, "org/repo")
	if err != nil || squash || !merge || rebase {
		t.Fatal(squash, merge, rebase, err)
	}
}

func TestRepoMergeSettingsRefusesMissingAnswer(t *testing.T) {
	for _, data := range []string{
		`{"data":{"repository":null}}`,
		`{"data":{"repository":{"squashMergeAllowed":null,"mergeCommitAllowed":true,"rebaseMergeAllowed":true}}}`,
		`{"data":{"repository":{"mergeCommitAllowed":true,"rebaseMergeAllowed":true}}}`,
	} {
		c := actionClient(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, data) })
		if _, _, _, err := c.RepoMergeSettings(t.Context(), Token{}, "org/repo"); err == nil {
			t.Errorf("%s: missing merge settings read as allowed or not allowed", data)
		}
	}
}
