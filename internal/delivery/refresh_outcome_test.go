package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/github"
)

func TestRecordRefreshOutcome(t *testing.T) {
	f := newUpdate(t, 3, successful)
	s := &Scheduler{Store: f.Store}
	id := f.task.ID
	note := func() string {
		t.Helper()
		task, err := f.Store.Task(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return task.RefreshError
	}
	before, err := f.Store.Task(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	api := fmt.Errorf("refresh: %w", &github.APIError{Status: 502, Message: "private response body"})
	s.recordRefreshOutcome(t.Context(), id, api)
	if got := note(); got != "GitHub API error (502)" {
		t.Errorf("API error note %q", got)
	}
	token := "ghp_" + strings.Repeat("a", 36)
	s.recordRefreshOutcome(t.Context(), id, errors.New("push failed with "+token))
	if got := note(); !strings.HasPrefix(got, "push failed") || strings.Contains(got, token) {
		t.Errorf("plain error note %q", got)
	}
	done, cancel := context.WithCancel(t.Context())
	cancel()
	s.recordRefreshOutcome(done, id, errors.New("late"))
	if got := note(); strings.Contains(got, "late") {
		t.Errorf("a done context wrote %q", got)
	}
	s.recordRefreshOutcome(t.Context(), id, nil)
	if got := note(); got != "" {
		t.Errorf("nil should clear, got %q", got)
	}
	after, err := f.Store.Task(t.Context(), id)
	if err != nil || after.Status != before.Status || after.Error != before.Error || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("other fields changed: %+v vs %+v (%v)", after, before, err)
	}
}
