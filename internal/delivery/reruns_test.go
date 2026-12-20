package delivery_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

type rerunFixture struct {
	*store.Store
	agent                *agentapi.API
	human                *humanapi.API
	posts, reads, tokens atomic.Int32
	redirect             atomic.Bool
}

func reruns(t *testing.T, second string, lose bool) *rerunFixture {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &rerunFixture{Store: st}
	const secret = "fixture-actions-credential"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(r.RequestURI+string(body), secret) {
			t.Error("token outside Authorization")
		}
		switch r.URL.Path {
		case "/repos/a/b/installation":
			fmt.Fprint(w, `{"id":1}`)
		case "/app/installations/1/access_tokens":
			f.tokens.Add(1)
			var scope struct {
				Repositories []string
				Permissions  map[string]string
			}
			if json.Unmarshal(body, &scope) != nil || len(scope.Repositories) != 1 || scope.Repositories[0] != "b" || len(scope.Permissions) != 1 || scope.Permissions["actions"] != "write" {
				t.Error("wrong token scope")
			}
			fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, secret, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/repos/a/b/actions/runs/42":
			if r.Method != "GET" {
				t.Error("expected GET")
			}
			n := f.reads.Add(1)
			if n > 1 && second != "" {
				fmt.Fprint(w, second)
				return
			}
			fmt.Fprintf(w, `{"id":42,"run_attempt":1,"head_sha":%q,"status":"completed","conclusion":"failure"}`, prtest.Head)
		case "/repos/a/b/actions/runs/42/rerun-failed-jobs":
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+secret || f.reads.Load() != 2 {
				t.Error("missing recheck or wrong authorization")
			}
			f.posts.Add(1)
			row, e := st.Rerun(r.Context(), 1)
			if e != nil || row.Status != "unknown" {
				t.Error("POST before unknown", e)
			}
			if f.redirect.Load() && f.posts.Load() == 1 {
				http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
				return
			}
			if lose {
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(201)
		default:
			t.Error("unexpected endpoint")
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	client := github.NewClient([]*github.App{github.NewApp("app", "a", "a", 1, key, "fixture")}, github.Options{APIURL: server.URL})
	f.agent = agentapi.New(st, ghread.Anonymous{APIURL: server.URL}, nil, "", nil)
	f.human = humanapi.New(st, nil)
	f.human.WithGitHub(client, nil, "owner")
	return f
}

func (f *rerunFixture) request(t *testing.T) store.Rerun {
	t.Helper()
	if _, err := f.SaveWatch(t.Context(), store.WatchInput{Repo: "a/b"}); err != nil {
		t.Fatal(err)
	}
	id, err := f.agent.RequestRerun(t.Context(), "A/B", 42, "flaky test")
	if err != nil {
		t.Fatal(err)
	}
	row, err := f.Rerun(t.Context(), id)
	if err != nil || row.Status != "requested" || row.Attempt != 1 || row.HeadSHA != prtest.Head || row.RequestedBy != "agent" {
		t.Fatal(row, err)
	}
	return row
}

func (f *rerunFixture) approve(t *testing.T, r store.Rerun) error {
	return f.human.ApproveRerun(t.Context(), r.ID, r.Binding(), humanapi.Approver{Login: "owner", CredentialID: "key"})
}

func TestRequestRerunValidatesRun(t *testing.T) {
	f := reruns(t, `{"id":42,"run_attempt":1,"head_sha":"`+prtest.Head+`","status":"completed","conclusion":"success"}`, false)
	if _, err := f.agent.RequestRerun(t.Context(), "a/b", 42, "retry"); err == nil {
		t.Fatal("untracked run")
	}
	if _, err := f.SaveWatch(t.Context(), store.WatchInput{Repo: "a/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.agent.RequestRerun(t.Context(), "a/b", 42, "retry"); err == nil {
		t.Fatal("successful run")
	}
}

func TestApproveRerunRechecksAttempt(t *testing.T) {
	for field, change := range map[string]any{"run_attempt": 2, "id": 43, "head_sha": prtest.Moved, "status": "in_progress", "conclusion": "cancelled"} {
		run := map[string]any{"id": 42, "run_attempt": 1, "head_sha": prtest.Head, "status": "completed", "conclusion": "failure"}
		run[field] = change
		body, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		f := reruns(t, string(body), false)
		r := f.request(t)
		if f.approve(t, r) == nil || f.posts.Load() != 0 {
			t.Fatal("changed run posted")
		}
		rows, err := f.Approvals(t.Context())
		if err != nil || len(rows) != 1 || rows[0].Outcome != "refused: run changed" {
			t.Fatal(rows, err)
		}
		if row, _ := f.Rerun(t.Context(), r.ID); row.Status != "refused" {
			t.Fatal(row)
		}
	}
}

func TestRerunWritesUnknownBeforePost(t *testing.T) {
	f := reruns(t, "", true)
	r := f.request(t)
	if f.approve(t, r) == nil || f.approve(t, r) == nil || f.posts.Load() != 1 {
		t.Fatal("unsafe retry")
	}
	if row, _ := f.Rerun(t.Context(), r.ID); row.Status != "unknown" {
		t.Fatal(row)
	}
	if _, err := f.agent.RequestRerun(t.Context(), r.Repo, r.RunID, "retry"); err == nil {
		t.Fatal("duplicate uncertain attempt")
	}
}

func TestRerunTokenNarrowedToActions(t *testing.T) {
	f := reruns(t, "", false)
	r := f.request(t)
	if err := f.human.ApproveRerun(t.Context(), r.ID, r.Binding(), humanapi.Approver{}); err == nil || f.tokens.Load() != 0 {
		t.Fatal("passkey bypass")
	}
	if err := f.approve(t, r); err != nil || f.posts.Load() != 1 || f.tokens.Load() != 1 {
		t.Fatal("rerun", err)
	}
	if row, _ := f.Rerun(t.Context(), r.ID); row.Status != "done" {
		t.Fatal(row)
	}
}

func TestInterruptedRerunRequiresFreshApproval(t *testing.T) {
	ctx := t.Context()
	f := reruns(t, "", false)
	r := f.request(t)
	if err := f.TransitionRerun(ctx, r.ID, "requested", "approved"); err != nil {
		t.Fatal(err)
	}
	if err := f.RecoverReruns(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Rerun(ctx, r.ID); got.Status != "requested" || f.posts.Load() != 0 {
		t.Fatal("lost or acted on interrupted approval")
	}
	if err := f.TransitionRerun(ctx, r.ID, "requested", "approved"); err != nil {
		t.Fatal(err)
	}
	if err := f.TransitionRerun(ctx, r.ID, "approved", "unknown"); err != nil {
		t.Fatal(err)
	}
	if err := f.RecoverReruns(ctx); err != nil {
		t.Fatal(err)
	}
	if f.approve(t, r) == nil || f.posts.Load() != 0 {
		t.Fatal("resubmitted uncertain attempt")
	}
}

func TestRerunDoesNotFollowPOSTRedirect(t *testing.T) {
	f := reruns(t, "", false)
	f.redirect.Store(true)
	r := f.request(t)
	if f.approve(t, r) == nil || f.posts.Load() != 1 {
		t.Fatal("redirect replayed POST")
	}
	if row, _ := f.Rerun(t.Context(), r.ID); row.Status != "unknown" {
		t.Fatal(row)
	}
}
