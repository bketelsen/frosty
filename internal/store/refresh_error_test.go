package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSetRefreshOutcomeWritesOnlyRefreshError(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "abc", []Task{{Repo: "o/r", Name: "task"}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := tasks[0].ID
	if _, err = s.db.ExecContext(ctx, "UPDATE tasks SET status='updating',step='publish',error='old',summary='sum' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	before, err := s.Task(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"boom", ""} {
		if err = s.SetRefreshOutcome(ctx, id, msg); err != nil {
			t.Fatal(err)
		}
		got, err := s.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.RefreshError != msg {
			t.Errorf("RefreshError = %q, want %q", got.RefreshError, msg)
		}
		got.RefreshError = ""
		if got != before {
			t.Errorf("other fields changed: %+v vs %+v", got, before)
		}
	}
}

func TestTaskJSONOmitsRefreshError(t *testing.T) {
	data, err := json.Marshal(Task{ID: 1, RefreshError: "secret note"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "refresh_error") || strings.Contains(string(data), "secret note") {
		t.Errorf("serialized %s", data)
	}
}
