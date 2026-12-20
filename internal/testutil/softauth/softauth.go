// Package softauth builds signed browser credentials for integration tests.
package softauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

type Key struct {
	key        *ecdsa.PrivateKey
	id         []byte
	Origin, RP string
	Flags      byte
	Count      uint32
}

func New(t *testing.T) *Key {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	rand.Read(id)
	return &Key{k, id, "https://dashboard.test", "dashboard.test", 5, 0}
}

func (k *Key) Response(t *testing.T, options json.RawMessage, register bool) json.RawMessage {
	t.Helper()
	var o struct {
		PublicKey struct {
			Challenge, UserVerification string
			AuthenticatorSelection      struct{ UserVerification string }
		}
	}
	if err := json.Unmarshal(options, &o); err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	challenge := o.PublicKey.Challenge
	raw, err := base64.RawURLEncoding.DecodeString(challenge)
	if err != nil || len(raw) != 32 {
		t.Fatal("invalid challenge")
	}
	typ, uv, flags := "webauthn.get", o.PublicKey.UserVerification, k.Flags
	if register {
		typ, uv, flags = "webauthn.create", o.PublicKey.AuthenticatorSelection.UserVerification, flags|64
	}
	if uv != "required" {
		t.Fatal("UV not required")
	}
	client, _ := json.Marshal(map[string]string{"type": typ, "challenge": challenge, "origin": k.Origin})
	rp := sha256.Sum256([]byte(k.RP))
	auth := binary.BigEndian.AppendUint32(append(rp[:], flags), k.Count)
	response := map[string]string{"clientDataJSON": enc(client)}
	if register {
		point, err := k.key.PublicKey.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: point[1:33], -3: point[33:]})
		if err != nil {
			t.Fatal(err)
		}
		auth = append(auth, make([]byte, 16)...)
		auth = binary.BigEndian.AppendUint16(auth, uint16(len(k.id)))
		auth = append(append(auth, k.id...), cose...)
		att, err := cbor.Marshal(map[string]any{"fmt": "none", "authData": auth, "attStmt": map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		response["attestationObject"] = enc(att)
	} else {
		h := sha256.Sum256(client)
		d := sha256.Sum256(append(auth, h[:]...))
		sig, err := ecdsa.SignASN1(rand.Reader, k.key, d[:])
		if err != nil {
			t.Fatal(err)
		}
		response["authenticatorData"] = enc(auth)
		response["signature"] = enc(sig)
	}
	out, err := json.Marshal(map[string]any{"id": enc(k.id), "rawId": enc(k.id), "type": "public-key", "response": response, "clientExtensionResults": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
