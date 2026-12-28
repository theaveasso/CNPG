package webhook

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"
)

const sealVersion = 1

// A Sealer encrypts signing secrets, so a copy of the database isn't enough to forge webhooks.
type Sealer struct {
	aead cipher.AEAD
}

func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("webhook: the secret key has %d bytes, want 32", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("webhook: secret key: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("webhook: secret key: %w", err)
	}
	return &Sealer{aead: aead}, nil
}

// LoadSealer reads a key of 32 bytes in base64.
func LoadSealer(file string) (*Sealer, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("webhook: read secret key: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("webhook: secret key in %s is not base64", file)
	}
	return NewSealer(key)
}

func (s *Sealer) seal(endpoint uuid.UUID, secret string) []byte {
	return s.aead.Seal([]byte{sealVersion}, nil, []byte(secret), endpoint[:])
}

// open fails for a secret that was sealed for another endpoint.
func (s *Sealer) open(endpoint uuid.UUID, sealed []byte) (string, error) {
	if len(sealed) == 0 || sealed[0] != sealVersion {
		return "", errors.New("webhook: unknown secret format")
	}
	secret, err := s.aead.Open(nil, nil, sealed[1:], endpoint[:])
	if err != nil {
		return "", errors.New("webhook: this key can't open the secret")
	}
	return string(secret), nil
}
