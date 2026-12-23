package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func delegateConfig(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.toml")
	data := fmt.Sprintf("owner_login = \"brian@example\"\ndata_dir = %q\n[mcp]\nallowed_nodes = [\"office\", \"desk\"]\n", dir)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDelegateEnableDisable(t *testing.T) {
	dir := t.TempDir()
	cfg := delegateConfig(t, dir)
	cred := filepath.Join(t.TempDir(), "cred")
	var out, errOut bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		return runDelegate(t.Context(), args, &out, &errOut)
	}
	if err := run("status", "-config", cfg); err != nil || !strings.Contains(out.String(), "off") {
		t.Fatal(out.String(), err)
	}
	if err := run("enable", "-config", cfg, "-node", "phone", "-credential-file", cred); err == nil {
		t.Fatal("enabled for a node outside mcp.allowed_nodes")
	}
	if err := run("enable", "-config", cfg, "-node", "Office"); err == nil {
		t.Fatal("enabled without a credential file")
	}
	if err := run("enable", "-config", cfg, "-node", "Office", "-credential-file", cred); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cred)
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.TrimSpace(string(data))
	if info, _ := os.Stat(cred); info.Mode().Perm() != 0o600 || !strings.HasPrefix(secret, "frd_") || len(secret) < 40 {
		t.Fatalf("credential file mode %v, content length %d", info.Mode(), len(secret))
	}
	if strings.Contains(out.String(), secret) || strings.Contains(errOut.String(), secret) {
		t.Fatal("credential was printed")
	}
	// A second enable is refused and does not overwrite the file.
	cred2 := filepath.Join(t.TempDir(), "cred2")
	if err := run("enable", "-config", cfg, "-node", "desk", "-credential-file", cred2); err == nil {
		t.Fatal("two delegations active")
	}
	if _, err := os.Stat(cred2); err == nil {
		t.Fatal("left a credential file for a refused delegation")
	}
	if err := run("enable", "-config", cfg, "-node", "office", "-credential-file", cred); err == nil {
		t.Fatal("overwrote an existing credential file")
	}
	st, err := store.Open(t.Context(), filepath.Join(dir, "frosty.db"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(secret))
	if _, ok, _ := st.VerifyDelegate(t.Context(), hex.EncodeToString(sum[:]), "office"); !ok {
		t.Fatal("stored delegation does not verify")
	}
	if _, ok, _ := st.VerifyDelegate(t.Context(), hex.EncodeToString(sum[:]), "desk"); ok {
		t.Fatal("verified on another node")
	}
	st.Close()
	if err := run("status", "-config", cfg); err != nil || !strings.Contains(out.String(), "active for node Office") || strings.Contains(out.String(), secret) {
		t.Fatal(out.String(), err)
	}
	if err := run("disable", "-config", cfg); err != nil || !strings.Contains(out.String(), "revoked") {
		t.Fatal(out.String(), err)
	}
	st, err = store.Open(t.Context(), filepath.Join(dir, "frosty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, ok, _ := st.VerifyDelegate(t.Context(), hex.EncodeToString(sum[:]), "office"); ok {
		t.Fatal("revoked credential still verifies")
	}
	if err := run("disable", "-config", cfg); err != nil || !strings.Contains(out.String(), "No delegation") {
		t.Fatal(out.String(), err)
	}
}
