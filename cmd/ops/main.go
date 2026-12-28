// Command ops calls an internal API, like curl. It shows the ops certificate, which not every
// curl can do: the one in Windows doesn't read .pem files.
//
//	ops [-d body] [-token token] transfer https://localhost:9093/internal/reviews
//	ops -o wallet.pprof wallet https://localhost:9091/internal/debug/pprof/heap
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/mtls"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ops:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := flag.String("tls", "secrets/tls/ops", "the directory with the certificate")
	token := flag.String("token", os.Getenv("OPS_TOKEN"), "the access token, or OPS_TOKEN")
	body := flag.String("d", "", "a JSON body, which makes it a POST")
	file := flag.String("o", "", "save the answer in this `file`")
	timeout := flag.Duration("timeout", 2*time.Minute, "how long the whole answer can take")
	flag.Parse()
	if flag.NArg() != 2 {
		return errors.New("usage: ops [-token token] [-d body] [-o file] service url")
	}
	id, err := mtls.Load(*dir)
	if err != nil {
		return err
	}

	method, content := http.MethodGet, io.Reader(nil)
	if *body != "" {
		method, content = http.MethodPost, strings.NewReader(*body)
	}
	req, err := http.NewRequest(method, flag.Arg(1), content)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if *token != "" {
		req.Header.Set("Authorization", "Bearer "+*token)
	}
	transport := id.Transport(flag.Arg(0))
	transport.ResponseHeaderTimeout = 0 // a CPU profile only answers when it is done
	client := &http.Client{Transport: transport, Timeout: *timeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if *file != "" && resp.StatusCode < 400 {
		return save(*file, resp.Body)
	}
	if _, err := io.Copy(os.Stdout, resp.Body); err != nil {
		return err
	}
	fmt.Println()
	if resp.StatusCode >= 400 {
		return errors.New(resp.Status)
	}
	return nil
}

func save(path string, r io.Reader) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
