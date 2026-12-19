package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

type installationReplacement struct {
	app, account string
	id           int64
	repos        []store.InstallationRepo
}

type recordingInstallStore struct {
	replacements []installationReplacement
}

func (s *recordingInstallStore) ReplaceInstallationRepos(_ context.Context, app string, id int64, account string, repos []store.InstallationRepo) error {
	s.replacements = append(s.replacements, installationReplacement{app: app, id: id, account: account, repos: repos})
	return nil
}

func TestSyncInstallationsPagesAndReplaces(t *testing.T) {
	app, _ := newTestApp(t, "example", "fixture-app-id", 11)
	for _, scenario := range []struct {
		name, next, pageTwo string
		fail                bool
	}{
		{name: "all pages", pageTwo: "Example-Org/Second"},
		{name: "malformed later page", pageTwo: "invalid-name", fail: true},
		{name: "foreign pagination URL", next: "https://outside.example/installation/repositories?page=2", fail: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var serverURL string
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/app/installations":
					if r.Method != http.MethodGet || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer eyJ") {
						t.Error("expected an authenticated installation list request")
					}
					writeFakeJSON(t, w, http.StatusOK, []any{map[string]any{
						"id": 73, "account": map[string]string{"login": "Example-Org"},
					}})
				case "/app/installations/73/access_tokens":
					var body struct {
						Permissions  map[string]string `json:"permissions"`
						Repositories []string          `json:"repositories"`
					}
					if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer eyJ") ||
						json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Repositories) != 0 ||
						!reflect.DeepEqual(body.Permissions, map[string]string{"metadata": "read"}) {
						t.Error("expected an installation-wide metadata token request")
					}
					writeFakeJSON(t, w, http.StatusCreated, map[string]any{
						"token": "fixture-installation-token", "expires_at": fakeGitHubNow().Add(time.Hour),
					})
				case "/installation/repositories":
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-installation-token" {
						t.Error("expected an authenticated repository list request")
					}
					name, branch, private := scenario.pageTwo, "trunk", false
					if r.URL.Query().Get("page") != "2" {
						next := scenario.next
						if next == "" {
							next = serverURL + "/installation/repositories?page=2"
						}
						w.Header().Set("Link", "<"+next+">; rel=\"next\", <"+serverURL+"/installation/repositories?page=2>; rel=\"last\"")
						name, branch, private = "Example-Org/First", "main", true
					}
					writeFakeJSON(t, w, http.StatusOK, map[string]any{"repositories": []any{
						map[string]any{"full_name": name, "default_branch": branch, "private": private},
					}})
				default:
					t.Error("unexpected GitHub API request")
					w.WriteHeader(http.StatusNotFound)
				}
			})
			serverURL = srv.URL
			client := NewClient([]*App{app}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
			st := &recordingInstallStore{}
			err := client.SyncInstallations(t.Context(), st)
			if scenario.fail {
				if err == nil || len(st.replacements) != 0 {
					t.Fatal("invalid discovery replaced stored repositories")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []installationReplacement{
				{app: "example", id: 73, account: "Example-Org", repos: []store.InstallationRepo{
					{FullName: "example-org/first", DefaultBranch: "main", Private: true},
					{FullName: "example-org/second", DefaultBranch: "trunk"},
				}},
			}
			if !reflect.DeepEqual(st.replacements, want) {
				t.Errorf("replacements = %+v, want %+v", st.replacements, want)
			}
		})
	}

	t.Run("removed installation", func(t *testing.T) {
		srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/app/installations" {
				t.Error("unexpected GitHub API request")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			writeFakeJSON(t, w, http.StatusOK, []any{})
		})
		st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "installations.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		for _, stored := range []store.InstallationRepo{
			{App: app.Name, InstallationID: 73, Account: app.Account, FullName: "example-org/old"},
			{App: "other", InstallationID: 74, Account: "other-org", FullName: "other-org/keep"},
		} {
			if err := st.ReplaceInstallationRepos(t.Context(), stored.App, stored.InstallationID, stored.Account, []store.InstallationRepo{stored}); err != nil {
				t.Fatal(err)
			}
		}
		client := NewClient([]*App{app}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
		if err := client.SyncInstallations(t.Context(), st); err != nil {
			t.Fatal(err)
		}
		repos, err := st.InstallationRepos(t.Context())
		if err != nil || len(repos) != 1 || repos[0].FullName != "other-org/keep" {
			t.Fatal("sync did not remove only the stale installation")
		}
	})
}

func TestNextSyncPageQuotedComma(t *testing.T) {
	const path = "/app/installations"
	page, err := nextSyncPage([]string{`<?page=2>; rel="next"; title="Page 2, continued", <?page=3>; rel="last"`}, "https://api.example"+path, path)
	if err != nil || page != path+"?page=2" {
		t.Fatal("failed to follow link with quoted comma")
	}
}

func TestSyncInstallationsIsolatesApps(t *testing.T) {
	bad, key := newTestApp(t, "broken", "first", 1)
	good := NewApp("healthy", "example", "second", 2, key, "")
	other := NewApp("unavailable", "example", "third", 3, key, "")
	var calls atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations":
			switch calls.Add(1) {
			case 1:
				w.Header().Set("Link", `<?page=2>; rel="next"`)
				io.WriteString(w, `[{"id":11,"account":{"login":"example"}}]`)
			case 2, 4:
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"message":"external-marker"}`)
			case 3:
				io.WriteString(w, `[{"id":22,"account":{"login":"example"}}]`)
			}
		case "/app/installations/22/access_tokens":
			writeFakeJSON(t, w, http.StatusCreated, map[string]any{"token": "fixture", "expires_at": fakeGitHubNow().Add(time.Hour)})
		case "/installation/repositories":
			io.WriteString(w, `{"repositories":[{"full_name":"Example/New"}]}`)
		default:
			t.Error("unexpected discovery request")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, app := range []*App{bad, good} {
		if err := st.ReplaceInstallationRepos(ctx, app.Name, 10, "example", []store.InstallationRepo{{FullName: "example/" + app.Name}}); err != nil {
			t.Fatal(err)
		}
	}
	c := NewClient([]*App{bad, good, other}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
	err = c.SyncInstallations(ctx, st)
	if err == nil || !strings.Contains(err.Error(), bad.Name) || !strings.Contains(err.Error(), other.Name) || strings.Contains(err.Error(), "external-marker") {
		t.Error("expected sanitized errors for both failed apps")
	}
	rows, err := st.InstallationRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, row := range rows {
		got[row.App] = row.FullName
	}
	if len(rows) != 2 || got[bad.Name] != "example/broken" || got[good.Name] != "example/new" {
		t.Fatal("expected failed app retained, healthy app refreshed and stale installation removed")
	}
}
