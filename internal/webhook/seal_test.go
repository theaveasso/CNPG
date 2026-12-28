package webhook

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestSealer(t *testing.T) {
	t.Parallel()
	const secret = "whsec_c2VjcmV0"
	sealer := newTestSealer(t)
	other, err := NewSealer(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	endpoint := uuid.New()
	sealed := sealer.seal(endpoint, secret)
	if bytes.Contains(sealed, []byte(secret)) {
		t.Error("the sealed secret contains the secret")
	}
	if bytes.Equal(sealed, sealer.seal(endpoint, secret)) {
		t.Error("sealing twice gave the same bytes")
	}
	changed := bytes.Clone(sealed)
	changed[len(changed)-1] ^= 1

	tests := []struct {
		name     string
		sealer   *Sealer
		endpoint uuid.UUID
		sealed   []byte
		ok       bool
	}{
		{"same key", sealer, endpoint, sealed, true},
		{"another key", other, endpoint, sealed, false},
		{"moved to another endpoint", sealer, uuid.New(), sealed, false},
		{"changed", sealer, endpoint, changed, false},
		{"unknown version", sealer, endpoint, append([]byte{9}, sealed[1:]...), false},
		{"too short", sealer, endpoint, []byte{sealVersion}, false},
		{"empty", sealer, endpoint, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.sealer.open(tt.endpoint, tt.sealed)
			if (err == nil) != tt.ok || tt.ok && got != secret {
				t.Errorf("open = %q, %v, want ok = %v", got, err, tt.ok)
			}
		})
	}
}

func TestLoadSealer(t *testing.T) {
	t.Parallel()
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	tests := []struct {
		name    string
		content string
		ok      bool
	}{
		{"with a newline", key + "\n", true},
		{"with a Windows newline", key + "\r\n", true},
		{"16 bytes", base64.StdEncoding.EncodeToString(make([]byte, 16)), false},
		{"not base64", "a password", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "webhook.key")
			if err := os.WriteFile(file, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadSealer(file); (err == nil) != tt.ok {
				t.Errorf("err = %v, want ok = %v", err, tt.ok)
			}
		})
	}
}
