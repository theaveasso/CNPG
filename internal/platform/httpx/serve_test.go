package httpx_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/httpx"
)

func TestServePortInUse(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	if err := httpx.Serve(t.Context(), &http.Server{Addr: ln.Addr().String()}, time.Second); err == nil {
		t.Error("err = nil, want a listen error")
	}
}

func TestServeFinishesRunningRequests(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	started, release := make(chan struct{}), make(chan struct{})
	srv := &http.Server{Addr: addr, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "finished")
	})}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- httpx.Serve(ctx, srv, 5*time.Second) }()

	body := make(chan string, 1)
	go func() {
		for range 100 {
			resp, err := http.Get("http://" + addr)
			if err != nil {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body <- string(b)
			return
		}
		body <- "never connected"
	}()

	select {
	case <-started:
	case got := <-body:
		t.Fatal(got)
	}
	stop()
	select {
	case err := <-served:
		t.Fatalf("Serve returned %v while a request was running", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)

	if got := <-body; got != "finished" {
		t.Errorf("body = %q, want finished", got)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
}
