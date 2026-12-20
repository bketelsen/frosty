// Package passkey verifies a fresh owner gesture for a single server-bound action.
package passkey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

var (
	ErrNeedsPasskey = errors.New("an existing passkey is required")
	ErrChallenge    = errors.New("passkey challenge unavailable or expired")
	ErrVerification = errors.New("passkey verification failed")
	ErrSetup        = errors.New("invalid setup code")
)

type Service struct {
	st    *store.Store
	wa    *webauthn.WebAuthn
	owner string
	now   func() time.Time
	// Serialize credential changes and counter verification against fresh storage.
	mu          sync.Mutex
	pending     map[string]challenge
	failures    int
	setupIssued bool
	lockedUntil time.Time
	sequence    uint64
}

type Credential struct {
	ID string
	// Only an authenticated add_passkey can start a second registration.
	Registration   json.RawMessage
	RegistrationID string
}
type user struct {
	name string
	keys []webauthn.Credential
}

func (u user) WebAuthnName() string                       { return u.name }
func (u user) WebAuthnDisplayName() string                { return u.name }
func (u user) WebAuthnID() []byte                         { h := sha256.Sum256([]byte(u.name)); return h[:] }
func (u user) WebAuthnCredentials() []webauthn.Credential { return u.keys }

func New(st *store.Store, rpID, origin, owner string) (*Service, error) {
	timeout := webauthn.TimeoutConfig{Timeout: lifetime, Enforce: true}
	wa, err := webauthn.New(&webauthn.Config{RPID: rpID, RPDisplayName: "Frosty", RPOrigins: []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired},
		Timeouts:               webauthn.TimeoutsConfig{Registration: timeout, Login: timeout}})
	if err != nil {
		return nil, err
	}
	return &Service{st: st, wa: wa, owner: owner, now: time.Now, pending: make(map[string]challenge)}, nil
}

func (s *Service) load(ctx context.Context) (user, error) {
	u := user{name: s.owner}
	keys, err := s.st.Passkeys(ctx)
	if err != nil {
		return u, err
	}
	for _, k := range keys {
		var c webauthn.Credential
		if json.Unmarshal([]byte(k.CredentialJSON), &c) != nil || base64.RawURLEncoding.EncodeToString(c.ID) != k.ID {
			return user{}, ErrVerification
		}
		u.keys = append(u.keys, c)
	}
	return u, nil
}

const setupHash = "passkey_setup_hash"

func hashCode(code string) string {
	h := sha256.Sum256([]byte(strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))))
	return hex.EncodeToString(h[:])
}
func (s *Service) SetupCode(ctx context.Context, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys, err := s.st.Passkeys(ctx)
	if err != nil || len(keys) > 0 {
		return err
	}
	if s.setupIssued {
		return nil
	}
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	var code [12]byte
	rand.Read(code[:])
	for i, v := range code {
		code[i] = alphabet[v&31]
	}
	if err := s.st.SetSetting(ctx, setupHash, hashCode(string(code[:]))); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Passkey setup code: %s-%s-%s (valid until the first passkey is registered)\n", code[:4], code[4:8], code[8:])
	if err != nil {
		return errors.New("could not write passkey setup code")
	}
	s.setupIssued = true
	return nil
}

