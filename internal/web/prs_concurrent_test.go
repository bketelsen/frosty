package web

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

// TestPRListConcurrentReadsOpenRowsTogether proves the list reads stored-open
// PRs at the same time: every pull read waits until two reads overlap.
func TestPRListConcurrentReadsOpenRowsTogether(t *testing.T) {
	ctx := t.Context()
	const repo = "frostyard/sled"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const base = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	root := "/repos/" + repo

	var mu sync.Mutex
	reads := map[string]int{}
	inFlight := 0
	overlap := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch path {
		case root + "/installation":
			fmt.Fprint(w, `{"id":1}`)
		case "/app/installations/1/access_tokens":
			fmt.Fprintf(w, `{"token":"read-only","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case root + "/pulls/1", root + "/pulls/2", root + "/pulls/3":
			mu.Lock()
			reads[path]++
			inFlight++
			if inFlight >= 2 {
				once.Do(func() { close(overlap) })
			}
			mu.Unlock()
			select {
			case <-overlap:
			case <-time.After(5 * time.Second):
				t.Error("pull reads never overlapped")
			}
			mu.Lock()
			inFlight--
			mu.Unlock()
			if path == root+"/pulls/2" {
				http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
				return
			}
			n := path[len(path)-1:]
			fmt.Fprintf(w, `{"number":%s,"title":"title-%s","state":"open","draft":false,"merged":false,"node_id":"node","head":{"sha":%q,"ref":"b%s","repo":{"full_name":%q}},"base":{"sha":%q,"ref":"main","repo":{"full_name":%q}}}`, n, n, head, n, repo, base, repo)
		case root + "/compare/main..." + head:
			fmt.Fprint(w, `{"status":"ahead"}`)
		case root + "/compare/" + base + "..." + head:
			fmt.Fprint(w, `{"status":"identical","merge_base_commit":{"sha":"`+base+`"}}`)
		case root + "/pulls/1/reviews", root + "/pulls/3/reviews":
			fmt.Fprint(w, "[]")
		default:
			t.Errorf("unexpected GitHub request %s", path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	client := github.NewClient([]*github.App{github.NewApp("frostyard", "frostyard", "frostyard", 1, key, "fixture")}, github.Options{APIURL: srv.URL, WebURL: srv.URL})

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	var tasks []store.Task
	for i := 1; i <= 4; i++ {
		tasks = append(tasks, store.Task{Name: fmt.Sprintf("name-%d", i), Repo: repo, PlanJSON: `{}`})
	}
	b, err := st.CreateBatch(ctx, "digest", tasks)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	queued, err := st.TasksByStatus(ctx, "queued")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, k := range queued {
		ids[k.Name] = k.ID
	}
	now := time.Now()
	for i := 1; i <= 4; i++ {
		state := "open"
		if i == 4 {
			state = "merged"
		}
		pr := store.PR{TaskID: ids[fmt.Sprintf("name-%d", i)], Repo: repo, Number: i, URL: "https://github.com/" + repo, Branch: fmt.Sprintf("b%d", i), HeadSHA: head, BaseBranch: "main", State: state, CIState: "passed", CreatedAt: now, UpdatedAt: now.Add(time.Duration(i) * time.Minute)}
		if err := st.SavePR(ctx, pr); err != nil {
			t.Fatal(err)
		}
	}

	s, err := New(st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	s.WithGitHub(GitHubDeps{Client: client, Store: st})
	w := get(identified(s.Handler()), "/prs")
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	doc := parsePage(t, w.Body.String())
	rows := func(id string) []string {
		var out []string
		for _, r := range findAll(byID(doc, id), func(n *html.Node) bool { return n.Data == "tr" }) {
			if len(findAll(r, func(a *html.Node) bool { return a.Data == "a" })) > 0 {
				out = append(out, text(r))
			}
		}
		return out
	}
	open := rows("open-prs")
	if len(open) != 3 {
		t.Fatalf("open rows = %q", open)
	}
	// Newest UpdatedAt first: #3, #2, #1.
	for i, num := range []int{3, 2, 1} {
		if !strings.Contains(open[i], fmt.Sprintf("%s#%d", repo, num)) {
			t.Errorf("open row %d = %q, want #%d", i, open[i], num)
		}
	}
	for _, c := range []struct {
		row   string
		title string
	}{{open[0], "title-3"}, {open[2], "title-1"}} {
		if !strings.Contains(c.row, c.title) || !strings.Contains(c.row, "Up to date with") {
			t.Errorf("row = %q, want %s and Up to date with", c.row, c.title)
		}
	}
	if !strings.Contains(open[1], "Unavailable") || strings.Contains(open[1], "title-") {
		t.Errorf("row #2 = %q, want Unavailable", open[1])
	}
	settled := rows("settled-prs")
	if len(settled) != 1 || !strings.Contains(settled[0], fmt.Sprintf("%s#4", repo)) {
		t.Errorf("settled rows = %q", settled)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{root + "/pulls/1", root + "/pulls/2", root + "/pulls/3"} {
		if reads[p] != 1 {
			t.Errorf("%s read %d times, want 1", p, reads[p])
		}
	}
}
