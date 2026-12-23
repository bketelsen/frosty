// Package prtest provides a tracked draft PR and a stateful GitHub HTTP fake.
package prtest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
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
	// HeadRepo, when set, is the repository the PR's head branch lives in (a
	// fork). OnPull runs on every read of the PR with the number of reads so far.
	HeadRepo                                   string
	OnPull                                     func(reads int)
	PullReads                                  int
	OnApprove                                  func()
	BaseComparison                             string
	Base, BaseRef, Workflows, Checks, Statuses string
	Merged                                     bool
	MoveDuringChecks, MoveOnApprove            bool
	Patch                                      string
	// Number and Branch describe the PR the fake serves; they default to
	// Frosty's own PR #42 on frosty/test. Changed lists the files the
	// comparison reports; it defaults to main.go.
	Number   int
	Branch   string
	Changed  []string
	Compared bool
	*store.Store
	// URL is the base URL of the fake GitHub API.
	URL                  string
	Client               *github.Client
	Users                *github.UserTokens
	PR                   store.PR
	Mu                   sync.Mutex
	Head, Review, Method string
	// ReviewsRaw, when set, is the whole body of the review list.
	ReviewsRaw                                       string
	Ready, Blocked, Auto, Green, Closed, MoveOnReady bool
	Writes                                           []string
	// MergeMessage holds commitHeadline and commitBody from the merge
	// mutation, when it sent them.
	MergeMessage map[string]string
	// Labels holds the PR's labels. LabelStatus, when set, is the HTTP
	// status every label request returns instead of succeeding.
	Labels      []string
	LabelStatus int
	// OnLabelPost runs before the label is written. LabelPostReply, when
	// set, sends an error after the POST applies, as with a lost reply.
	OnLabelPost    func()
	LabelPostReply int
	// PullStatus makes reads of this PR fail, without affecting label writes.
	PullStatus int
	// PartialEvidence and TruncatedEvidence select "check_runs", "statuses",
	// or "workflow_runs". The former returns a 503 on the next page; the
	// latter omits that page despite reporting more rows in total_count.
	PartialEvidence, TruncatedEvidence string
	WorkflowsStatus                    int
	// HeadComparison is what comparing the main branch with the PR head
	// reports: "ahead" (the default), "identical", "behind" or "diverged";
	// "missing" answers 404 and "error" 500. HeadComparisons counts the
	// requests.
	HeadComparison  string
	HeadComparisons int
	// ProtectionStatus, when set, is the HTTP status the branch protection
	// read returns (403 gives RequiredChecks a warning, 500 an error).
	// BlockStatus makes the combined status read wait until its request ends;
	// StatusReads counts those reads.
	ProtectionStatus int
	BlockStatus      bool
	// StatusError makes the combined status read fail; NoRequired makes the
	// branch report an empty required list.
	StatusError, NoRequired bool
	StatusReads             int
}

func New(t *testing.T, owner string, linked bool) *Fixture {
	t.Helper()
	return NewWithStatus(t, owner, linked, "your_review")
}

func NewWithStatus(t *testing.T, owner string, linked bool, status string) *Fixture {
	t.Helper()
	return NewRepo(t, owner, "sled", linked, status)
}

// NewRepo is like NewWithStatus but lets tests exercise repo-specific rules.
func NewRepo(t *testing.T, owner, name string, linked bool, status string) *Fixture {
	t.Helper()
	return build(t, owner, name, linked, status, false, 0)
}

// NewUsed is like NewWithStatus for a task that has already used attempts of
// its budget.
func NewUsed(t *testing.T, owner string, status string, attempts int) *Fixture {
	t.Helper()
	return build(t, owner, "sled", false, status, false, attempts)
}

// NewPinned is NewUsed with a task whose approved plan is pinned to the given
// pipelines version.
func NewPinned(t *testing.T, owner, status string, attempts, version int) *Fixture {
	t.Helper()
	return buildPlan(t, owner, "sled", false, status, false, attempts, version)
}

// ExternalNumber is the PR number NewExternal serves.
const ExternalNumber = 43

// NewExternal is a saved target with an open PR that Frosty did not create
// (a Dependabot bump) and no task or tracked PR. Use AddReview to give it an
// advisory review. f.PR describes the PR, but has no TaskID until the PR is
// approved.
func NewExternal(t *testing.T, owner string, linked bool) *Fixture {
	t.Helper()
	return build(t, owner, "sled", linked, "", true, 0)
}

