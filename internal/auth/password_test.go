package auth

import (
	"errors"
	"testing"
)

const testPassword = "correct horse battery"

func TestPassword(t *testing.T) {
	t.Parallel()
	hash, err := hashPassword(t.Context(), testPassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	again, err := hashPassword(t.Context(), testPassword)
	if err != nil {
		t.Fatalf("hash again: %v", err)
	}
	if hash == again {
		t.Error("same password gave the same hash twice, want a new salt each time")
	}

	tests := []struct {
		name, password, hash string
		match                bool
		err                  error
	}{
		{"right password", testPassword, hash, true, nil},
		{"wrong password", testPassword + "!", hash, false, nil},
		{"empty password", "", hash, false, nil},
		{"not argon2id", testPassword, "$2a$10$abcdefghijklmnopqrstuv", false, errMalformedHash},
		{"zero cost", testPassword, "$argon2id$v=19$m=0,t=0,p=0$c2FsdA$aGFzaA", false, errMalformedHash},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			match, err := verifyPassword(t.Context(), tt.password, tt.hash)
			if match != tt.match || !errors.Is(err, tt.err) {
				t.Errorf("got %v, %v; want %v, %v", match, err, tt.match, tt.err)
			}
		})
	}
}
