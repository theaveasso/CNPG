package risk

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/go-redis/v9"
)

//go:embed velocity.lua
var velocityLua string

var velocityScript = redis.NewScript(velocityLua)

var velocityFallbacks = promauto.NewCounter(prometheus.CounterOpts{
	Name: "risk_velocity_fallbacks_total",
	Help: "Velocity checks counted in Postgres, because Redis didn't answer.",
})

const (
	FromRedis    = "redis"
	FromPostgres = "postgres"

	cacheTTL = time.Minute
)

// Recent is what a user sent lately. Amount is US cents.
type Recent struct {
	Count  int    `json:"count"`
	Amount int64  `json:"amount"`
	Source string `json:"source"`
}

// A Payment is one transfer in a user's history. Amount is US cents.
type Payment struct {
	ID      uuid.UUID
	Amount  int64
	At      time.Time
	Checked bool // its own check is over, and let it through
}

func (p Payment) after(q Payment) bool {
	if !p.At.Equal(q.At) {
		return p.At.After(q.At)
	}
	return bytes.Compare(p.ID[:], q.ID[:]) > 0
}

// History returns what a user sent in the last window, from the database, without transfers that
// failed or were denied. A user's payments must show up there in the order of At.
type History func(ctx context.Context, user uuid.UUID, window time.Duration) ([]Payment, error)

// Velocity counts in Redis, so concurrent transfers on every instance see each other. Postgres has
// the truth: it fills Redis when a user isn't there, and does the counting while Redis is down.
//
// A payment counts itself and the ones in front of it, never the ones behind it, so of a burst
// exactly the limit goes through. In front is whoever was checked first. Postgres can't see a check
// that isn't saved yet, so there the ones created earlier are in front too.
type Velocity struct {
	rdb          *redis.Client
	history      History
	countWindow  time.Duration
	amountWindow time.Duration
	ttl          time.Duration
}

func NewVelocity(rdb *redis.Client, l Limits, history History) *Velocity {
	return &Velocity{rdb: rdb, history: history, countWindow: l.CountWindow, amountWindow: l.AmountWindow, ttl: cacheTTL}
}

// Record adds p to what user sent, once however often it is called, and returns the total up to p.
// p must be in the database already.
func (v *Velocity) Record(ctx context.Context, user uuid.UUID, p Payment) (Recent, error) {
	recent, found, redisErr := v.run(ctx, user, false, p)
	if redisErr == nil && found {
		return recent, nil
	}
	past, err := v.history(ctx, user, v.amountWindow)
	if err != nil {
		return Recent{}, fmt.Errorf("velocity of %s: %w", user, err)
	}
	if redisErr == nil {
		// The ones still waiting for their check add themselves when it is their turn.
		checked := slices.DeleteFunc(slices.Clone(past), func(q Payment) bool { return !q.Checked })
		if recent, _, redisErr = v.run(ctx, user, true, append(checked, p)...); redisErr == nil {
			return recent, nil
		}
	}
	slog.WarnContext(ctx, "velocity: redis unavailable, counted in postgres", "err", redisErr)
	velocityFallbacks.Inc()
	behind := func(q Payment) bool { return !q.Checked && q.after(p) }
	return v.count(slices.DeleteFunc(past, behind)), nil
}

// Recent reads a user's total from the database, and adds nothing.
func (v *Velocity) Recent(ctx context.Context, user uuid.UUID) (Recent, error) {
	past, err := v.history(ctx, user, v.amountWindow)
	if err != nil {
		return Recent{}, fmt.Errorf("velocity of %s: %w", user, err)
	}
	return v.count(past), nil
}

// Forget takes back a transfer that moved no money.
func (v *Velocity) Forget(ctx context.Context, user uuid.UUID, p Payment) error {
	return v.rdb.ZRem(ctx, velocityKey(user), member(p)).Err()
}

func (v *Velocity) run(ctx context.Context, user uuid.UUID, fill bool, payments ...Payment) (Recent, bool, error) {
	args := []any{v.countWindow.Milliseconds(), v.amountWindow.Milliseconds(), min(v.ttl, v.amountWindow).Milliseconds(), 0}
	if fill {
		args[3] = 1
	}
	for _, p := range payments {
		args = append(args, p.At.UnixMilli(), member(p))
	}
	out, err := velocityScript.Run(ctx, v.rdb, []string{velocityKey(user)}, args...).Int64Slice()
	if err != nil {
		return Recent{}, false, err
	}
	return Recent{Count: int(out[0]), Amount: out[1], Source: FromRedis}, out[0] >= 0, nil
}

func (v *Velocity) count(past []Payment) Recent {
	r := Recent{Source: FromPostgres}
	now := time.Now()
	for _, p := range past {
		if now.Sub(p.At) < v.countWindow {
			r.Count++
		}
		if now.Sub(p.At) < v.amountWindow {
			r.Amount += p.Amount
		}
	}
	return r
}

func velocityKey(user uuid.UUID) string {
	return "risk:velocity:" + user.String()
}

func member(p Payment) string {
	return fmt.Sprintf("%s:%d", p.ID, p.Amount)
}