func (s *Service) BeginRegistration(ctx context.Context, code string) (json.RawMessage, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.load(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(u.keys) != 0 {
		return nil, "", ErrNeedsPasskey
	}
	hash, ok, err := s.st.Setting(ctx, setupHash)
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	if !ok || !s.setupIssued || now.Before(s.lockedUntil) {
		return nil, "", ErrSetup
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(hashCode(code))) != 1 {
		s.failures++
		if s.failures >= 5 {
			s.lockedUntil = now.Add(15 * time.Minute)
			s.failures = 0
		}
		return nil, "", ErrSetup
	}
	s.failures = 0
	return s.registration(u, "")
}

func (s *Service) registration(u user, authorizer string) (json.RawMessage, string, error) {
	var exclude []protocol.CredentialDescriptor
	for _, k := range u.keys {
		exclude = append(exclude, k.Descriptor())
	}
	options, session, err := s.wa.BeginRegistration(u, webauthn.WithExclusions(exclude))
	if err != nil {
		return nil, "", ErrVerification
	}
	o, id, err := s.issue(options, session, Action{Kind: "add_passkey"}, true)
	if err == nil {
		c := s.pending[id]
		c.authorizer = authorizer
		s.pending[id] = c
	}
	return o, id, err
}

func (s *Service) FinishRegistration(ctx context.Context, id, label string, r *http.Request) (retErr error) {
	parsed, err := protocol.ParseCredentialCreationResponseBody(io.LimitReader(r.Body, 1<<20))
	var presented string
	if err == nil {
		presented = parsed.Response.CollectedClientData.Challenge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.consume(id, presented, true)
	defer func() {
		retErr = s.audit(ctx, c.action, c.authorizer, retErr)
	}()
	if err != nil {
		return err
	}
	u, err := s.load(ctx)
	if err != nil {
		return err
	}
	cred, err := s.wa.CreateCredential(u, c.session, parsed)
	if err != nil {
		return ErrVerification
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return ErrVerification
	}
	keyID := base64.RawURLEncoding.EncodeToString(cred.ID)
	c.action.Targets = []string{keyID}
	if err = s.st.AddPasskey(ctx, store.Passkey{ID: keyID, Label: label, CredentialJSON: string(data)}); err != nil {
		return ErrVerification
	}
	clear(s.pending)
	return nil
}

func (s *Service) BeginAction(ctx context.Context, a Action) (json.RawMessage, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.load(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(u.keys) == 0 {
		return nil, "", ErrNeedsPasskey
	}
	options, session, err := s.wa.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", ErrVerification
	}
	return s.issue(options, session, a, false)
}

func (s *Service) FinishAction(ctx context.Context, id string, r *http.Request) (action Action, verified Credential, retErr error) {
	parsed, err := protocol.ParseCredentialRequestResponseBody(io.LimitReader(r.Body, 1<<20))
	var presented string
	if err == nil {
		presented = parsed.Response.CollectedClientData.Challenge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.consume(id, presented, false)
	defer func() {
		// Successful approvals go to humanapi. Enrollment is recorded when the
		// new credential is actually saved, with the ID of its authorizing key.
		if retErr != nil || c.action.Kind == "remove_passkey" {
			retErr = s.audit(ctx, c.action, verified.ID, retErr)
			if retErr != nil {
				action, verified = Action{}, Credential{}
			}
		}
	}()
	if err != nil {
		return Action{}, Credential{}, err
	}
	u, err := s.load(ctx)
	if err != nil {
		return Action{}, Credential{}, err
	}
	cred, err := s.wa.ValidateLogin(u, c.session, parsed)
	if err != nil || cred.Authenticator.CloneWarning {
		return Action{}, Credential{}, ErrVerification
	}
	result := Credential{ID: base64.RawURLEncoding.EncodeToString(cred.ID)}
	data, err := json.Marshal(cred)
	if err != nil || s.st.UsePasskey(ctx, result.ID, string(data)) != nil {
		return Action{}, Credential{}, ErrVerification
	}
	switch c.action.Kind {
	case "add_passkey":
		result.Registration, result.RegistrationID, err = s.registration(u, result.ID)
	case "remove_passkey":
		if len(c.action.Targets) != 1 {
			return Action{}, Credential{}, ErrVerification
		}
		err = s.st.RemovePasskey(ctx, c.action.Targets[0])
		if err == nil {
			clear(s.pending)
		}
	}
	if err != nil {
		return Action{}, Credential{}, err
	}
	return c.action, result, nil
}

// Never persist supplied credential data or parser diagnostics on failure.
// An unverified assertion has no trusted credential ID.
func (s *Service) audit(ctx context.Context, a Action, credential string, result error) error {
	actor, ok := tsauth.FromContext(ctx)
	if !ok {
		return result
	}
	outcome := "done"
	if errors.Is(result, ErrChallenge) {
		a, credential = Action{Kind: "unknown"}, ""
		outcome = "refused: unknown or used challenge"
	} else if result != nil {
		outcome = "refused: passkey verification failed"
	}
	targets, _ := json.Marshal(a.Targets)
	ctx = context.WithoutCancel(ctx)
	row, err := s.st.StartApproval(ctx, store.Approval{Kind: a.Kind, Targets: string(targets), Binding: a.Binding, Login: actor.Login, Node: actor.Node, CredentialID: credential})
	if err != nil {
		return ErrVerification
	}
	if s.st.FinishApproval(ctx, row, outcome) != nil {
		return ErrVerification
	}
	return result
}
