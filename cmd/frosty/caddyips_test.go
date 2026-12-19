package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type caddyMetaTransport func(*http.Request) (*http.Response, error)

func (transport caddyMetaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func useCaddyIPsTestCommand(t *testing.T, body string, reload func(context.Context, []string) error) {
	t.Helper()
	hc := &http.Client{Transport: caddyMetaTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://api.example/meta" || req.Method != http.MethodGet {
			t.Errorf("request = %s %s, want GET https://api.example/meta", req.Method, req.URL)
		}
		for header, want := range map[string]string{
			"User-Agent":           "frosty/" + version,
			"Accept":               "application/vnd.github+json",
			"X-GitHub-Api-Version": "2022-11-28",
		} {
			if got := req.Header.Get(header); got != want {
				t.Errorf("%s = %q, want %q", header, got, want)
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	command, ok := commands["caddy-ips"]
	if !ok {
		t.Fatal("caddy-ips is missing from command dispatch")
	}
	commands["caddy-ips"] = newCaddyIPsCommand(hc, reload)
	t.Cleanup(func() { commands["caddy-ips"] = command })
}

func TestCommandKeepsFileOnFetchError(t *testing.T) {
	for _, body := range []string{`{"hooks":[]}`, `{"hooks":["not-a-cidr"]}`, `{"hooks":["192.0.2.0/24"]} garbage`} {
		t.Run(body, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hooks.caddy")
			const preserved = "existing snippet\n"
			if err := os.WriteFile(path, []byte(preserved), 0644); err != nil {
				t.Fatal(err)
			}
			useCaddyIPsTestCommand(t, body, func(context.Context, []string) error {
				t.Error("reload called after failed fetch")
				return nil
			})
			var stderr bytes.Buffer
			args := []string{"caddy-ips", "-out", path, "-api", "https://api.example", "-reload", "reload-test caddy"}
			if c := run(t.Context(), args, io.Discard, &stderr); c != 1 {
				t.Fatalf("exit = %d, stderr = %q, want 1", c, stderr.String())
			}
			if content, err := os.ReadFile(path); err != nil || string(content) != preserved {
				t.Fatalf("file = %q, %v, want %q", content, err, preserved)
			}
		})
	}
}

func TestCommandReloadsOnlyAfterChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.caddy")
	reloads := 0
	useCaddyIPsTestCommand(t, `{"hooks":["192.0.2.0/24"]}`, func(_ context.Context, args []string) error {
		reloads++
		if want := []string{"reload-test", "caddy", ";"}; !slices.Equal(args, want) {
			t.Errorf("reload arguments = %q, want %q", args, want)
		}
		if content, err := os.ReadFile(path); err != nil || !strings.Contains(string(content), "client_ip 192.0.2.0/24") {
			t.Errorf("file before reload = %q, %v, want client_ip snippet", content, err)
		}
		return nil
	})
	for _, args := range [][]string{
		{"caddy-ips", "-out", path, "-api", "https://api.example", "-matcher", "client_ip", "-reload", "reload-test  caddy ;"},
		{"caddy-ips", "-out", path, "-api", "https://api.example", "-matcher", "client_ip", "-reload", "reload-test  caddy ;"},
		{"caddy-ips", "-out", path, "-api", "https://api.example"},
	} {
		var stderr bytes.Buffer
		if c := run(t.Context(), args, io.Discard, &stderr); c != 0 {
			t.Fatalf("exit = %d, stderr = %q, want 0", c, stderr.String())
		}
	}
	if reloads != 1 {
		t.Fatalf("reloads = %d, want 1", reloads)
	}
}

func TestCommandRestoresSnippetOnReloadFailure(t *testing.T) {
	for _, state := range []string{"missing", "existing", "empty"} {
		t.Run(state, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hooks.caddy")
			old := ""
			if state == "existing" {
				old = "previous contents\n"
			}
			if state != "missing" {
				if err := os.WriteFile(path, []byte(old), 0644); err != nil {
					t.Fatal(err)
				}
			}
			failure := errors.New("reload failed")
			calls := 0
			useCaddyIPsTestCommand(t, `{"hooks":["192.0.2.0/24"]}`, func(context.Context, []string) error {
				calls++
				if calls == 1 {
					return failure
				}
				return nil
			})
			args := []string{"-out", path, "-api", "https://api.example", "-reload", "reload-test"}
			runCommand := func() error { return commands["caddy-ips"](t.Context(), args, io.Discard, io.Discard) }
			if err := runCommand(); !errors.Is(err, failure) {
				t.Errorf("lost reload error: %v", err)
			}
			data, err := os.ReadFile(path)
			if state == "missing" && !os.IsNotExist(err) || state != "missing" && (err != nil || string(data) != old) {
				t.Errorf("previous state not restored: %q %v", data, err)
			}
			if err := runCommand(); err != nil || calls != 2 {
				t.Errorf("retry: %d reloads, %v", calls, err)
			}
		})
	}
}
