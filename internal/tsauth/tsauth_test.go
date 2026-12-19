package tsauth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const owner = "brian@example"

type ruleCase struct {
	name  string
	id    Identity
	allow bool
}

func checkRule(t *testing.T, rule Rule, cases []ruleCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := rule(tc.id); (err == nil) != tc.allow {
				t.Errorf("want allowed=%t, got error %v", tc.allow, err)
			}
		})
	}
}

func TestOwnerRule(t *testing.T) {
	checkRule(t, OwnerRule(owner), []ruleCase{
		{"owner", Identity{Login: owner}, true},
		{"different case", Identity{Login: "Brian@Example"}, true},
		{"tagged", Identity{Login: owner, Tags: []string{"tag:server"}}, false},
		{"other", Identity{Login: "other@example"}, false},
		{"empty", Identity{}, false},
	})
}

func TestMCPRule(t *testing.T) {
	checkRule(t, MCPRule(owner, []string{"workstation"}), []ruleCase{
		{"workstation", Identity{Login: owner, Node: "Workstation"}, true},
		{"phone", Identity{Login: owner, Node: "phone"}, false},
		{"tagged", Identity{Login: owner, Node: "workstation", Tags: []string{"tag:server"}}, false},
		{"other", Identity{Login: "other@example", Node: "workstation"}, false},
	})
}

func TestNodeRule(t *testing.T) {
	checkRule(t, NodeRule([]string{"caddy"}, []string{"tag:caddy"}), []ruleCase{
		{"node", Identity{Node: "caddy"}, true},
		{"case", Identity{Node: "Caddy"}, true},
		{"tag", Identity{Tags: []string{"tag:server", "tag:caddy"}}, true},
		{"neither", Identity{Node: "phone", Tags: []string{"tag:server"}}, false},
	})
	checkRule(t, NodeRule(nil, nil), []ruleCase{{"empty lists", Identity{Node: "caddy", Tags: []string{"tag:caddy"}}, false}})
}

type failedLookup struct{}

func (failedLookup) WhoIs(context.Context, string) (Identity, error) {
	return Identity{}, errors.New("peer not found")
}

func TestMiddlewareForbidsOnWhoIsError(t *testing.T) {
	var logs bytes.Buffer
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("next called") })
	h := Middleware(failedLookup{}, OwnerRule(owner), slog.New(slog.NewTextHandler(&logs, nil)))(next)
	req := httptest.NewRequest("POST", "/", strings.NewReader("private-body"))
	req.Header.Set("X-Test", "private-header")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 || w.Body.String() != "forbidden\n" {
		t.Errorf("got %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(logs.String(), req.RemoteAddr) || !strings.Contains(logs.String(), "WhoIs") || strings.Contains(logs.String(), "private-") {
		t.Errorf("unexpected log: %s", logs.String())
	}
}

func TestMiddlewarePutsIdentityInContext(t *testing.T) {
	id := Identity{Login: owner, Node: "workstation"}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, ok := FromContext(r.Context()); !ok || !reflect.DeepEqual(got, id) {
			t.Errorf("got %+v, ok=%t", got, ok)
		}
		w.WriteHeader(204)
	})
	w := httptest.NewRecorder()
	Middleware(Static{ID: id}, OwnerRule(owner), slog.Default())(next).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 204 {
		t.Errorf("status = %d", w.Code)
	}
}
