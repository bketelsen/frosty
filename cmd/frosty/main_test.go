package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunNoArgsPrintsUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(t.Context(), nil, &out, &errb); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	for _, want := range []string{"usage: frosty <command>", "serve", "version"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("usage %q missing %q", errb.String(), want)
		}
	}
}

func TestRunUnknownCommandFails(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(t.Context(), []string{"bogus"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), `unknown command "bogus"`) {
		t.Fatalf("exit = %d, stderr = %q", code, errb.String())
	}
}

func TestRunVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(t.Context(), []string{"version"}, &out, &errb); code != 0 || out.String() != "frosty dev\n" {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errb.String())
	}
}

func TestStagehelperCommandRefusesBadRoot(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(t.Context(), []string{"stagehelper", "remove", "--root", "relative", "--dir", ".frosty/1/implement-1"}, &out, &errb)
	if code == 0 || out.Len() != 0 || !strings.Contains(errb.String(), "absolute") || strings.Count(errb.String(), "\n") != 1 {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errb.String())
	}
}
