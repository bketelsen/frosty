package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

// settledPRPage seeds one PR and returns the /prs row, PR page and task page text.
func settledPRPage(t *testing.T, state, ci, head string) (list, pr, task string) {
	t.Helper()
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	f.Merged, f.Closed = state == "merged", state == "closed"
	f.Head = head
	d := humanDashboard(t, f)
	tk, err := f.Task(ctx, f.PR.TaskID)
	if err != nil || tk.Candidate != prtest.Head {
		t.Fatal(tk.Candidate, err)
	}
	p := f.PR
	p.State, p.CIState, p.Draft, p.HeadSHA, p.UpdatedAt = state, ci, false, head, time.Now()
	if err := f.SavePR(ctx, p); err != nil {
		t.Fatal(err)
	}
	rows := findAll(parsePage(t, get(d, "/prs").Body.String()), func(n *html.Node) bool { return n.Data == "tr" && strings.Contains(text(n), "#42") })
	if len(rows) != 1 {
		t.Fatal("rows:", len(rows))
	}
	task = text(byID(parsePage(t, get(d, fmt.Sprintf("/tasks/%d", tk.ID)).Body.String()), "task-pr"))
	return text(rows[0]), text(parsePage(t, get(d, "/prs/frostyard/sled/42").Body.String())), task
}

func TestSettledPRNotRecorded(t *testing.T) {
	list, _, task := settledPRPage(t, "merged", "pending", prtest.Head)
	if !strings.Contains(list, "not recorded") || !strings.Contains(task, "not recorded") {
		t.Fatal(list, task)
	}
	if strings.Contains(list, "(for ") {
		t.Fatal("suffix when candidate is the head:", list)
	}
}

func TestSettledPRPassedKept(t *testing.T) {
	list, _, task := settledPRPage(t, "merged", "passed", prtest.Head)
	if strings.Contains(list, "not recorded") || !strings.Contains(list, "passed") || strings.Contains(task, "not recorded") || !strings.Contains(task, "CI passed") {
		t.Fatal(list, task)
	}
}

func TestSettledPRVerdictNamesOtherHead(t *testing.T) {
	list, pr, _ := settledPRPage(t, "merged", "passed", "dcbf9c7aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	for _, s := range []string{list, pr} {
		if !strings.Contains(s, "approve (for aaaaaaa)") {
			t.Fatal("missing suffix:", s)
		}
	}
}
