// Package signature signs webhooks, and verifies them on the receiving side. It follows
// Standard Webhooks (https://www.standardwebhooks.com): an HMAC-SHA256 of the message's
// ID, timestamp and body, sent in three headers.
package signature

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	HeaderID        = "Webhook-Id"
	HeaderTimestamp = "Webhook-Timestamp"
	HeaderSignature = "Webhook-Signature"
)

// Tolerance is how far a message's timestamp may be from the receiver's clock.
const Tolerance = 5 * time.Minute

const (
	secretPrefix = "whsec_"
	secretBytes  = 32
	// The shortest key the standard allows. An empty one would make every signature easy to forge.
	minSecretBytes = 24
	version        = "v1,"
)

var (
	ErrMissingHeaders = errors.New("signature: missing webhook headers")
	ErrTimestamp      = errors.New("signature: timestamp is too far from now")
	ErrNoMatch        = errors.New("signature: no signature matches")
	ErrInvalidSecret  = errors.New("signature: invalid secret")
)

func NewSecret() string {
	key := make([]byte, secretBytes)
	rand.Read(key)
	return secretPrefix + base64.StdEncoding.EncodeToString(key)
}

// Sign sets the three headers on h, with one signature for each secret, so a receiver that
// knows any of them accepts the message.
func Sign(h http.Header, id string, at time.Time, body []byte, secrets ...string) error {
	if len(secrets) == 0 {
		return ErrInvalidSecret
	}
	signatures := make([]string, len(secrets))
	for i, secret := range secrets {
		sum, err := mac(secret, id, at.Unix(), body)
		if err != nil {
			return err
		}
		signatures[i] = version + base64.StdEncoding.EncodeToString(sum)
	}
	h.Set(HeaderID, id)
	h.Set(HeaderTimestamp, strconv.FormatInt(at.Unix(), 10))
	h.Set(HeaderSignature, strings.Join(signatures, " "))
	return nil
}

// Verify checks that a message was signed with one of the secrets, and recently. Call it
// with the body exactly as it arrived, before decoding any of it.
func Verify(h http.Header, body []byte, now time.Time, secrets ...string) error {
	id, timestamp, signatures := h.Get(HeaderID), h.Get(HeaderTimestamp), h.Get(HeaderSignature)
	if id == "" || timestamp == "" || signatures == "" {
		return ErrMissingHeaders
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ErrTimestamp
	}
	if d := now.Sub(time.Unix(seconds, 0)); d > Tolerance || d < -Tolerance {
		return ErrTimestamp
	}
	if len(secrets) == 0 {
		return ErrInvalidSecret
	}
	for _, secret := range secrets {
		want, err := mac(secret, id, seconds, body)
		if err != nil {
			return err
		}
		for signature := range strings.FieldsSeq(signatures) {
			encoded, ok := strings.CutPrefix(signature, version)
			got, err := base64.StdEncoding.DecodeString(encoded)
			if ok && err == nil && hmac.Equal(got, want) {
				return nil
			}
		}
	}
	return ErrNoMatch
}

func mac(secret, id string, seconds int64, body []byte) ([]byte, error) {
	encoded, ok := strings.CutPrefix(secret, secretPrefix)
	key, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil || len(key) < minSecretBytes {
		return nil, ErrInvalidSecret
	}
	h := hmac.New(sha256.New, key)
	fmt.Fprintf(h, "%s.%d.", id, seconds)
	h.Write(body)
	return h.Sum(nil), nil
}
