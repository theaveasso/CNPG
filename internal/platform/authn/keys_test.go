package authn

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/reload"
)

type keyFiles struct{ private, public string }

func newKeyFiles(t *testing.T) (keyFiles, *Signer, *Verifier) {
	t.Helper()
	dir := t.TempDir()
	f := keyFiles{filepath.Join(dir, "key.pem"), filepath.Join(dir, "key.pub.pem")}
	if err := CreateKeys(f.private, f.public); err != nil {
		t.Fatal(err)
	}
	signer, err := LoadSigner(f.private, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := LoadVerifier(f.public)
	if err != nil {
		t.Fatal(err)
	}
	return f, signer, verifier
}

func mustSign(t *testing.T, s *Signer) string {
	t.Helper()
	token, err := s.Sign(uuid.New(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestRotateKeysWhileRunning(t *testing.T) {
	t.Parallel()
	f, signer, verifier := newKeyFiles(t)
	before := mustSign(t, signer)
	oldKey := KeyID(signer.PublicKey())

	rotated := make(chan error, 1)
	go func() { rotated <- RotateKeys(f.private, f.public, 2*reload.Interval, false) }()
	deadline := time.Now().Add(6 * reload.Interval)
	for KeyID(signer.PublicKey()) == oldKey {
		if time.Now().After(deadline) {
			t.Fatal("the signer still uses the old key")
		}
		token := mustSign(t, signer)
		for name, v := range map[string]*Verifier{"other services": verifier, "auth itself": signer.Verifier()} {
			if _, err := v.Verify(token); err != nil {
				t.Fatalf("%s refuse a new token during the rotation: %v", name, err)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := <-rotated; err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"before": before, "after": mustSign(t, signer)} {
		if _, err := verifier.Verify(token); err != nil {
			t.Errorf("a token from %s the rotation: %v", name, err)
		}
	}

	if err := RotateKeys(f.private, f.public, 0, true); err != nil {
		t.Fatal(err)
	}
	fresh, err := LoadVerifier(f.public)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Verify(before); err == nil {
		t.Error("a token from a revoked key still works")
	}
}

func TestOldKeyStopsWorking(t *testing.T) {
	t.Parallel()
	f, signer, _ := newKeyFiles(t)
	token := mustSign(t, signer)
	if err := RotateKeys(f.private, f.public, 0, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.public)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := parseKeys(data, false)
	if err != nil || len(keys) != 2 {
		t.Fatalf("%d keys, %v; want the new and the old one", len(keys), err)
	}
	if !keys[0].until.IsZero() || time.Until(keys[1].until) < MaxTTL {
		t.Errorf("valid until %v and %v, want forever, and as long as a token", keys[0].until, keys[1].until)
	}

	for left, want := range map[time.Duration]bool{time.Minute: true, -time.Minute: false} {
		keys[1].until = time.Now().Add(left)
		_, err := newVerifier(func() keySet { return keys }).Verify(token)
		if (err == nil) != want {
			t.Errorf("with %s left: err = %v, want accepted = %v", left, err, want)
		}
	}

	if err := RotateKeys(f.private, f.public, 0, false); err != nil {
		t.Fatal(err)
	}
	if data, err = os.ReadFile(f.private); err != nil {
		t.Fatal(err)
	}
	if again, err := parseKeys(data, true); err != nil || len(again) != 3 || again[1].until.IsZero() {
		t.Errorf("after two rotations: %d keys, %v; want 3, and only the new one valid forever", len(again), err)
	}
}

func TestParseKeysRefuses(t *testing.T) {
	t.Parallel()
	f, _, _ := newKeyFiles(t)
	good, err := os.ReadFile(f.public)
	if err != nil {
		t.Fatal(err)
	}
	private, err := os.ReadFile(f.private)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"empty":          "",
		"not PEM":        "hello",
		"half a file":    string(good) + string(good[:40]),
		"a private key":  string(private),
		"a broken date":  strings.Replace(string(good), "KEY-----\n", "KEY-----\nValid-Until: soon\n\n", 1),
		"not really DER": "-----BEGIN PUBLIC KEY-----\naGVsbG8=\n-----END PUBLIC KEY-----\n",
	} {
		if _, err := parseKeys([]byte(data), false); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRequireRole(t *testing.T) {
	t.Parallel()
	signer := newSigner(t)
	h := signer.Verifier().Require(RequireRole(RoleReviewer)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	for name, tt := range map[string]struct {
		roles  []string
		status int
	}{
		"no role":      {nil, http.StatusForbidden},
		"another role": {[]string{"reviewers", "admin"}, http.StatusForbidden},
		"reviewer":     {[]string{"admin", RoleReviewer}, http.StatusOK},
	} {
		token, err := signer.Sign(uuid.New(), time.Now(), tt.roles...)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		if rr.Code != tt.status {
			t.Errorf("%s: status = %d, want %d", name, rr.Code, tt.status)
		}
	}
}
