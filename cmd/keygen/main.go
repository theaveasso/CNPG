package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
)

const dir = "secrets"

var services = []string{"auth", "transfer"}

func main() {
	for _, service := range services {
		if err := generate(service); err != nil {
			fmt.Fprintln(os.Stderr, "keygen:", err)
			os.Exit(1)
		}
	}
	if err := generateSecret("webhook.key"); err != nil {
		fmt.Fprintln(os.Stderr, "keygen:", err)
		os.Exit(1)
	}
}

// generateSecret writes 32 random bytes in base64, like openssl rand -base64 32.
func generateSecret(name string) error {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		fmt.Println("kept", path)
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	key := make([]byte, 32)
	rand.Read(key)
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600); err != nil {
		return err
	}
	fmt.Println("wrote", path)
	return nil
}

func generate(service string) error {
	privateFile, publicFile := service+"_ed25519.pem", service+"_ed25519.pub.pem"
	if _, err := os.Stat(filepath.Join(dir, privateFile)); err == nil {
		fmt.Println("kept", filepath.Join(dir, privateFile))
		return nil
	}

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return err
	}
	publicDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writePEM(privateFile, "PRIVATE KEY", privateDER, 0o600); err != nil {
		return err
	}
	return writePEM(publicFile, "PUBLIC KEY", publicDER, 0o644)
}

func writePEM(name, blockType string, der []byte, perm os.FileMode) error {
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if err := pem.Encode(f, &pem.Block{Type: blockType, Bytes: der}); err != nil {
		f.Close()
		return err
	}
	fmt.Println("wrote", path)
	return f.Close()
}
