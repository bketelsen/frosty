package passkey

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/testutil/softauth"
	"github.com/bketelsen/frosty/internal/tsauth"
	"github.com/go-webauthn/webauthn/webauthn"
)

func TestFirstRegistrationNeedsSetupCode(t *testing.T) {
	s, _, code := setup(t)
	ctx := t.Context()
	hash, ok, err := s.st.Setting(ctx, "passkey_setup_hash")
	if err != nil || !ok || len(hash) != 64 || strings.Contains(hash, code) {
		t.Fatal("setup storage")
	}
	for _, bad := range []string{"", "wrong"} {
		if _, _, err := s.BeginRegistration(ctx, bad); err == nil {
			t.Fatal("accepted invalid code")
		}
	}
	k := softauth.New(t)
	for _, flags := range []byte{1, 5} {
		o, id, err := s.BeginRegistration(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		k.Flags = flags
		if err = s.FinishRegistration(ctx, id, "phone", request(k.Response(t, o, true))); (err == nil) != (flags == 5) {
			t.Fatalf("flags %d: %v", flags, err)
		}
	}
	if _, ok, _ := s.st.Setting(ctx, "passkey_setup_hash"); ok {
		t.Fatal("setup hash retained")
	}
}
func TestSetupCodeLocksAfterFiveFailures(t *testing.T) {
	s, out, code := setup(t)
	ctx := t.Context()
	now := time.Now()
	s.now = func() time.Time { return now }
	for range 5 {
		if _, _, err := s.BeginRegistration(ctx, "wrong"); !errors.Is(err, ErrSetup) {
			t.Fatal(err)
		}
	}
	if strings.Count(out.String(), "Passkey setup code:") != 1 {
		t.Error("reprinted setup code")
	}
	now = now.Add(15*time.Minute - time.Nanosecond)
	for _, attempt := range []string{code, "wrong"} {
		if _, _, err := s.BeginRegistration(ctx, attempt); !errors.Is(err, ErrSetup) {
			t.Fatal("not locked", err)
		}
	}
	now = now.Add(time.Nanosecond)
	if _, _, err := s.BeginRegistration(ctx, code); err != nil {
		t.Fatal("original code must work after lockout", err)
	}
}
func TestSecondPasskeyNeedsPasskey(t *testing.T) {
	s, k := registered(t)
	ctx := t.Context()
	if _, _, err := s.BeginRegistration(ctx, ""); !errors.Is(err, ErrNeedsPasskey) {
		t.Fatal(err)
	}
	o, id, err := s.BeginAction(ctx, Action{Kind: "add_passkey"})
	if err != nil {
		t.Fatal(err)
	}
	_, c, err := s.FinishAction(ctx, id, request(k.Response(t, o, false)))
	if err != nil {
		t.Fatal(err)
	}
	second := softauth.New(t)
	if err = s.FinishRegistration(ctx, c.RegistrationID, "second", request(second.Response(t, c.Registration, true))); err != nil {
		t.Fatal(err)
	}
	keys, _ := s.st.Passkeys(ctx)
	if len(keys) != 2 {
		t.Fatal("missing key")
	}
	o, id, err = s.BeginAction(ctx, Action{Kind: "remove_passkey", Targets: []string{c.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.FinishAction(ctx, id, request(second.Response(t, o, false))); err != nil {
		t.Fatal(err)
	}
	keys, _ = s.st.Passkeys(ctx)
	if len(keys) != 1 || keys[0].ID == c.ID {
		t.Fatal("removal failed")
	}
}
func TestActionRoundTrip(t *testing.T) {
	s, k := registered(t)
	ctx := t.Context()
	a := Action{Kind: "approve_pr", Targets: []string{"42"}, Binding: "abc", Summary: "Approve #42"}
	o, id, err := s.BeginAction(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	a.Targets[0] = "43"
	k.Count = 10
	got, c, err := s.FinishAction(ctx, id, request(k.Response(t, o, false)))
	a.Targets[0] = "42"
	if err != nil || !reflect.DeepEqual(a, got) {
		t.Fatal(got, err)
	}
	keys, _ := s.st.Passkeys(ctx)
	var saved webauthn.Credential
	if keys[0].ID != c.ID || keys[0].LastUsedAt == nil || json.Unmarshal([]byte(keys[0].CredentialJSON), &saved) != nil || saved.Authenticator.SignCount != 10 {
		t.Fatal("credential was not updated")
	}
}
func TestActionWithoutUVRefused(t *testing.T) { s, k := registered(t); k.Flags = 1; refused(t, s, k) }
func TestWrongOriginRefused(t *testing.T) {
	s, k := registered(t)
	k.Origin = "https://other.test"
	refused(t, s, k)
}
func TestWrongRPRefused(t *testing.T) { s, k := registered(t); k.RP = "other.test"; refused(t, s, k) }
func refused(t *testing.T, s *Service, k *softauth.Key) {
	o, id := begin(t, s)
	if a, _, err := s.FinishAction(t.Context(), id, request(k.Response(t, o, false))); !errors.Is(err, ErrVerification) || a.Kind != "" {
		t.Fatal(a, err)
	}
}
func TestCloneWarningRefused(t *testing.T) {
	s, k := registered(t)
	k.Count = 5
	o, id := begin(t, s)
	if _, _, err := s.FinishAction(t.Context(), id, request(k.Response(t, o, false))); err != nil {
		t.Fatal(err)
	}
	refused(t, s, k)
}
func TestChallengeSingleUse(t *testing.T) {
	s, k := registered(t)
	for _, fail := range []bool{false, true} {
		o, id := begin(t, s)
		b := k.Response(t, o, false)
		first := b
		if fail {
			first = nil
		}
		if _, _, err := s.FinishAction(t.Context(), id, request(first)); (err != nil) != fail {
			t.Fatal(err)
		}
		if _, _, err := s.FinishAction(t.Context(), id, request(b)); !errors.Is(err, ErrChallenge) {
			t.Fatal(err)
		}
	}
}
func TestChallengeExpiresAfterTwoMinutes(t *testing.T) {
	s, k := registered(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	o, id := begin(t, s)
	now = now.Add(2 * time.Minute)
	if _, _, err := s.FinishAction(t.Context(), id, request(k.Response(t, o, false))); !errors.Is(err, ErrChallenge) {
		t.Fatal(err)
	}
}
func TestAssertionForOtherChallengeRefused(t *testing.T) {
	s, k := registered(t)
	a, id := begin(t, s)
	b, other, err := s.BeginAction(t.Context(), Action{Kind: "approve_merge", Targets: []string{"43"}, Binding: "def"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FinishAction(t.Context(), other, request(k.Response(t, a, false))); err == nil {
		t.Fatal("substitution")
	}
	for key, o := range map[string]json.RawMessage{id: a, other: b} {
		if _, _, err := s.FinishAction(t.Context(), key, request(k.Response(t, o, false))); !errors.Is(err, ErrChallenge) {
			t.Fatal(err)
		}
	}
}
func TestChallengeLimit(t *testing.T) {
	s, _ := registered(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	issue := func(kind string) string {
		_, id, err := s.BeginAction(t.Context(), Action{Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := issue("approve_merge")
	second := issue("approve_pr")
	for range 4 {
		issue("approve_pr")
	}
	if _, ok := s.pending[second]; ok || len(s.pending) != 5 {
		t.Error("oldest of kind not evicted")
	}
	if _, ok := s.pending[first]; !ok {
		t.Fatal("evicted unrelated challenge")
	}
	for range 3 {
		issue("approve_merge")
	}
	for range 4 {
		issue("add_passkey")
		issue("approve_batch")
	}
	latest := issue("remove_passkey")
	if _, ok := s.pending[first]; ok || len(s.pending) != 16 {
		t.Fatal("oldest overall not evicted")
	}
	if _, ok := s.pending[latest]; !ok {
		t.Fatal("new challenge lost")
	}
}

func TestUnavailableChallengesAudited(t *testing.T) {
	s, k := registered(t)
	ctx := tsauth.WithIdentity(t.Context(), tsauth.Identity{Login: "brian", Node: "laptop"})
	now := time.Now()
	s.now = func() time.Time { return now }
	o, id := begin(t, s)
	data := k.Response(t, o, false)
	if _, _, err := s.FinishAction(ctx, id, request(data)); err != nil {
		t.Fatal(err)
	}
	_, expired := begin(t, s)
	now = now.Add(lifetime)
	for _, key := range []string{id, expired, "forged"} {
		if _, _, err := s.FinishAction(ctx, key, request(data)); !errors.Is(err, ErrChallenge) {
			t.Fatal(err)
		}
	}
	if err := s.FinishRegistration(ctx, "forged", "bad", request(nil)); !errors.Is(err, ErrChallenge) {
		t.Fatal(err)
	}
	rows, err := s.st.Approvals(ctx)
	if err != nil || len(rows) != 4 {
		t.Fatal(rows, err)
	}
	for _, r := range rows {
		if r.Kind != "unknown" || r.Outcome != "refused: unknown or used challenge" || r.Login != "brian" || r.Node != "laptop" || r.Binding != "" || r.CredentialID != "" {
			t.Fatal(r)
		}
	}
}

func TestFirstEnrollmentInvalidatesOtherSetupChallenges(t *testing.T) {
	s, _, code := setup(t)
	ctx := t.Context()
	a, first, err := s.BeginRegistration(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	b, other, err := s.BeginRegistration(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRegistration(ctx, first, "first", request(softauth.New(t).Response(t, a, true))); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRegistration(ctx, other, "second", request(softauth.New(t).Response(t, b, true))); !errors.Is(err, ErrChallenge) {
		t.Fatal(err)
	}
}

func TestConcurrentChallengeSingleWinner(t *testing.T) {
	s, k := registered(t)
	o, id := begin(t, s)
	assertion := k.Response(t, o, false)
	results := make(chan error, 2)
	for range 2 {
		go func() { _, _, err := s.FinishAction(t.Context(), id, request(assertion)); results <- err }()
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatal(a, b)
	}
}
