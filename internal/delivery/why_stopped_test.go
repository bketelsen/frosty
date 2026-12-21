package delivery

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWhyStoppedExcerptIsScrubbedAndBounded(t *testing.T) {
	token := "ghp_" + strings.Repeat("a", 36)
	f := fixtureWithCheck(t, 1, successful, `echo "`+strings.Repeat("é", 3000)+`" >&2; printf 'leaked gh' >&2; printf 'p_' >&2; printf 'a%.0s' $(seq 36) >&2; echo >&2; exit 1`)
	got := f.run(t, "budget_exhausted")
	steps, err := f.Store.Steps(t.Context(), got.ID)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, st := range steps {
		if st.Name != "acceptance" {
			if st.Excerpt != "" {
				t.Fatal("excerpt on", st.Name)
			}
			continue
		}
		found = true
		if st.Status != "failed" || st.Excerpt == "" || len(st.Excerpt) > 4096 || !utf8.ValidString(st.Excerpt) || strings.Contains(st.Excerpt, token) {
			t.Fatalf("bad excerpt %d %q", len(st.Excerpt), st.Excerpt[:min(80, len(st.Excerpt))])
		}
	}
	if !found {
		t.Fatal("no acceptance step")
	}
}
