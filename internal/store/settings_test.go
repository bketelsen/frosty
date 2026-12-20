package store

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/bketelsen/frosty/internal/config"
)

func TestApplySettingsIsAtomicForReaders(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	defaults := config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 200 {
			set := map[string]string{"max_tasks": "1", "max_tasks_per_repo": "1"}
			if i%2 == 1 {
				set = map[string]string{"max_tasks": "4", "max_tasks_per_repo": "2"}
			}
			if err := s.ApplySettings(ctx, set, nil); err != nil {
				t.Error(err)
				return
			}
		}
	})
	for range 200 {
		l, err := s.Limits(ctx, defaults)
		if err != nil {
			t.Fatal(err)
		}
		if l != (config.Limits{MaxTasks: 1, MaxTasksPerRepo: 1, Budget: 4}) && l != defaults {
			t.Fatalf("read a mixed pair %+v", l)
		}
	}
	wg.Wait()
}

func TestLimitStateValuesAgreeWithMarkers(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	defaults := config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 200 {
			var err error
			if i%2 == 0 {
				err = s.ApplySettings(ctx, map[string]string{"budget": "9"}, nil)
			} else {
				err = s.ApplySettings(ctx, nil, []string{"budget"})
			}
			if err != nil {
				t.Error(err)
				return
			}
		}
	})
	for range 200 {
		l, over, err := s.LimitState(ctx, defaults)
		if err != nil {
			t.Fatal(err)
		}
		if over["budget"] != (l.Budget == 9) || !over["budget"] && l.Budget != 4 {
			t.Fatalf("torn read: %+v %v", l, over)
		}
	}
	wg.Wait()
}

func TestApplySettingsWritesNothingOnFailure(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	for k, v := range map[string]string{"max_tasks": "3", "max_tasks_per_repo": "2"} {
		if err := s.SetSetting(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	// The clear runs before the failing insert, so a write precedes the failure.
	if _, err := s.db.ExecContext(ctx, "CREATE TRIGGER refuse BEFORE INSERT ON settings WHEN NEW.key='budget' BEGIN SELECT RAISE(ABORT,'no'); END"); err != nil {
		t.Fatal(err)
	}
	err := s.ApplySettings(ctx, map[string]string{"budget": "2"}, []string{"max_tasks_per_repo"})
	if err == nil {
		t.Fatal("expected failure")
	}
	if v, ok, _ := s.Setting(ctx, "max_tasks_per_repo"); !ok || v != "2" {
		t.Fatalf("partial write: %q %v", v, ok)
	}
	if _, ok, _ := s.Setting(ctx, "budget"); ok {
		t.Fatal("budget written")
	}
}
