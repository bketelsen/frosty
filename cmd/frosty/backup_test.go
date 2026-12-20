package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func TestBackupCommand(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir)
	st, err := store.Open(t.Context(), filepath.Join(dir, "frosty.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(t.Context(), store.Event{Kind: "test", Summary: "kept"}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	out := filepath.Join(t.TempDir(), "snapshot.db")
	if err := runBackup(t.Context(), []string{"-config", path, "-out", out}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		t.Fatalf("snapshot missing: %v", err)
	}
}

func TestBackupCommandNeedsOut(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	err := runBackup(t.Context(), []string{"-config", path}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "-out") {
		t.Fatalf("err = %v, want a message about -out", err)
	}
}
