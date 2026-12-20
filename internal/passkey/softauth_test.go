package passkey

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/softauth"
)

func request(b []byte) *http.Request { return httptest.NewRequest("POST", "/", bytes.NewReader(b)) }
func setup(t *testing.T) (*Service, *bytes.Buffer, string) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := New(st, "dashboard.test", "https://dashboard.test", "owner")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = s.SetupCode(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	return s, &out, strings.Fields(out.String())[3]
}
func registered(t *testing.T) (*Service, *softauth.Key) {
	s, _, code := setup(t)
	k := softauth.New(t)
	o, id, err := s.BeginRegistration(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRegistration(t.Context(), id, "phone", request(k.Response(t, o, true))); err != nil {
		t.Fatal(err)
	}
	return s, k
}
func begin(t *testing.T, s *Service) (json.RawMessage, string) {
	o, id, err := s.BeginAction(t.Context(), Action{Kind: "approve_pr", Targets: []string{"42"}, Binding: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	return o, id
}
