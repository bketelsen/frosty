package passkey

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

const lifetime = 2 * time.Minute

type Action struct {
	Kind             string
	Targets          []string
	Binding, Summary string
	// Text stays in the pending challenge. Only its digest goes in Binding.
	Text string
}
type challenge struct {
	session      webauthn.SessionData
	action       Action
	expires      time.Time
	registration bool
	authorizer   string
	sequence     uint64
}

// Session challenges are themselves random opaque IDs. Both lookup and
// consumption happen under the service lock, including mismatched IDs.
func (s *Service) issue(options any, session *webauthn.SessionData, a Action, registration bool) (json.RawMessage, string, error) {
	b, err := json.Marshal(options)
	if err != nil {
		return nil, "", ErrVerification
	}
	now := s.now()
	// Sequence numbers keep eviction deterministic even for simultaneous requests.
	var oldest, sameKind string
	count := 0
	for id, c := range s.pending {
		if !now.Before(c.expires) {
			delete(s.pending, id)
			continue
		}
		if oldest == "" || c.sequence < s.pending[oldest].sequence {
			oldest = id
		}
		if c.action.Kind == a.Kind {
			count++
			if sameKind == "" || c.sequence < s.pending[sameKind].sequence {
				sameKind = id
			}
		}
	}
	if count >= 4 {
		delete(s.pending, sameKind)
	} else if len(s.pending) >= 16 {
		delete(s.pending, oldest)
	}
	s.sequence++
	a.Targets = slices.Clone(a.Targets)
	s.pending[session.Challenge] = challenge{sequence: s.sequence, session: *session, action: a, expires: now.Add(lifetime), registration: registration}
	return b, session.Challenge, nil
}
func (s *Service) consume(id, presented string, registration bool) (challenge, error) {
	c, ok := s.pending[id]
	delete(s.pending, id)
	delete(s.pending, presented)
	if !ok || c.registration != registration || !s.now().Before(c.expires) {
		return c, ErrChallenge
	}
	if presented != id {
		return c, ErrVerification
	}
	return c, nil
}
