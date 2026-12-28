// Command devca makes the certificates our services show each other, for development. It keeps
// the ones that are there, unless they expire soon, or -renew asks for new ones. Services that
// are running notice, and keep working.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/mtls/devca"
	"github.com/theaveasso/cnpg/internal/platform/reload"
)

const renewBefore = 30 * 24 * time.Hour

// ops is for people: the review API, and grpcurl in development.
var names = []string{"gateway", "auth", "wallet", "transfer", "notification", "webhook", "ops"}

func main() {
	dir := flag.String("dir", "secrets/tls", "where the certificates go")
	validity := flag.Duration("valid", 365*24*time.Hour, "how long they are valid")
	renew := flag.Bool("renew", false, "make new ones, even if the old ones are fine")
	wait := flag.Duration("wait", 2*reload.Interval, "how long running services get to read their files, before anyone uses the new CA, and again before the old one is refused")
	flag.Parse()

	if !*renew && allGood(*dir) {
		fmt.Println("kept the certificates in", *dir)
		return
	}
	if _, err := devca.Renew(*dir, *validity, *wait, names...); err != nil {
		fmt.Fprintln(os.Stderr, "devca:", err)
		os.Exit(1)
	}
	fmt.Printf("wrote certificates for %d names to %s, valid until %s\n", len(names), *dir, time.Now().Add(*validity).Format(time.DateOnly))
}

func allGood(dir string) bool {
	for _, name := range names {
		id, err := mtls.Load(filepath.Join(dir, name))
		if err != nil || time.Until(id.Expires()) < renewBefore {
			return false
		}
	}
	return true
}
