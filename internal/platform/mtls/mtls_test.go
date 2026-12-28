package mtls_test

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/mtls/devca"
	"github.com/theaveasso/cnpg/internal/platform/reload"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func newDir(t *testing.T, names ...string) string {
	t.Helper()
	ca, err := devca.New(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range names {
		if err := ca.Write(dir, name); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, dir, name string) *mtls.Identity {
	t.Helper()
	id, err := mtls.Load(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func newServer(t *testing.T, id *mtls.Identity, callers ...string) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(mtls.Allow(callers...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, mtls.PeerFrom(r.Context()))
	})))
	srv.TLS = id.Server()
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelInfo)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL
}

func get(t *testing.T, transport *http.Transport, url string) (int, string, error) {
	t.Helper()
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get(url)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func TestHTTP(t *testing.T) {
	t.Parallel()
	dir, elsewhere := newDir(t, "auth", "gateway", "webhook"), newDir(t, "gateway")
	url := newServer(t, load(t, dir, "auth"), "gateway")

	tests := []struct {
		name      string
		transport *http.Transport
		url       string
		status    int
		err       string
	}{
		{"allowed", load(t, dir, "gateway").Transport("auth"), url, 200, ""},
		{"another of our services", load(t, dir, "webhook").Transport("auth"), url, 403, ""},
		{"the server is not who we want", load(t, dir, "gateway").Transport("wallet"), url, 0, "not wallet"},
		{"the right name from another CA", load(t, elsewhere, "gateway").Transport("auth"), url, 0, "unknown authority"},
		{"no certificate", &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, url, 0, "certificate required"},
		{"a plain URL", load(t, dir, "gateway").Transport("auth"), strings.Replace(url, "https", "http", 1), 0, "must start with https"},
		{"plain HTTP", &http.Transport{}, strings.Replace(url, "https", "http", 1), 400, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			code, body, err := get(t, tt.transport, tt.url)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("err = %v, want one with %q", err, tt.err)
				}
				return
			}
			if err != nil || code != tt.status {
				t.Errorf("got %d %s, %v; want %d", code, body, err, tt.status)
			}
			if code == 200 && body != "gateway" {
				t.Errorf("the peer is %q, want gateway", body)
			}
		})
	}
}

func TestAllowNeedsTLS(t *testing.T) {
	t.Parallel()
	rr := httptest.NewRecorder()
	mtls.Allow("gateway", "")(http.NotFoundHandler()).ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
}

func TestGRPC(t *testing.T) {
	t.Parallel()
	dir, elsewhere := newDir(t, "wallet", "gateway", "transfer", "webhook"), newDir(t, "gateway")
	srv := grpcx.NewServer(slog.New(slog.DiscardHandler), load(t, dir, "wallet").GRPCServer(mtls.Callers{
		"grpc.health.v1.Health":        {"gateway"},
		"/grpc.health.v1.Health/Watch": {"transfer"},
	}))
	healthpb.RegisterHealthServer(srv, health.NewServer())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(srv.Stop)

	tests := []struct {
		name  string
		creds credentials.TransportCredentials
		check codes.Code
		watch codes.Code
	}{
		{"service rule", load(t, dir, "gateway").GRPCClient("wallet"), codes.OK, codes.PermissionDenied},
		{"method rule", load(t, dir, "transfer").GRPCClient("wallet"), codes.PermissionDenied, codes.OK},
		{"no rule", load(t, dir, "webhook").GRPCClient("wallet"), codes.PermissionDenied, codes.PermissionDenied},
		{"another server", load(t, dir, "gateway").GRPCClient("auth"), codes.Unavailable, codes.Unavailable},
		{"another CA", load(t, elsewhere, "gateway").GRPCClient("wallet"), codes.Unavailable, codes.Unavailable},
		{"plain text", insecure.NewCredentials(), codes.Unavailable, codes.Unavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(tt.creds))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			client := healthpb.NewHealthClient(conn)
			if _, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{}); status.Code(err) != tt.check {
				t.Errorf("check: %v, want %s", err, tt.check)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
			if err == nil {
				_, err = stream.Recv()
			}
			if status.Code(err) != tt.watch {
				t.Errorf("watch: %v, want %s", err, tt.watch)
			}
		})
	}
}

func TestRenewWhileRunning(t *testing.T) {
	t.Parallel()
	dir := newDir(t, "auth", "gateway")
	auth := load(t, dir, "auth")
	time.Sleep(reload.Interval / 2) // so they don't read their files at the same moments
	gateway := load(t, dir, "gateway")
	url, before := newServer(t, auth, "gateway"), gateway.Expires()

	old := t.TempDir()
	if err := os.CopyFS(old, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	renewed := make(chan error, 1)
	go func() {
		_, err := devca.Renew(dir, 2*time.Hour, 2*reload.Interval, "auth", "gateway")
		renewed <- err
	}()
	var until time.Time
	for until.IsZero() || time.Now().Before(until) {
		select {
		case err := <-renewed:
			if err != nil {
				t.Fatal(err)
			}
			until = time.Now().Add(2 * reload.Interval)
		case <-time.After(20 * time.Millisecond):
		}
		if code, _, err := get(t, gateway.Transport("auth"), url); code != 200 {
			t.Fatalf("a call during or after the renewal: %d, %v", code, err)
		}
	}
	if !gateway.Expires().After(before.Add(30 * time.Minute)) {
		t.Errorf("the certificate still expires at %s", gateway.Expires())
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(old, "gateway", "cert.pem"), filepath.Join(old, "gateway", "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	thief := &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify:   true,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &pair, nil },
	}}
	if code, _, err := get(t, thief, url); err == nil {
		t.Errorf("the old certificate after the renewal: got %d, want an error", code)
	}
}

func TestLoadRefuses(t *testing.T) {
	t.Parallel()
	dir, other := newDir(t, "auth"), newDir(t, "auth")
	if err := os.Remove(filepath.Join(dir, "auth", "ca.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := mtls.Load(filepath.Join(dir, "auth")); err == nil || !strings.Contains(err.Error(), "make certs") {
		t.Errorf("no CA: err = %v, want one that says what to do", err)
	}
	ca, err := os.ReadFile(filepath.Join(other, "auth", "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth", "ca.pem"), ca, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mtls.Load(filepath.Join(dir, "auth")); err == nil {
		t.Error("a certificate from another CA: no error")
	}
}
