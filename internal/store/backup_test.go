package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBackupWritesOwnerOnlySnapshot(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(ctx, filepath.Join(dir, "frosty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.AppendEvent(ctx, Event{Kind: "test", Summary: "before backup"}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "backup.db")
	if err := s.Backup(ctx, out); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %v, want 0600", info.Mode().Perm())
	}
	copy, err := Open(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	events, err := copy.RecentEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Summary != "before backup" {
		t.Fatalf("events = %+v, err = %v", events, err)
	}
}

func TestBackupRefusesExistingFile(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(ctx, filepath.Join(dir, "frosty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := filepath.Join(dir, "exists.db")
	if err := os.WriteFile(out, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Backup(ctx, out); err == nil {
		t.Fatal("backup overwrote an existing file")
	}
	if b, _ := os.ReadFile(out); string(b) != "keep" {
		t.Fatal("existing file changed")
	}
}
