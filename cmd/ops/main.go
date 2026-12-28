// Command ops calls an internal API, like curl. It shows the ops certificate, which not every
// curl can do: the one in Windows doesn't read .pem files.
//
//	ops [-d body] [-token token] transfer https://localhost:9093/internal/reviews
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
	flag.Parse()
	if flag.NArg() != 2 {
		return errors.New("usage: ops [-token token] [-d body] service url")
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
	client := &http.Client{Transport: id.Transport(flag.Arg(0)), Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(os.Stdout, resp.Body); err != nil {
		return err
	}
	fmt.Println()
	if resp.StatusCode >= 400 {
		return errors.New(resp.Status)
	}
	return nil
}
