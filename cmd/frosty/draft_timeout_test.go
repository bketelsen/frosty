package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

// The configured override reaches both the scheduler and the watcher, counts
// from the stored creation time across a restart, and leaves the other
// repository at the default.
func TestDraftCITimeoutSurvivesRestart(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "frosty.toml")
	// The half minute is off the one-minute poll grid.
	if err := os.WriteFile(path, []byte("[draft_ci_timeouts]\n\"O/Slow\" = \"3h0m30s\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		var polls atomic.Int32
		// One failed installation lookup per poll keeps a task pending.
		httpClient := &http.Client{Transport: pollTransport(func(*http.Request) (*http.Response, error) {
			polls.Add(1)
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}
		client := github.NewClient([]*github.App{github.NewApp("app", "o", "client", 1, key, "")}, github.Options{HTTP: httpClient})
		serve := func() (*store.Store, func()) {
			t.Helper()
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(t.Context(), filepath.Join(dir, "store"))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			s := delivery.Scheduler{Store: st, CI: newWatcher(cfg, st, client, nil, slog.New(slog.DiscardHandler))}
			go func() { defer close(done); s.WatchCI(ctx) }()
			return st, func() { cancel(); <-done; st.Close() }
		}
		status := func(st *store.Store, id int64, want string) {
			t.Helper()
			synctest.Wait()
			task, err := st.Task(t.Context(), id)
			if err != nil || task.Status != want {
				t.Fatalf("after %s: task %d is %q, want %q (%v)", time.Since(began(t, st, id)), id, task.Status, want, err)
			}
		}

		st, stop := serve()
		// Also after t.Fatal: a goroutine left in the bubble makes synctest panic.
		defer func() { stop() }()
		ids := map[string]int64{}
		ids["o/slow"] = trackPR(t, st, "o/slow").TaskID
		// Keep the two PRs' polls, and so their writes, half a minute apart.
		// SQLite's busy handler sleeps on the bubble's clock, so synctest.Wait
		// can return while a write that met another one is still waiting.
		time.Sleep(30 * time.Second)
		ids["o/other"] = trackPR(t, st, "o/other").TaskID
		start, otherStart := began(t, st, ids["o/slow"]), began(t, st, ids["o/other"])
		at := func(elapsed time.Duration) { time.Sleep(time.Until(start.Add(elapsed))) }

		time.Sleep(time.Until(otherStart.Add(45*time.Minute - time.Second)))
		status(st, ids["o/other"], "ci")
		time.Sleep(time.Until(otherStart.Add(45 * time.Minute)))
		status(st, ids["o/other"], "ci_failed")
		status(st, ids["o/slow"], "ci")
		at(127*time.Minute + 10*time.Second)
		status(st, ids["o/slow"], "ci")

		stop()
		st, stop = serve()
		if got := began(t, st, ids["o/slow"]); !got.Equal(start) {
			t.Fatalf("restart moved the CI clock from %s to %s", start, got)
		}
		at(3*time.Hour + 29*time.Second)
		status(st, ids["o/slow"], "ci")
		at(3*time.Hour + 30*time.Second)
		status(st, ids["o/slow"], "ci_failed")

		// One poll a minute for each waiting PR, plus the first poll of
		// each process.
		total := polls.Load()
		if total < 180 || total > 45+181+5 {
			t.Errorf("got %d polls", total)
		}
		at(4 * time.Hour)
		synctest.Wait()
		if polls.Load() != total {
			t.Error("polled after both waits ended")
		}
	})
}

func began(t *testing.T, st *store.Store, id int64) time.Time {
	t.Helper()
	p, ok, err := st.PRByTask(t.Context(), id)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	return p.CreatedAt
}
