package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestGitHubUserTokenRoundTrip(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	if _, ok, err := s.GitHubUserToken(ctx, "example"); err != nil || ok {
		t.Fatalf("missing token: found=%v err=%v", ok, err)
	}
	at := time.Date(2030, 1, 2, 3, 4, 5, 123, time.FixedZone("test", -5*60*60))
	want := GitHubUserToken{
		App: "example", Login: "octocat", Refresh: "fixture-refresh",
		RefreshExpiresAt: at.Add(24 * time.Hour), UpdatedAt: at,
	}
	for _, refresh := range []string{"fixture-refresh", "fixture-rotated-refresh"} {
		want.Refresh = refresh
		if err := s.SaveGitHubUserToken(ctx, want); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.GitHubUserToken(ctx, want.App)
		if err != nil || !ok || got.App != want.App || got.Login != want.Login || got.Refresh != want.Refresh ||
			got.RefreshExpiresAt != want.RefreshExpiresAt.UTC() || got.UpdatedAt != want.UpdatedAt.UTC() {
			t.Fatalf("token did not round trip: found=%v err=%v", ok, err)
		}
		if fmt.Sprintf("%v %+v %#v", got, got, got) != "[redacted] [redacted] [redacted]" {
			t.Fatal("stored token formatting did not redact credentials")
		}
		for _, verb := range []string{"%d", "%x"} {
			if fmt.Sprintf(verb, got) != "[redacted]" || fmt.Sprintf(verb, &got) != "[redacted]" {
				t.Fatalf("stored token formatting did not redact credentials for %s", verb)
			}
		}
	}
}

func TestReplaceInstallationReposRemovesStale(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	first := []InstallationRepo{
		{FullName: "Example/One", DefaultBranch: "main", Private: true},
		{FullName: "example/stale", DefaultBranch: "main"},
	}
	if err := s.ReplaceInstallationRepos(ctx, "example-app", 1, "example", first); err != nil {
		t.Fatal(err)
	}
	other := []InstallationRepo{{FullName: "other/repo", DefaultBranch: "main"}}
	if err := s.ReplaceInstallationRepos(ctx, "other-app", 1, "other", other); err != nil {
		t.Fatal(err)
	}
	updated := []InstallationRepo{{FullName: "Example/One", DefaultBranch: "release", Private: true}}
	if err := s.ReplaceInstallationRepos(ctx, "example-app", 1, "example", updated); err != nil {
		t.Fatal(err)
	}
	want := []InstallationRepo{
		{FullName: "example/one", App: "example-app", InstallationID: 1, Account: "example", DefaultBranch: "release", Private: true},
		{FullName: "other/repo", App: "other-app", InstallationID: 1, Account: "other", DefaultBranch: "main"},
	}
	got, err := s.InstallationRepos(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("repositories: got %v, want %v, err %v", got, want, err)
	}

	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_repo BEFORE INSERT ON github_installation_repos
		WHEN NEW.full_name = 'example/rejected' BEGIN SELECT RAISE(ABORT, 'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceInstallationRepos(ctx, "example-app", 1, "example", []InstallationRepo{
		{FullName: "example/rejected", DefaultBranch: "main"},
	}); err == nil {
		t.Fatal("successful replacement despite an insert failure")
	}
	got, err = s.InstallationRepos(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("repositories after rollback: got %v, want %v, err %v", got, want, err)
	}
	if err := s.ReplaceInstallationRepos(ctx, "example-app", 1, "example", nil); err != nil {
		t.Fatal(err)
	}
	got, err = s.InstallationRepos(ctx)
	if err != nil || !reflect.DeepEqual(got, want[1:]) {
		t.Fatalf("repositories after removal: got %v, want %v, err %v", got, want[1:], err)
	}
}

func TestRecordDeliveryDedupes(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	for _, want := range []bool{true, false} {
		got, err := s.RecordDelivery(ctx, "example-delivery", "push", "Example/Repo")
		if err != nil || got != want {
			t.Fatalf("fresh=%v, want %v, err=%v", got, want, err)
		}
	}
	var repo string
	if err := s.db.QueryRowContext(ctx, "SELECT repo FROM webhook_deliveries").Scan(&repo); err != nil || repo != "example/repo" {
		t.Fatalf("repo=%q err=%v", repo, err)
	}
}

func TestPruneDeliveries(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	second := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	cutoff := second.Add(time.Millisecond)
	dates := map[string]time.Time{
		"zero-fraction":  second,
		"short-fraction": cutoff,
		"long-fraction":  cutoff.Add(time.Nanosecond),
	}
	for id, at := range dates {
		if _, err := s.db.ExecContext(ctx, "INSERT INTO webhook_deliveries VALUES (?, ?, 'push', 'example/repo')",
			id, at.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PruneDeliveries(ctx, cutoff.In(time.FixedZone("test", -3600))); err != nil {
		t.Fatal(err)
	}
	for id, at := range dates {
		got, err := s.RecordDelivery(ctx, id, "push", "example/repo")
		if err != nil || got != at.Before(cutoff) {
			t.Errorf("%s: fresh=%v, want %v, err=%v", id, got, at.Before(cutoff), err)
		}
	}
}

func TestGitHubStoreNotifiesAfterWrites(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	changes, unsubscribe := s.Changes()
	defer unsubscribe()
	for _, write := range []struct {
		name string
		run  func() error
	}{
		{"save token", func() error {
			return s.SaveGitHubUserToken(ctx, GitHubUserToken{App: "example", Login: "octocat", Refresh: "fixture-refresh"})
		}},
		{"replace repositories", func() error {
			return s.ReplaceInstallationRepos(ctx, "example", 1, "octocat", []InstallationRepo{{FullName: "example/repo"}})
		}},
		{"record delivery", func() error {
			_, err := s.RecordDelivery(ctx, "fixture-delivery", "push", "example/repo")
			return err
		}},
		{"prune deliveries", func() error {
			return s.PruneDeliveries(ctx, time.Now().Add(time.Hour))
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			if err := write.run(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-changes:
			default:
				t.Fatal("write did not notify store subscribers")
			}
		})
	}
}

func TestRevocationRollsBackWithEvent(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err := s.SaveGitHubUserToken(ctx, GitHubUserToken{App: "first", Login: "user", Refresh: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_event BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.RevokeGitHubUserToken(ctx, "first", "retry"); err == nil || fresh {
		t.Fatal("reported successful revocation after failed event")
	}
	if _, ok, err := s.GitHubUserToken(ctx, "first"); err != nil || !ok {
		t.Fatal("lost link after failed event")
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER fail_event"); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.RevokeGitHubUserToken(ctx, "first", "retry"); err != nil || !fresh {
		t.Fatal("failed to retry revocation")
	}
	if _, ok, err := s.GitHubUserToken(ctx, "first"); err != nil || ok {
		t.Fatal("link remained after retry")
	}
}
