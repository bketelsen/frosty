package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

func VerifySignature(secret []byte, body []byte, header string) error {
	invalid := errors.New("invalid webhook signature")
	digest, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(digest) != hex.EncodedLen(sha256.Size) || len(secret) == 0 {
		return invalid
	}
	provided, err := hex.DecodeString(digest)
	if err != nil {
		return invalid
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	if !hmac.Equal(mac.Sum(nil), provided) {
		return invalid
	}
	return nil
}
