package ci

import (
	"testing"
	"time"
)

func TestRecheckWatcherDecidesAfterRecheck(t *testing.T) {
	for _, tc := range []struct {
		name, run, status, state string
	}{
		{"green", `{"name":"build","status":"completed","conclusion":"success","check_suite":{"id":101}}`, "your_review", "passed"},
		{"failing", `{"name":"build","status":"completed","conclusion":"failure","check_suite":{"id":101}}`, "ci_failed", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pr := watchTask(t, time.Minute)
			pr.CIState = "failed"
			if err := w.Store.RecordCI(t.Context(), pr, "ci_failed", "Failed", nil); err != nil {
				t.Fatal(err)
			}
			if err := w.Store.RecheckCI(t.Context(), pr.TaskID); err != nil {
				t.Fatal(err)
			}
			w.GitHub = fakeGitHub(t, nil, tc.run, nil, "identical")
			got := checkState(t, w, pr.TaskID, tc.status, tc.state)
			if tc.status == "ci_failed" && (len(got.Failures) != 1 || got.Failures[0].Name != "build") {
				t.Errorf("failures %+v", got.Failures)
			}
		})
	}
}
