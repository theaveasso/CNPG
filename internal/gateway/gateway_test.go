package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/redis"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var ok = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

func newTestRedis(t *testing.T, url string) *goredis.Client {
	t.Helper()
	rdb, err := redis.NewClient(url)
	if err != nil {
		t.Fatalf("redis: %v", err)
	}
	t.Cleanup(func() { rdb.Close() })
	return rdb
}

func TestErrorsFromWallet(t *testing.T) {
	t.Parallel()
	invalid := &apperr.ValidationError{}
	invalid.Add("amount", "must be positive")

	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"validation", invalid, 422, "invalid_input"},
		{"rule", apperr.NewRule("insufficient_funds", "insufficient funds"), 422, "insufficient_funds"},
		{"not found", apperr.ErrNotFound, 404, "not_found"},
		{"conflict", apperr.ErrConflict, 409, "conflict"},
		{"unauthenticated", apperr.ErrUnauthenticated, 401, "unauthenticated"},
		{"forbidden", apperr.ErrForbidden, 403, "forbidden"},
		{"key required", idempotency.ErrKeyRequired, 422, "idempotency_key_required"},
		{"key reused", idempotency.ErrKeyReused, 422, "idempotency_key_reused"},
		{"in progress", idempotency.ErrInProgress, 409, "request_in_progress"},
		{"timeout", status.Error(codes.DeadlineExceeded, "too slow"), 504, "upstream_timeout"},
		{"down", status.Error(codes.Unavailable, "10.0.0.7 refused"), 502, "upstream_unavailable"},
		{"internal", errors.New("10.0.0.7 refused"), 500, "internal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			httpx.Error(rr, httptest.NewRequest("GET", "/", nil), fromRPC(grpcx.ToStatus(tt.err).Err()))

			var body struct {
				Error struct {
					Code   string            `json:"code"`
					Fields map[string]string `json:"fields"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %q: %v", rr.Body, err)
			}
			if rr.Code != tt.status || body.Error.Code != tt.code {
				t.Errorf("got %d %q, want %d %q", rr.Code, body.Error.Code, tt.status, tt.code)
			}
			if strings.Contains(rr.Body.String(), "10.0.0.7") {
				t.Errorf("body leaks an internal address: %s", rr.Body)
			}
			if tt.name == "validation" && body.Error.Fields["amount"] != "must be positive" {
				t.Errorf("fields = %v, want the amount problem", body.Error.Fields)
			}
		})
	}
}

func TestCORS(t *testing.T) {
	t.Parallel()
	h := cors([]string{"https://app.example"})(ok)

	tests := []struct {
		name, method, origin string
		status               int
		allowed              string
	}{
		{"allowed origin", "GET", "https://app.example", 200, "https://app.example"},
		{"other origin", "GET", "https://evil.example", 200, ""},
		{"no origin", "GET", "", 200, ""},
		{"preflight", "OPTIONS", "https://app.example", 204, "https://app.example"},
		{"preflight from another origin", "OPTIONS", "https://evil.example", 204, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "/", nil)
			if tt.origin != "" {
				r.Header.Set("Origin", tt.origin)
			}
			if tt.method == "OPTIONS" {
				r.Header.Set("Access-Control-Request-Method", "POST")
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, r)
			if got := rr.Header().Get("Access-Control-Allow-Origin"); rr.Code != tt.status || got != tt.allowed {
				t.Errorf("got %d %q, want %d %q", rr.Code, got, tt.status, tt.allowed)
			}
		})
	}
}

func TestRateLimitConcurrent(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test")
	}
	key := "test:" + uuid.NewString()
	h := NewLimiter(newTestRedis(t, redisURL), 5, time.Hour).Middleware(func(*http.Request) string { return key })(ok)

	const n = 20
	var allowed atomic.Int32
	done := make(chan struct{}, n)
	for range n {
		go func() {
			defer func() { done <- struct{}{} }()
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
			switch rr.Code {
			case http.StatusOK:
				allowed.Add(1)
			case http.StatusTooManyRequests:
				if rr.Header().Get("Retry-After") == "" {
					t.Error("429 without Retry-After")
				}
			default:
				t.Errorf("status = %d, want 200 or 429", rr.Code)
			}
		}()
	}
	for range n {
		<-done
	}
	if got := allowed.Load(); got != 5 {
		t.Errorf("%d requests allowed, want 5", got)
	}
}

func TestRateLimitAllowsWhenRedisIsDown(t *testing.T) {
	t.Parallel()
	h := NewLimiter(newTestRedis(t, "redis://127.0.0.1:1"), 1, time.Minute).Middleware(clientNetwork)(ok)
	for range 2 {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
		if rr.Code != http.StatusOK {
			t.Errorf("status = %d, want 200", rr.Code)
		}
	}
}
