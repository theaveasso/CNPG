package authn

import (
	"crypto/ed25519"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type Signer struct {
	keys func() keySet
	ttl  time.Duration
}

func NewSigner(private ed25519.PrivateKey, ttl time.Duration) *Signer {
	keys := keySet{{private: private, public: private.Public().(ed25519.PublicKey)}}
	return &Signer{keys: func() keySet { return keys }, ttl: ttl}
}

// LoadSigner signs with the first key in the file. It notices when the file changes.
func LoadSigner(path string, ttl time.Duration) (*Signer, error) {
	keys, err := loadKeys(path, true)
	if err != nil {
		return nil, err
	}
	return &Signer{keys: keys, ttl: ttl}, nil
}

func (s *Signer) PublicKey() ed25519.PublicKey {
	return s.keys()[0].public
}

// Verifier accepts the tokens this signer made, also with the keys it had before.
func (s *Signer) Verifier() *Verifier {
	return newVerifier(s.keys)
}

func (s *Signer) TTL() time.Duration {
	return s.ttl
}

func (s *Signer) Sign(userID uuid.UUID, now time.Time, roles ...string) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, tokenClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.NewString(),
			Issuer:    Issuer,
			Audience:  jwt.ClaimStrings{Audience},
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(s.ttl)),
		},
		Roles: roles,
	})
	k := s.keys()[0]
	token.Header["kid"] = KeyID(k.public)
	signed, err := token.SignedString(k.private)
	if err != nil {
		return "", fmt.Errorf("sign access token: %w", err)
	}
	return signed, nil
}
