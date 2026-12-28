package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

const refreshTokenLen = 32

func newRefreshToken() string {
	b := make([]byte, refreshTokenLen)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashRefreshToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
