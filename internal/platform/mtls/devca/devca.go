// Package devca is a certificate authority for development and tests. Its private key only
// ever lives in memory: once it is gone, nobody can issue another certificate that our
// services trust.
package devca

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// A CA issues certificates that expire when it does.
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func New(validity time.Duration) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "cnpg development CA " + now.UTC().Format(time.RFC3339)},
		NotBefore:             now.Add(-5 * time.Minute), // clocks drift
		NotAfter:              now.Add(validity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true, // it signs services' certificates, never another CA's
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{cert: cert, key: key}, nil
}

// Write gives the service called name a directory in dir, with ca.pem, cert.pem and key.pem.
// Its name is the only one in the certificate: servers prove it, and clients are known by it.
func (ca *CA) Write(dir, name string) error {
	dir = filepath.Join(dir, name)
	if err := writeCAs(dir, ca.cert); err != nil {
		return err
	}
	return ca.issue(dir, name)
}

func (ca *CA) issue(dir, name string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	template := &x509.Certificate{
		Subject:   pkix.Name{CommonName: name},
		DNSNames:  []string{name},
		NotBefore: ca.cert.NotBefore,
		NotAfter:  ca.cert.NotAfter,
		KeyUsage:  x509.KeyUsageDigitalSignature,
		// Every service is a server to some and a client of others.
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, key.Public(), ca.key)
	if err != nil {
		return err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := write(filepath.Join(dir, "key.pem"), "PRIVATE KEY", 0o600, pkcs8); err != nil {
		return err
	}
	return write(filepath.Join(dir, "cert.pem"), "CERTIFICATE", 0o644, der)
}

// Renew gives every service a certificate from a new CA. Services that are running keep
// working: first they all learn to trust the new CA next to the old one, and only after
// wait, when they have read that, do they get certificates from it. After another wait they
// stop trusting the old CA, so a certificate that was stolen is worth nothing.
func Renew(dir string, validity, wait time.Duration, names ...string) (*CA, error) {
	ca, err := New(validity)
	if err != nil {
		return nil, err
	}
	var old *x509.Certificate
	for _, name := range names {
		if old = currentCA(filepath.Join(dir, name)); old != nil {
			break
		}
	}
	trusted := []*x509.Certificate{ca.cert}
	if old != nil {
		trusted = append(trusted, old)
	}
	for _, name := range names {
		if err := writeCAs(filepath.Join(dir, name), trusted...); err != nil {
			return nil, err
		}
	}
	if old != nil {
		time.Sleep(wait)
	}
	for _, name := range names {
		if err := ca.issue(filepath.Join(dir, name), name); err != nil {
			return nil, err
		}
	}
	if old != nil {
		time.Sleep(wait)
		for _, name := range names {
			if err := writeCAs(filepath.Join(dir, name), ca.cert); err != nil {
				return nil, err
			}
		}
	}
	return ca, nil
}

// currentCA is the one that issued the certificate in dir, unless it has expired.
func currentCA(dir string) *x509.Certificate {
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	if err != nil {
		return nil
	}
	rest, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	for err == nil {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			return nil
		}
		ca, parseErr := x509.ParseCertificate(block.Bytes)
		if parseErr == nil && pair.Leaf.CheckSignatureFrom(ca) == nil && time.Now().Before(ca.NotAfter) {
			return ca
		}
	}
	return nil
}

func writeCAs(dir string, cas ...*x509.Certificate) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ders := make([][]byte, len(cas))
	for i, ca := range cas {
		ders[i] = ca.Raw
	}
	return write(filepath.Join(dir, "ca.pem"), "CERTIFICATE", 0o644, ders...)
}

func write(path, kind string, perm os.FileMode, ders ...[]byte) error {
	var out bytes.Buffer
	for _, der := range ders {
		if err := pem.Encode(&out, &pem.Block{Type: kind, Bytes: der}); err != nil {
			return fmt.Errorf("encode %s: %w", path, err)
		}
	}
	return os.WriteFile(path, out.Bytes(), perm)
}
