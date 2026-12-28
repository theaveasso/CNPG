package gateway

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
)

//go:embed ratelimit.lua
var tokenBucketLua string

var tokenBucket = redis.NewScript(tokenBucketLua)

type Limiter struct {
	rdb    *redis.Client
	limit  int
	period time.Duration
}

func NewLimiter(rdb *redis.Client, limit int, period time.Duration) *Limiter {
	return &Limiter{rdb, limit, period}
}

type Decision struct {
	Allowed    bool
	Remaining  int
	RetryAfter time.Duration
}

func (l *Limiter) Allow(ctx context.Context, key string) (Decision, error) {
	resp, err := tokenBucket.Run(ctx, l.rdb, []string{"ratelimit:" + key}, l.limit, l.period.Milliseconds()).Int64Slice()
	if err != nil {
		return Decision{}, fmt.Errorf("rate limit %s: %w", key, err)
	}
	return Decision{Allowed: resp[0] == 1, Remaining: int(resp[1]), RetryAfter: time.Duration(resp[2]) * time.Millisecond}, nil
}

func (l *Limiter) Middleware(key func(*http.Request) string) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d, err := l.Allow(r.Context(), key(r))
			if err != nil {
				slog.WarnContext(r.Context(), "rate limiter unavailable, request allowed", "err", err)
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(l.limit))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(d.Remaining))
			if !d.Allowed {
				secs := math.Ceil(d.RetryAfter.Seconds())
				w.Header().Set("Retry-After", strconv.Itoa(int(secs)))
				httpx.Error(w, r, errRateLimited)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func clientNetwork(r *http.Request) string {
	return "ip:" + clientip.Network(clientip.From(r.Context()))
}

func userID(r *http.Request) string {
	id, _ := authn.UserID(r.Context())
	return "user:" + id.String()
}
