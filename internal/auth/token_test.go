package auth

import (
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/authn"
)

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

func newSigner(t *testing.T) *authn.Signer {
	t.Helper()
	return authn.NewSigner(newKey(t), 15*time.Minute)
}

func TestAccessToken(t *testing.T) {
	t.Parallel()
	key, strangerKey := newKey(t), newKey(t)
	signer, stranger := authn.NewSigner(key, 15*time.Minute), authn.NewSigner(strangerKey, 15*time.Minute)
	verifier := authn.NewVerifier(signer.PublicKey())
	userID, now := uuid.New(), time.Now()

	sign := func(method jwt.SigningMethod, signingKey any, change func(c *jwt.RegisteredClaims)) string {
		c := jwt.RegisteredClaims{
			Issuer:    authn.Issuer,
			Audience:  jwt.ClaimStrings{authn.Audience},
			Subject:   userID.String(),
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
		}
		change(&c)
		token := jwt.NewWithClaims(method, c)
		token.Header["kid"] = authn.KeyID(signer.PublicKey())
		signed, err := token.SignedString(signingKey)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return signed
	}
	issued := func(s *authn.Signer, at time.Time) string {
		token, err := s.Sign(userID, at)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return token
	}
	same := func(*jwt.RegisteredClaims) {}

	tests := []struct {
		name, token string
		valid       bool
	}{
		{"valid", issued(signer, now), true},
		{"expired", issued(signer, now.Add(-time.Hour)), false},
		{"other key", issued(stranger, now), false},
		{"other key with our key id", sign(jwt.SigningMethodEdDSA, strangerKey, same), false},
		{"no algorithm", sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, same), false},
		{"public key as shared secret", sign(jwt.SigningMethodHS256, []byte(signer.PublicKey()), same), false},
		{"other issuer", sign(jwt.SigningMethodEdDSA, key, func(c *jwt.RegisteredClaims) { c.Issuer = "x" }), false},
		{"other audience", sign(jwt.SigningMethodEdDSA, key, func(c *jwt.RegisteredClaims) { c.Audience = nil }), false},
		{"no expiry", sign(jwt.SigningMethodEdDSA, key, func(c *jwt.RegisteredClaims) { c.ExpiresAt = nil }), false},
		{"subject is not a uuid", sign(jwt.SigningMethodEdDSA, key, func(c *jwt.RegisteredClaims) { c.Subject = "bob" }), false},
		{"garbage", "hello", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := verifier.Verify(tt.token)
			if tt.valid && (err != nil || got.UserID != userID) {
				t.Errorf("got %v, %v; want %s", got, err, userID)
			}
			if !tt.valid && !errors.Is(err, authn.ErrInvalidToken) {
				t.Errorf("err = %v, want ErrInvalidToken", err)
			}
		})
	}
}
