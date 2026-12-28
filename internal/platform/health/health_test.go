package health_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/health"
)

func up(context.Context) error { return nil }

func down(context.Context) error {
	return errors.New("dial tcp 10.1.2.3:5432: user=cnpg: connection refused")
}

func hangs(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func ignoresContext(context.Context) error {
	time.Sleep(10 * time.Second)
	return nil
}

func get(p *health.Probes, path string) (int, string) {
	mux := http.NewServeMux()
	p.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Code, rec.Body.String()
}

func TestReady(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		checks []health.Check
		code   int
		status string
		want   map[string]string
	}{
		{"no checks", nil, 200, "ready", nil},
		{"all up", []health.Check{health.Require("postgres", up), health.Optional("redis", up)},
			200, "ready", map[string]string{"postgres": "up", "redis": "up"}},
		{"required down", []health.Check{health.Require("postgres", down), health.Require("nats", up)},
			503, "unavailable", map[string]string{"postgres": "down", "nats": "up"}},
		{"optional down", []health.Check{health.Require("postgres", up), health.Optional("redis", down)},
			200, "ready", map[string]string{"postgres": "up", "redis": "down"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := health.New(slog.New(slog.DiscardHandler), tt.checks...)

			code, body := get(p, "/readyz")
			var got struct {
				Status string
				Checks map[string]string
			}
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if code != tt.code || got.Status != tt.status || !maps.Equal(got.Checks, tt.want) {
				t.Errorf("/readyz = %d %s, want %d %s %v", code, body, tt.code, tt.status, tt.want)
			}
			for _, secret := range []string{"10.1.2.3", "cnpg", "refused"} {
				if strings.Contains(body, secret) {
					t.Errorf("/readyz leaks %q: %s", secret, body)
				}
			}
			if code, _ := get(p, "/healthz"); code != 200 {
				t.Errorf("/healthz = %d, want 200", code)
			}
		})
	}
}

func TestReadyGivesUpOnSlowChecks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		checks []health.Check
		code   int
		took   time.Duration
	}{
		{"required", []health.Check{health.Require("postgres", hangs), health.Require("nats", hangs)}, 503, 2 * time.Second},
		{"required, ignores its context", []health.Check{health.Require("nats", ignoresContext)}, 503, 2 * time.Second},
		{"optional, ignores its context", []health.Check{health.Optional("nats", ignoresContext)}, 200, 500 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := health.New(slog.New(slog.DiscardHandler), tt.checks...)
				start := time.Now()
				code, body := get(p, "/readyz")
				if took := time.Since(start); code != tt.code || took != tt.took {
					t.Errorf("/readyz = %d %s after %s, want %d after %s", code, body, took, tt.code, tt.took)
				}
				time.Sleep(10 * time.Second)
			})
		})
	}
}

func TestDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := health.New(slog.New(slog.DiscardHandler))
		ctx, stop := context.WithCancel(t.Context())
		serving := p.Drain(ctx, 5*time.Second)
		if code, _ := get(p, "/readyz"); code != 200 {
			t.Fatalf("before: /readyz = %d, want 200", code)
		}

		stop()
		time.Sleep(4 * time.Second)
		if code, body := get(p, "/readyz"); code != 503 || !strings.Contains(body, "draining") {
			t.Errorf("draining: /readyz = %d %s, want 503 draining", code, body)
		}
		if code, _ := get(p, "/healthz"); code != 200 {
			t.Errorf("draining: /healthz = %d, want 200", code)
		}
		if serving.Err() != nil {
			t.Error("the servers were stopped before the delay")
		}

		time.Sleep(2 * time.Second)
		if serving.Err() == nil {
			t.Error("the servers were not stopped after the delay")
		}
	})
}

func TestProbe(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		check health.Check
		want  string
	}{
		{"ready", health.Require("postgres", up), ""},
		{"not ready", health.Require("postgres", down), `"postgres":"down"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			health.New(slog.New(slog.DiscardHandler), tt.check).Register(mux)
			srv := httptest.NewServer(mux)
			defer srv.Close()

			addr := srv.Listener.Addr().String()
			for _, addr := range []string{addr, addr[strings.LastIndex(addr, ":"):]} {
				err := health.Probe(addr)
				if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
					t.Errorf("Probe(%s) = %v, want %q", addr, err, tt.want)
				}
			}
		})
	}
	if err := health.Probe("127.0.0.1:1"); err == nil {
		t.Error("nothing listening: err = nil")
	}
}
