package github

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPublishPermissionsNarrow(t *testing.T) {
	app, _ := newTestApp(t, "example", "fixture-client-id", 42)
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/org/project/installation":
			writeFakeJSON(t, w, 200, map[string]int{"id": 7})
		case "POST /app/installations/7/access_tokens":
			want := map[string]any{
				"repositories": []any{"project"},
				"permissions":  map[string]any{"contents": "write", "pull_requests": "write", "checks": "write"},
			}
			var got map[string]any
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, want) {
				t.Error("publish token scope must be limited to one repository and exactly three writes")
			}
			writeFakeJSON(t, w, 201, map[string]any{"token": "fixture-token", "expires_at": fakeGitHubNow().Add(time.Hour)})
		default:
			t.Error("unexpected GitHub endpoint")
			http.NotFound(w, r)
		}
	})
	client := NewClient([]*App{app}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
	if _, err := client.RepoToken(t.Context(), "Org/Project", PublishPermissions); err != nil {
		t.Fatal(err)
	}
}

func TestRequiredChecksUnion(t *testing.T) {
	for _, tc := range []struct {
		name           string
		classic, rules int
		want           []string
	}{
		{"both", 200, 200, []string{"build", "lint", "test"}},
		{"rules only", 404, 200, []string{"lint", "test"}},
		{"protection only", 200, 404, []string{"build", "lint"}},
		{"neither", 404, 404, nil},
		{"rules forbidden", 200, 403, []string{"build", "lint"}},
		{"protection forbidden", 403, 200, []string{"lint", "test"}},
		{"both forbidden", 403, 403, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("expected authenticated GET")
				}
				switch r.URL.EscapedPath() {
				case "/repos/org/repo/branches/release%2Fnext%23v2":
					w.WriteHeader(tc.classic)
					io.WriteString(w, `{"protection":{"required_status_checks":{"contexts":["build"],"checks":[{"context":"lint"},{"context":"build"}]}}}`)
				case "/repos/org/repo/rules/branches/release%2Fnext%23v2":
					w.WriteHeader(tc.rules)
					io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"test"},{"context":"lint"}]}},{"type":"other","parameters":{"required_status_checks":[{"context":"ignored"}]}}]`)
				default:
					t.Error("unexpected branch endpoint")
					http.NotFound(w, r)
				}
			})
			client := NewClient(nil, Options{APIURL: srv.URL})
			got, err := client.RequiredChecks(t.Context(), Token{Value: "fixture"}, "Org/Repo", "release/next#v2")
			slices.Sort(got.Names)
			if err != nil || !slices.Equal(got.Names, tc.want) {
				t.Errorf("required checks = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestCheckRunsPaginates(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/org/repo/commits/abc/check-runs" || r.URL.Query().Get("per_page") != "100" {
			t.Error("unexpected check-runs request")
		}
		if r.URL.Query().Get("page") == "2" {
			io.WriteString(w, `{"check_runs":[{"name":"lint","status":"queued","conclusion":null,"app":{"slug":"other"},"check_suite":{"id":102}},{"name":"deploy","status":"queued"}]}`)
			return
		}
		w.Header().Set("Link", `<?per_page=100&page=2>; rel="next"`)
		io.WriteString(w, `{"check_runs":[{"name":"test","status":"completed","conclusion":"success","app":{"slug":"actions"},"html_url":"https://example.test/run","details_url":"https://example.test/task","check_suite":{"id":101}}]}`)
	})
	client := NewClient(nil, Options{APIURL: srv.URL})
	got, err := client.CheckRuns(t.Context(), Token{Value: "fixture"}, "org/repo", "abc")
	want := []CheckRunState{
		{Name: "test", Status: "completed", Conclusion: "success", App: "actions", HTMLURL: "https://example.test/run", DetailsURL: "https://example.test/task", CheckSuiteID: 101},
		{Name: "lint", Status: "queued", App: "other", CheckSuiteID: 102},
		{Name: "deploy", Status: "queued"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("check runs = %+v, %v, want %+v", got, err, want)
	}
}

func TestCombinedStatusPaginates(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/org/repo/commits/abc/status" {
			t.Error("unexpected combined status request")
		}
		if r.URL.Query().Get("page") == "2" {
			io.WriteString(w, `{"statuses":[{"context":"lint","state":"pending"}]}`)
			return
		}
		w.Header().Set("Link", `<?per_page=100&page=2>; rel="next"`)
		io.WriteString(w, `{"statuses":[{"context":"test","state":"success","target_url":"https://example.test/job"}]}`)
	})
	client := NewClient(nil, Options{APIURL: srv.URL})
	got, err := client.CombinedStatus(t.Context(), Token{Value: "fixture"}, "org/repo", "abc")
	want := []StatusState{{Context: "test", State: "success", TargetURL: "https://example.test/job"}, {Context: "lint", State: "pending"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("statuses = %+v, %v, want %+v", got, err, want)
	}
}

func TestDraftPullAndCheckRun(t *testing.T) {
	const response = `{"number":7,"html_url":"https://example.test/pr/7","draft":true,"state":"open","head":{"sha":"abc","ref":"frosty/one+two","repo":{"full_name":"Org/Repo"}},"base":{"ref":"main","repo":{"full_name":"Org/Repo"}}}`
	want := Pull{Number: 7, URL: "https://example.test/pr/7", Draft: true, State: "open", HeadSHA: "abc", HeadRef: "frosty/one+two", BaseRef: "main", HeadRepo: "org/repo", BaseRepo: "org/repo"}
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("missing installation authorization")
		}
		checkBody := func(want map[string]any) {
			var got map[string]any
			if json.NewDecoder(r.Body).Decode(&got) != nil || !reflect.DeepEqual(got, want) {
				t.Error("incorrect publish request body")
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /repos/org/repo/pulls":
			checkBody(map[string]any{"title": "title", "body": "body", "head": want.HeadRef, "base": "main", "draft": true})
			w.WriteHeader(201)
			io.WriteString(w, response)
		case "GET /repos/org/repo/pulls":
			if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("head") != "org:"+want.HeadRef {
				t.Error("incorrect pull filter")
			}
			io.WriteString(w, "["+response+"]")
		case "POST /repos/org/repo/check-runs":
			checkBody(map[string]any{"name": "Frosty review", "head_sha": "abc", "details_url": "https://example.test/task", "status": "completed", "conclusion": "success",
				"output": map[string]any{"title": "Frosty review", "summary": "approve", "text": "review"}})
			w.WriteHeader(201)
		default:
			t.Error("unexpected publish endpoint")
			http.NotFound(w, r)
		}
	})
	client := NewClient(nil, Options{APIURL: srv.URL})
	tok := Token{Value: "fixture"}
	got, err := client.CreatePull(t.Context(), tok, "org/repo", NewPull{Title: "title", Body: "body", Head: want.HeadRef, Base: "main"})
	if err != nil || got != want {
		t.Fatalf("create pull = %+v, %v", got, err)
	}
	got, found, err := client.FindOpenPull(t.Context(), tok, "org/repo", "org", want.HeadRef)
	if err != nil || !found || got != want {
		t.Fatalf("find pull = %+v, %t, %v", got, found, err)
	}
	if err := client.CreateCheckRun(t.Context(), tok, "org/repo", CheckRun{Name: "Frosty review", HeadSHA: "abc", DetailsURL: "https://example.test/task", Summary: "approve", Text: "review"}); err != nil {
		t.Fatal(err)
	}
}

func TestGetPullConflicting(t *testing.T) {
	for _, tc := range []struct {
		name, mergeable string
		want            bool
	}{
		{"conflict", `,"mergeable":false`, true},
		{"mergeable", `,"mergeable":true`, false},
		{"still computing", `,"mergeable":null`, false},
		{"absent", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method+" "+r.URL.Path != "GET /repos/org/repo/pulls/7" {
					t.Error("unexpected pull endpoint")
					http.NotFound(w, r)
					return
				}
				io.WriteString(w, `{"number":7,"state":"open","head":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"base":{"ref":"main"}`+tc.mergeable+`}`)
			})
			client := NewClient(nil, Options{APIURL: srv.URL})
			got, err := client.GetPull(t.Context(), Token{Value: "fixture"}, "org/repo", 7)
			if err != nil || got.Conflicting != tc.want {
				t.Fatalf("get pull = %+v, %v, want Conflicting %t", got, err, tc.want)
			}
		})
	}
}

func TestCompareEscapesRefs(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.EscapedPath() != "/repos/org/repo/compare/base%2Fa...release%2Fb%23c" {
			t.Error("incorrect compare request")
		}
		io.WriteString(w, `{"status":"ahead"}`)
	})
	client := NewClient(nil, Options{APIURL: srv.URL})
	if got, err := client.Compare(t.Context(), Token{Value: "fixture"}, "org/repo", "base/a", "release/b#c"); err != nil || got != "ahead" {
		t.Errorf("compare = %q, %v", got, err)
	}
}

func TestPublishAPIErrorsRedacted(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		writeFakeJSON(t, w, 403, map[string]string{"message": r.Header.Get("Authorization")})
	})
	client := NewClient(nil, Options{APIURL: srv.URL})
	err := client.CreateCheckRun(t.Context(), Token{Value: "fixture-token"}, "org/repo", CheckRun{})
	if err == nil || strings.Contains(err.Error(), "fixture-token") {
		t.Fatal("expected a redacted API error")
	}
}

func TestRequiredChecksIncludesLaterRules(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/repo/branches/main":
			http.NotFound(w, r)
		case "/repos/org/repo/rules/branches/main":
			if r.URL.Query().Get("page") == "2" {
				io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint"}]}}]`)
				return
			}
			w.Header().Set("Link", `</repositories/123/rules/branches/main?per_page=100&page=2>; rel="next"`)
			io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"}]}}]`)
		default:
			t.Error("pagination must stay on the original repository path")
			http.NotFound(w, r)
		}
	})
	client := NewClient(nil, Options{APIURL: srv.URL})
	got, err := client.RequiredChecks(t.Context(), Token{Value: "fixture"}, "org/repo", "main")
	if err != nil || !slices.Equal(got.Names, []string{"build", "lint"}) {
		t.Errorf("required checks = %v, %v", got, err)
	}
}
