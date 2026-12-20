// Package prtest provides a tracked draft PR and a stateful GitHub HTTP fake.
package prtest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

const MergeBase = "cccccccccccccccccccccccccccccccccccccccc"
const Head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const Moved = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type Fixture struct {
	OnApprove                                  func()
	BaseComparison                             string
	Base, BaseRef, Workflows, Checks, Statuses string
	Merged                                     bool
	MoveDuringChecks, MoveOnApprove            bool
	Patch                                      string
	Compared                                   bool
	*store.Store
	Client                                           *github.Client
	Users                                            *github.UserTokens
	PR                                               store.PR
	Mu                                               sync.Mutex
	Head, Review, Method                             string
	Ready, Blocked, Auto, Green, Closed, MoveOnReady bool
	Writes                                           []string
	// MergeMessage holds commitHeadline and commitBody from the merge
	// mutation, when it sent them.
	MergeMessage map[string]string
	// Labels holds the PR's labels. LabelStatus, when set, is the HTTP
	// status every label request returns instead of succeeding.
	Labels      []string
	LabelStatus int
}

func New(t *testing.T, owner string, linked bool) *Fixture {
	t.Helper()
	return NewWithStatus(t, owner, linked, "your_review")
}

func NewWithStatus(t *testing.T, owner string, linked bool, status string) *Fixture {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	must(err)
	t.Cleanup(func() { st.Close() })
	repo := owner + "/sled"
	b, err := st.CreateBatch(ctx, "digest", []store.Task{{Name: "work", Title: "feat: sled", Repo: repo, PlanJSON: `{"base_sha":"` + MergeBase + `"}`}})
	must(err)
	must(st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"))
	task, _, err := st.NextQueued(ctx, 1, 1)
	must(err)
	task.Status, task.Candidate, task.Verdict, task.Summary = status, Head, "approve", "<script>notes()</script>"
	must(st.UpdateTask(ctx, task))
	f := &Fixture{BaseComparison: "ahead", Base: Moved, BaseRef: "main", Patch: "-old\n+<script>diff()</script>", Store: st, Head: Head, Method: "SQUASH", PR: store.PR{CreatedAt: time.Now().Add(-time.Hour), TaskID: task.ID, Repo: repo, Number: 42, URL: "https://github.com/" + repo + "/pull/42", Branch: "frosty/test", BaseBranch: "main", Draft: true, State: "open", HeadSHA: Head, CIState: "passed"}}
	must(st.SavePR(ctx, f.PR))
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	var apps []*github.App
	for i, name := range []string{"frostyard", "bketelsen"} {
		apps = append(apps, github.NewApp(name, name, name, int64(i+1), key, "fixture"))
		if linked {
			must(st.SaveGitHubUserToken(ctx, store.GitHubUserToken{App: name, Login: "bketelsen", Refresh: name, RefreshExpiresAt: time.Now().Add(time.Hour), UpdatedAt: time.Now()}))
		}
	}
	root := "/repos/" + repo
	pr := root + "/pulls/42"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		path := r.URL.Path
		user := r.Header.Get("Authorization") == "Bearer user-"+owner
		if r.Method == "GET" && path != root+"/installation" && r.Header.Get("Authorization") != "Bearer read-only" {
			t.Error("expected read token")
		}
		switch path {
		case root + "/installation":
			// The first App is only installed on frostyard repositories.
			if owner == "bketelsen" {
				jwt := strings.Split(r.Header.Get("Authorization"), ".")
				if len(jwt) != 3 || !issuer(jwt[1], owner) {
					http.NotFound(w, r)
					return
				}
			}
			fmt.Fprint(w, `{"id":1}`)
		case "/app/installations/1/access_tokens":
			fmt.Fprintf(w, `{"token":"read-only","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/login/oauth/access_token":
			if r.FormValue("client_id") != owner || r.FormValue("refresh_token") != owner {
				t.Error("wrong app")
			}
			fmt.Fprintf(w, `{"access_token":"user-%s","expires_in":3600,"refresh_token":"next","refresh_token_expires_in":7200}`, owner)
		case root:
			// Like GitHub, REST omits the allow_* fields for read-only tokens.
			if r.Header.Get("Authorization") == "Bearer read-only" {
				fmt.Fprintf(w, `{"full_name":%q}`, repo)
				return
			}
			fmt.Fprintf(w, `{"allow_squash_merge":true,"allow_merge_commit":true,"allow_rebase_merge":true,"allow_auto_merge":%t}`, f.Auto)
		case pr:
			state := "open"
			if f.Closed {
				state = "closed"
			}
			fmt.Fprintf(w, `{"number":42,"title":"Sled","state":%q,"draft":%t,"merged":%t,"node_id":"node","head":{"sha":%q,"ref":"frosty/test"},"base":{"sha":%q,"ref":%q}}`, state, !f.Ready, f.Merged, f.Head, f.Base, f.BaseRef)
		case pr + "/reviews":
			if r.Method == "GET" {
				fmt.Fprint(w, "["+f.Review+"]")
				return
			}
			var body map[string]string
			if !user || json.NewDecoder(r.Body).Decode(&body) != nil || body["commit_id"] != Head || body["event"] != "APPROVE" {
				t.Error("wrong approval")
			}
			if f.OnApprove != nil {
				f.OnApprove()
			}
			f.Writes = append(f.Writes, "approve")
			if f.MoveOnApprove {
				f.Head = Moved
			}
			fmt.Fprint(w, "{}")
		case "/graphql":
			var b struct {
				Query     string
				Variables map[string]string
			}
			if json.NewDecoder(r.Body).Decode(&b) != nil {
				t.Error("invalid GraphQL request")
			}
			if strings.Contains(b.Query, "squashMergeAllowed") {
				if strings.Contains(b.Query, "mutation") || b.Variables["owner"]+"/"+b.Variables["name"] != repo {
					t.Error("wrong merge settings query")
				}
				fmt.Fprint(w, `{"data":{"repository":{"squashMergeAllowed":true,"mergeCommitAllowed":true,"rebaseMergeAllowed":true}}}`)
				return
			}
			if !user || b.Variables["id"] != "node" {
				t.Error("wrong mutation")
			}
			if strings.Contains(b.Query, "markPullRequestReadyForReview") {
				f.Writes = append(f.Writes, "ready")
				f.Ready = true
				if f.MoveOnReady {
					f.Head = Moved
				}
				fmt.Fprint(w, `{"data":{"markPullRequestReadyForReview":{"pullRequest":{"id":"node","isDraft":false}}}}`)
				return
			}
			if !f.Ready || b.Variables["head"] != Head || b.Variables["method"] != f.Method || !strings.Contains(b.Query, "expectedHeadOid:") {
				t.Error("wrong merge binding")
			}
			if !strings.Contains(b.Query, "mergePullRequest(") || strings.Contains(b.Query, "enablePullRequestAutoMerge") {
				t.Error("unexpected GraphQL mutation", b.Query)
				http.Error(w, "unexpected mutation", 400)
				return
			}
			if f.Blocked && !f.Green {
				f.Writes = append(f.Writes, "blocked")
				fmt.Fprint(w, `{"errors":[{"message":"Required status checks are expected"}]}`)
				return
			}
			f.Writes = append(f.Writes, "merge")
			for _, key := range []string{"headline", "body"} {
				if v, ok := b.Variables[key]; ok {
					if f.MergeMessage == nil {
						f.MergeMessage = map[string]string{}
					}
					f.MergeMessage[key] = v
				}
			}
			fmt.Fprint(w, `{"data":{"mergePullRequest":{"pullRequest":{"merged":true}}}}`)
		case root + "/issues/42/labels", root + "/issues/42/labels/ready-for-human":
			if f.LabelStatus != 0 {
				http.Error(w, `{"message":"refused"}`, f.LabelStatus)
				return
			}
			switch r.Method {
			case "POST":
				var b struct{ Labels []string }
				if json.NewDecoder(r.Body).Decode(&b) != nil || len(b.Labels) != 1 || b.Labels[0] != "ready-for-human" {
					t.Error("wrong label request")
				}
				f.Writes = append(f.Writes, "label")
				if !slices.Contains(f.Labels, b.Labels[0]) {
					f.Labels = append(f.Labels, b.Labels[0])
				}
			case "DELETE":
				f.Writes = append(f.Writes, "unlabel")
				i := slices.Index(f.Labels, "ready-for-human")
				if i < 0 {
					http.Error(w, `{"message":"Label does not exist"}`, http.StatusNotFound)
					return
				}
				f.Labels = slices.Delete(f.Labels, i, i+1)
			default:
				t.Error("unexpected label method", r.Method)
			}
			fmt.Fprint(w, "[]")
		case root + "/actions/runs":
			if r.URL.Query().Get("head_sha") != Head {
				t.Error("missing workflow head filter")
			}
			fmt.Fprintf(w, `{"workflow_runs":[%s]}`, f.Workflows)
		case root + "/branches/main":
			fmt.Fprint(w, `{"protection":{"required_status_checks":{"contexts":["ready-check"]}}}`)
		case root + "/rules/branches/main":
			fmt.Fprint(w, "[]")
		case root + "/commits/" + Head + "/check-runs", root + "/commits/" + f.Head + "/check-runs":
			if f.MoveDuringChecks {
				f.Head = Moved
			}
			if f.Checks != "" {
				fmt.Fprintf(w, `{"check_runs":[%s]}`, f.Checks)
				return
			}
			state := "in_progress"
			if f.Green {
				state = "completed"
			}
			fmt.Fprintf(w, `{"check_runs":[{"name":"ready-check","status":%q,"conclusion":"success"},{"name":"Frosty review","status":"completed","conclusion":"success"}]}`, state)
		case root + "/commits/" + Head + "/status", root + "/commits/" + f.Head + "/status":
			fmt.Fprintf(w, `{"statuses":[%s]}`, f.Statuses)
		case root + "/compare/" + MergeBase + "..." + f.Base:
			if f.BaseComparison == "missing" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"status":%q}`, f.BaseComparison)
		case root + "/compare/" + f.Base + "..." + f.Head:
			fmt.Fprintf(w, `{"status":"diverged","merge_base_commit":{"sha":%q}}`, MergeBase)
		case root + "/compare/" + MergeBase + "..." + f.Head:
			f.Compared = true
			files := []github.PullFile{{Filename: "main.go", Status: "modified", Additions: 1, Deletions: 1, Patch: f.Patch}}
			if err := json.NewEncoder(w).Encode(map[string]any{"files": files}); err != nil {
				t.Errorf("write comparison response: %v", err)
			}
		default:
			t.Error("unexpected path", path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f.Client = github.NewClient(apps, github.Options{APIURL: srv.URL, WebURL: srv.URL})
	f.Users = github.NewUserTokens(f.Client, st, "bketelsen")
	return f
}
func (f *Fixture) Operations() string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return strings.Join(f.Writes, ",")
}
func issuer(raw, owner string) bool {
	b, _ := base64.RawURLEncoding.DecodeString(raw)
	var claims struct{ Iss string }
	return json.Unmarshal(b, &claims) == nil && claims.Iss == owner
}
