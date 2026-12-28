// Command keygen makes the keys our services sign and encrypt with. It keeps the ones that
// are there. With -rotate it replaces the signing keys, while the services run.
package main

import (
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/reload"
)

const dir = "secrets"

var services = []string{"auth", "transfer"}

func main() {
	rotate := flag.Bool("rotate", false, "replace the signing keys. Tokens from the old ones work until they expire")
	revoke := flag.Bool("revoke", false, "with -rotate: refuse tokens from the old keys at once. Everyone needs a new token")
	wait := flag.Duration("wait", 2*reload.Interval, "with -rotate: how long running services get to read a new key, before anyone signs with it")
	flag.Parse()

	if err := run(*rotate, *revoke, *wait); err != nil {
		fmt.Fprintln(os.Stderr, "keygen:", err)
		os.Exit(1)
	}
}

func run(rotate, revoke bool, wait time.Duration) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, service := range services {
		private, public := filepath.Join(dir, service+"_ed25519.pem"), filepath.Join(dir, service+"_ed25519.pub.pem")
		switch exists, err := fileExists(private); {
		case err != nil:
			return err
		case !exists:
			if err := authn.CreateKeys(private, public); err != nil {
				return err
			}
			fmt.Println("wrote", private)
		case rotate:
			if err := authn.RotateKeys(private, public, wait, revoke); err != nil {
				return err
			}
			fmt.Println("replaced the key in", private)
		default:
			fmt.Println("kept", private)
		}
	}
	return generateSecret(filepath.Join(dir, "webhook.key"))
}

// generateSecret writes 32 random bytes in base64, like openssl rand -base64 32.
func generateSecret(path string) error {
	if exists, err := fileExists(path); exists || err != nil {
		fmt.Println("kept", path)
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

func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}
