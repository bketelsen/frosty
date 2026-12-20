package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func TestPRListReadsGitHubOnlyForOpenPRs(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	d := humanDashboard(t, f)
	const repo = "frostyard/old"
	n := 0
	save := func(count int, titled bool) (want map[int][2]string) {
		want = map[int][2]string{}
		for i := 0; i < count; i++ {
			n++
			task := store.Task{Name: fmt.Sprintf("name-%d", n), Repo: repo, PlanJSON: `{}`}
			title := fmt.Sprintf("title %d", n)
			if titled && i == 0 {
				title = ""
			}
			task.Title = title
			b, err := f.CreateBatch(ctx, fmt.Sprintf("digest-%d", n), []store.Task{task})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
				t.Fatal(err)
			}
			tasks, err := f.TasksByStatus(ctx, "queued")
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			for _, k := range tasks {
				if k.Name == task.Name {
					id = k.ID
				}
			}
			state, ci := "merged", "passed"
			if n%3 == 0 {
				state = "closed"
			}
			if n%2 == 0 {
				ci = "failed"
			}
			num := 99 + n
			if err := f.SavePR(ctx, store.PR{TaskID: id, Repo: repo, Number: num, URL: "https://github.com/" + repo, Branch: fmt.Sprintf("b%d", n), HeadSHA: fmt.Sprintf("%040d", n), BaseBranch: "main", State: state, CIState: ci, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if title == "" {
				title = task.Name
			}
			want[num] = [2]string{state, title}
		}
		return want
	}
	check := func(want map[int][2]string, reads int) {
		t.Helper()
		doc := parsePage(t, get(d, "/prs").Body.String())
		f.Mu.Lock()
		got := f.PullReads
		f.Mu.Unlock()
		if got != reads {
			t.Fatalf("PullReads = %d, want %d", got, reads)
		}
		rows := func(id string) []string {
			var out []string
			for _, r := range findAll(byID(doc, id), func(n *html.Node) bool { return n.Data == "tr" }) {
				out = append(out, text(r))
			}
			return out
		}
		open := strings.Join(rows("open-prs"), "\n")
		if !strings.Contains(open, "sled#42") {
			t.Error("PR 42 not under open:", open)
		}
		settled := rows("settled-prs")
		for num, w := range want {
			found := false
			for _, r := range settled {
				if strings.Contains(r, fmt.Sprintf("%s#%d", repo, num)) {
					found = true
					if !strings.Contains(r, w[0]) || !strings.Contains(r, w[1]+" ") && !strings.Contains(r, w[1]+repo) || !strings.Contains(r, "—") {
						t.Errorf("row #%d = %q, want state %q title %q", num, r, w[0], w[1])
					}
				}
			}
			if !found {
				t.Errorf("PR #%d not under settled", num)
			}
		}
	}
	want := save(6, true)
	check(want, 1)
	for k, v := range save(10, false) {
		want[k] = v
	}
	check(want, 2)
}
