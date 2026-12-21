package web

import (
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func TestBaseStatusBehindWhenBaseBranchMoved(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.HeadComparison = "behind"
	d := humanDashboard(t, f)
	for _, path := range []string{"/prs", "/prs/frostyard/sled/42"} {
		body := get(d, path).Body.String()
		if !strings.Contains(body, "Behind main") || strings.Contains(body, "Up to date") {
			t.Fatalf("%s: want Behind main only", path)
		}
	}
	if !f.Compared {
		t.Fatal("diff was not requested for the merge base")
	}
}

func TestBaseStatusUpToDateWithBaseBranch(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.HeadComparison = "ahead"
	d := humanDashboard(t, f)
	for _, path := range []string{"/prs", "/prs/frostyard/sled/42"} {
		body := get(d, path).Body.String()
		if !strings.Contains(body, "Up to date with main") || strings.Contains(body, "Behind main") {
			t.Fatalf("%s: want Up to date with main", path)
		}
	}
}

func TestBaseStatusUnknownWhenBranchCompareFails(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.HeadComparison = "error"
	d := humanDashboard(t, f)
	body := get(d, "/prs/frostyard/sled/42").Body.String()
	if !strings.Contains(body, "Unknown") || strings.Contains(body, "Up to date") || strings.Contains(body, "Behind main") {
		t.Fatal("want Unknown")
	}
}