// AddReview records a finished advisory review of the external PR.
func (f *Fixture) AddReview(ctx context.Context, verdict, head string) (int64, error) {
	id, err := f.QueuePRReview(ctx, store.PRReview{Repo: f.PR.Repo, Number: f.PR.Number, Title: "Bump x", Branch: f.PR.Branch, HeadSHA: head, BaseSHA: f.Base})
	if err != nil {
		return 0, err
	}
	r, ok, err := f.NextPRReview(ctx, 5, 5, nil)
	if err != nil || !ok || r.ID != id {
		return 0, fmt.Errorf("claim review %d: %v", id, err)
	}
	r.Verdict, r.Summary, r.Findings = verdict, "reviewed", "reviewed"
	return id, f.FinishPRReview(ctx, r, "done")
}

func build(t *testing.T, owner, name string, linked bool, status string, external bool, attempts int) *Fixture {
	return buildPlan(t, owner, name, linked, status, external, attempts, 5)
}

func buildPlan(t *testing.T, owner, name string, linked bool, status string, external bool, attempts int, version int) *Fixture {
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
	repo := owner + "/" + name
	f := &Fixture{BaseComparison: "ahead", HeadComparison: "ahead", Base: Moved, BaseRef: "main", Patch: "-old\n+<script>diff()</script>", Store: st, Head: Head, Method: "SQUASH", Number: 42, Branch: "frosty/test"}
	f.PR = store.PR{CreatedAt: time.Now().Add(-time.Hour), Repo: repo, Number: 42, URL: "https://github.com/" + repo + "/pull/42", Branch: "frosty/test", BaseBranch: "main", Draft: true, State: "open", HeadSHA: Head, CIState: "passed"}
	if external {
		f.Number, f.Branch = ExternalNumber, "dependabot/go_modules/x"
		f.PR.Number, f.PR.Branch, f.PR.URL = ExternalNumber, f.Branch, "https://github.com/"+repo+"/pull/43"
		must(st.SaveTarget(ctx, store.Target{Repo: repo, BaseBranch: "main"}))
	} else {
		b, err := st.CreateBatch(ctx, "digest", []store.Task{{Name: "work", Title: "feat: sled", Repo: repo, PlanJSON: `{"base_sha":"` + MergeBase + `","pipelines":` + strconv.Itoa(version) + `}`}})
		must(err)
		must(st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"))
		task, _, err := st.NextQueued(ctx, 1, 1)
		must(err)
		task.Status, task.Candidate, task.Verdict, task.Summary, task.AttemptsUsed = status, Head, "approve", "<script>notes()</script>", attempts
		must(st.UpdateTask(ctx, task))
		f.PR.TaskID = task.ID
		must(st.SavePR(ctx, f.PR))
	}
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		path := r.URL.Path
		pr := fmt.Sprintf("%s/pulls/%d", root, f.Number)
		user := r.Header.Get("Authorization") == "Bearer user-"+owner
		writeEvidence := func(field, reports string) {
			if f.PartialEvidence == field {
				if r.URL.Query().Get("page") == "2" {
					http.Error(w, "page unavailable", http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Link", `<?page=2>; rel="next"`)
			}
			if f.TruncatedEvidence == field {
				fmt.Fprintf(w, `{"total_count":1000,%q:[%s]}`, field, reports)
				return
			}
			fmt.Fprintf(w, `{%q:[%s]}`, field, reports)
		}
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
			f.PullReads++
			if f.OnPull != nil {
				f.OnPull(f.PullReads)
			}
			if f.PullStatus != 0 {
				http.Error(w, "PR unavailable", f.PullStatus)
				return
			}
			headRepo := repo
			if f.HeadRepo != "" {
				headRepo = f.HeadRepo
			}
			state := "open"
			if f.Closed {
				state = "closed"
			}
			labels := make([]map[string]string, 0, len(f.Labels))
			for _, name := range f.Labels {
				labels = append(labels, map[string]string{"name": name})
			}
			rawLabels, _ := json.Marshal(labels)
			fmt.Fprintf(w, `{"number":%d,"title":"Sled","state":%q,"draft":%t,"merged":%t,"node_id":"node","head":{"sha":%q,"ref":%q,"repo":{"full_name":%q}},"base":{"sha":%q,"ref":%q,"repo":{"full_name":%q}},"labels":%s}`, f.Number, state, !f.Ready, f.Merged, f.Head, f.Branch, headRepo, f.Base, f.BaseRef, repo, rawLabels)
		case pr + "/reviews":
			if r.Method == "GET" {
				if f.ReviewsRaw != "" {
					fmt.Fprint(w, f.ReviewsRaw)
					return
				}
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
				if before := f.OnLabelPost; before != nil {
					f.OnLabelPost = nil
					func() {
						f.Mu.Unlock()
						defer f.Mu.Lock()
						before()
					}()
				}
				var b struct{ Labels []string }
				if json.NewDecoder(r.Body).Decode(&b) != nil || len(b.Labels) != 1 || b.Labels[0] != "ready-for-human" {
					t.Error("wrong label request")
				}
				f.Writes = append(f.Writes, "label")
				if !slices.Contains(f.Labels, b.Labels[0]) {
					f.Labels = append(f.Labels, b.Labels[0])
				}
				if f.LabelPostReply != 0 {
					http.Error(w, "label reply unavailable", f.LabelPostReply)
					return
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
			if sha := r.URL.Query().Get("head_sha"); sha != Head && sha != f.Head {
				t.Error("missing workflow head filter")
			}
			if f.WorkflowsStatus != 0 {
				http.Error(w, "workflows unavailable", f.WorkflowsStatus)
				return
			}
			writeEvidence("workflow_runs", f.Workflows)
		case root + "/branches/main":
			if f.ProtectionStatus != 0 {
				http.Error(w, `{"message":"secret-body"}`, f.ProtectionStatus)
				return
			}
			if f.NoRequired {
				fmt.Fprint(w, `{"protection":{"required_status_checks":{"contexts":[]}}}`)
				return
			}
			fmt.Fprint(w, `{"protection":{"required_status_checks":{"contexts":["ready-check"]}}}`)
		case root + "/rules/branches/main":
			fmt.Fprint(w, "[]")
		case root + "/commits/" + Head + "/check-runs", root + "/commits/" + f.Head + "/check-runs":
			if f.MoveDuringChecks {
				f.Head = Moved
			}
			if f.Checks != "" {
				writeEvidence("check_runs", f.Checks)
				return
			}
			state := "in_progress"
			if f.Green {
				state = "completed"
			}
			writeEvidence("check_runs", fmt.Sprintf(`{"name":"ready-check","status":%q,"conclusion":"success"},{"name":"Frosty review","status":"completed","conclusion":"success"}`, state))
		case root + "/commits/" + Head + "/status", root + "/commits/" + f.Head + "/status":
			f.StatusReads++
			if f.StatusError {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			if f.BlockStatus {
				f.Mu.Unlock()
				<-r.Context().Done()
				f.Mu.Lock()
				return
			}
			writeEvidence("statuses", f.Statuses)
		case root + "/compare/" + MergeBase + "..." + f.Base, root + "/compare/" + MergeBase + "...main":
			if f.BaseComparison == "missing" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"status":%q}`, f.BaseComparison)
		case root + "/compare/main..." + f.Head:
			f.HeadComparisons++
			switch f.HeadComparison {
			case "missing":
				http.NotFound(w, r)
			case "error":
				http.Error(w, `{"message":"unavailable"}`, http.StatusInternalServerError)
			default:
				fmt.Fprintf(w, `{"status":%q}`, f.HeadComparison)
			}
		case root + "/compare/" + f.Base + "...main":
			// The CI watcher checks that the base branch still contains a
			// replay's base; the base tip is that base.
			fmt.Fprint(w, `{"status":"identical"}`)
		case root + "/compare/" + f.Base + "..." + f.Head:
			fmt.Fprintf(w, `{"status":"diverged","merge_base_commit":{"sha":%q}}`, MergeBase)
		case root + "/compare/" + MergeBase + "..." + f.Head:
			f.Compared = true
			files := []github.PullFile{{Filename: "main.go", Status: "modified", Additions: 1, Deletions: 1, Patch: f.Patch}}
			if len(f.Changed) > 0 {
				files = nil
				for _, name := range f.Changed {
					files = append(files, github.PullFile{Filename: name, Status: "modified", Additions: 1, Deletions: 1, Patch: f.Patch})
				}
			}
			if err := json.NewEncoder(w).Encode(map[string]any{"files": files}); err != nil {
				t.Errorf("write comparison response: %v", err)
			}
		default:
			t.Error("unexpected path", path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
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
