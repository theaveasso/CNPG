package gateway

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
)

func TestClientAddress(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get(clientip.Header))
	}))
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxies, err := clientip.ParseProxies("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	auth := Upstream{target, http.DefaultTransport}
	h := New(Config{
		Auth: auth, Webhooks: auth, WalletHTTP: auth, Proxies: proxies, Redis: newTestRedis(t, redisURL),
		IPLimit: 2, UserLimit: 1, Logger: slog.New(slog.DiscardHandler),
	})

	id := uuid.New()
	id[0], id[1] = 0x20, 0x01
	network := id.String()[:4] + ":" + id.String()[4:8] + ":" + id.String()[9:13] + ":" + id.String()[14:18]
	direct, behind := "["+network+"::1]:1234", "10.0.0.5:1234"
	steps := []struct {
		name, remote, forwarded string
		status                  int
		client                  string
	}{
		{"direct", direct, "", 200, network + "::1"},
		{"direct, and lies", direct, "198.51.100.1", 200, network + "::1"},
		{"lies to get around the limit", direct, "198.51.100.2", 429, ""},
		{"the same client through a proxy", behind, network + "::1", 429, ""},
		{"lies through a proxy", behind, "198.51.100.3, " + network + "::1", 429, ""},
		{"another address in the same network", behind, network + "::ffff", 429, ""},
		{"another client through the proxy", behind, network[:len(network)-4] + "1::1", 200, network[:len(network)-4] + "1::1"},
	}
	for _, tt := range steps {
		r := httptest.NewRequest("POST", "/v1/auth/login", nil)
		r.RemoteAddr = tt.remote
		if tt.forwarded != "" {
			r.Header.Set(clientip.Header, tt.forwarded)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		if rr.Code != tt.status {
			t.Errorf("%s: status = %d, want %d", tt.name, rr.Code, tt.status)
		}
		if rr.Code == 200 && rr.Body.String() != canonical(t, tt.client) {
			t.Errorf("%s: auth is told %q, want %q", tt.name, rr.Body, tt.client)
		}
		if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no secure headers", tt.name)
		}
	}
}

func canonical(t *testing.T, addr string) string {
	t.Helper()
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "[" + addr + "]:1"
	return clientip.Proxies(nil).Client(r).String()
}
