package risk

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
	"github.com/theaveasso/cnpg/internal/platform/redis"
)

type fakeHistory struct {
	mu       sync.Mutex
	payments []Payment
	reads    int
	err      error
}

func (h *fakeHistory) add(p Payment) Payment {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.payments = append(h.payments, p)
	return p
}

func (h *fakeHistory) list(context.Context, uuid.UUID, time.Duration) ([]Payment, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	return slices.Clone(h.payments), h.err
}

func newRedis(t *testing.T, url string) *goredis.Client {
	t.Helper()
	rdb, err := redis.NewClient(url)
	if err != nil {
		t.Fatalf("redis: %v", err)
	}
	t.Cleanup(func() { rdb.Close() })
	return rdb
}

func newVelocity(t *testing.T, url string, h *fakeHistory) *Velocity {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	return NewVelocity(newRedis(t, url), DefaultLimits(), h.list)
}

func pay(amount int64, ago time.Duration) Payment {
	return Payment{ID: uuid.New(), Amount: amount, At: time.Now().Add(-ago)}
}

func wantRecent(t *testing.T, got Recent, err error, count int, amount int64, source string) {
	t.Helper()
	if want := (Recent{Count: count, Amount: amount, Source: source}); err != nil || got != want {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
}

func TestVelocity(t *testing.T) {
	t.Parallel()
	h := &fakeHistory{}
	v := newVelocity(t, redisURL, h)
	user := uuid.New()
	h.add(pay(700, 20*time.Minute))
	h.add(pay(9000, 25*time.Hour))

	first := h.add(pay(1500, 0))
	r, err := v.Record(t.Context(), user, first)
	wantRecent(t, r, err, 1, 2200, FromRedis)

	second := h.add(pay(2500, 0))
	for range 3 {
		r, err = v.Record(t.Context(), user, second)
		wantRecent(t, r, err, 2, 4700, FromRedis)
	}
	if h.reads != 1 {
		t.Errorf("read the database %d times, want once", h.reads)
	}

	if err := v.Forget(t.Context(), user, second); err != nil {
		t.Fatalf("forget: %v", err)
	}
	r, err = v.Record(t.Context(), user, first)
	wantRecent(t, r, err, 1, 2200, FromRedis)

	r, err = v.Record(t.Context(), uuid.New(), pay(100, 48*time.Hour))
	wantRecent(t, r, err, 2, 4700, FromRedis)
}

func TestVelocityConcurrent(t *testing.T) {
	t.Parallel()
	h := &fakeHistory{}
	v := newVelocity(t, redisURL, h)
	user := uuid.New()

	const n = 50
	counts := make([]int, n)
	var wg sync.WaitGroup
	for i := range counts {
		wg.Go(func() {
			r, err := v.Record(t.Context(), user, h.add(pay(100, 0)))
			if err != nil {
				t.Error(err)
			}
			counts[i] = r.Count
		})
	}
	wg.Wait()
	slices.Sort(counts)
	for i, got := range counts {
		if got < i+1 {
			t.Fatalf("counts = %v, some transfers were not seen", counts)
		}
	}
	r, err := v.Record(t.Context(), user, h.payments[0])
	wantRecent(t, r, err, n, n*100, FromRedis)
}

func TestVelocityWithoutRedis(t *testing.T) {
	t.Parallel()
	h := &fakeHistory{}
	v := newVelocity(t, "redis://127.0.0.1:1", h)
	user := uuid.New()
	h.add(pay(700, 20*time.Minute))
	p := h.add(pay(1500, 0))

	for range 2 {
		r, err := v.Record(t.Context(), user, p)
		wantRecent(t, r, err, 1, 2200, FromPostgres)
	}

	h.err = errors.New("postgres is down too")
	if _, err := v.Record(t.Context(), user, p); err == nil {
		t.Error("nothing could count, but Record succeeded")
	}
}

func TestVelocityCatchesUpAfterAnOutage(t *testing.T) {
	t.Parallel()
	h := &fakeHistory{}
	v := newVelocity(t, redisURL, h)
	v.ttl = 300 * time.Millisecond
	user := uuid.New()
	r, err := v.Record(t.Context(), user, h.add(pay(100, 0)))
	wantRecent(t, r, err, 1, 100, FromRedis)

	down := NewVelocity(newRedis(t, "redis://127.0.0.1:1"), DefaultLimits(), h.list)
	r, err = down.Record(t.Context(), user, h.add(pay(200, 0)))
	wantRecent(t, r, err, 2, 300, FromPostgres)

	time.Sleep(400 * time.Millisecond)
	r, err = v.Record(t.Context(), user, h.add(pay(400, 0)))
	wantRecent(t, r, err, 3, 700, FromRedis)
}
