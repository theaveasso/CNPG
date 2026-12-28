package authn

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/reload"
)

// MaxTTL is the longest an access token can live. A key that was replaced is still accepted
// for that long.
const MaxTTL = time.Hour

const validUntil = "Valid-Until"

// key is one key in a file. A key file has the one in use first, and can have others: the one
// before it, whose tokens are still out there, or the next one.
type key struct {
	public  ed25519.PublicKey
	private ed25519.PrivateKey // empty in a public key file
	until   time.Time          // zero, or when to stop accepting it
}

func (k key) expired(now time.Time) bool {
	return !k.until.IsZero() && now.After(k.until)
}

type keySet []key

func (s keySet) find(id string, now time.Time) (ed25519.PublicKey, error) {
	for _, k := range s {
		if KeyID(k.public) != id {
			continue
		}
		if k.expired(now) {
			return nil, fmt.Errorf("key %s was replaced", id)
		}
		return k.public, nil
	}
	return nil, fmt.Errorf("unknown key id %q", id)
}

// loadKeys reads the file again when it changes.
func loadKeys(path string, private bool) (func() keySet, error) {
	files, err := reload.New(func(contents [][]byte) (keySet, error) { return parseKeys(contents[0], private) }, path)
	if err != nil {
		return nil, fmt.Errorf("keys in %s: %w", path, err)
	}
	return files.Get, nil
}

func parseKeys(data []byte, private bool) (keySet, error) {
	var keys keySet
	for len(bytes.TrimSpace(data)) > 0 {
		var block *pem.Block
		if block, data = pem.Decode(data); block == nil {
			return nil, errors.New("not a PEM file, or only half of one")
		}
		k, err := parseKey(block, private)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, errors.New("no key")
	}
	return keys, nil
}

func parseKey(block *pem.Block, private bool) (k key, err error) {
	var parsed any
	if private {
		parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	} else {
		parsed, err = x509.ParsePKIXPublicKey(block.Bytes)
	}
	if err != nil {
		return key{}, err
	}
	switch p := parsed.(type) {
	case ed25519.PrivateKey:
		k.private, k.public = p, p.Public().(ed25519.PublicKey)
	case ed25519.PublicKey:
		k.public = p
	default:
		return key{}, fmt.Errorf("the key is a %T, want ed25519", parsed)
	}
	if s := block.Headers[validUntil]; s != "" {
		if k.until, err = time.Parse(time.RFC3339, s); err != nil {
			return key{}, fmt.Errorf("%s: %w", validUntil, err)
		}
	}
	return k, nil
}

// CreateKeys makes a key and writes both files.
func CreateKeys(privatePath, publicPath string) error {
	k, err := newKey()
	if err != nil {
		return err
	}
	return writeKeys(privatePath, publicPath, keySet{k})
}

// RotateKeys replaces the key in use, while services run. First they all learn the new key,
// and only after wait, when they have read it, does the signer use it. Tokens from the old key
// work until they expire. With revoke they stop at once: that is for a key someone stole.
func RotateKeys(privatePath, publicPath string, wait time.Duration, revoke bool) error {
	data, err := os.ReadFile(privatePath)
	if err != nil {
		return err
	}
	current, err := parseKeys(data, true)
	if err != nil {
		return fmt.Errorf("%s: %w", privatePath, err)
	}
	next, err := newKey()
	if err != nil {
		return err
	}
	if revoke {
		return writeKeys(privatePath, publicPath, keySet{next})
	}

	var old keySet
	for _, k := range current {
		if !k.expired(time.Now()) {
			old = append(old, k)
		}
	}
	if err := writeKeys(privatePath, publicPath, append(append(keySet{}, old...), next)); err != nil {
		return err
	}
	time.Sleep(wait)
	for i := range old {
		if old[i].until.IsZero() {
			old[i].until = time.Now().Add(MaxTTL + clockSkew)
		}
	}
	return writeKeys(privatePath, publicPath, append(keySet{next}, old...))
}

func newKey() (key, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	return key{public: public, private: private}, err
}

// writeKeys writes the public file first: a token must never come before the key to check it.
func writeKeys(privatePath, publicPath string, keys keySet) error {
	var private, public bytes.Buffer
	for _, k := range keys {
		headers := map[string]string{}
		if !k.until.IsZero() {
			headers[validUntil] = k.until.UTC().Format(time.RFC3339)
		}
		privateDER, err := x509.MarshalPKCS8PrivateKey(k.private)
		if err != nil {
			return err
		}
		publicDER, err := x509.MarshalPKIXPublicKey(k.public)
		if err != nil {
			return err
		}
		if err := pem.Encode(&private, &pem.Block{Type: "PRIVATE KEY", Headers: headers, Bytes: privateDER}); err != nil {
			return err
		}
		if err := pem.Encode(&public, &pem.Block{Type: "PUBLIC KEY", Headers: headers, Bytes: publicDER}); err != nil {
			return err
		}
	}
	if err := os.WriteFile(publicPath, public.Bytes(), 0o644); err != nil {
		return err
	}
	return os.WriteFile(privatePath, private.Bytes(), 0o600)
}
