package risk

import (
	"bytes"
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

const noRedis = "redis://127.0.0.1:1"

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

func (h *fakeHistory) check(p Payment) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.payments {
		if h.payments[i].ID == p.ID {
			h.payments[i].Checked = true
		}
	}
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
	h.check(h.add(pay(700, 20*time.Minute)))
	h.check(h.add(pay(9000, 25*time.Hour)))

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

	h.check(first)
	h.check(second)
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
		if got != i+1 {
			t.Fatalf("counts = %v, want each number from 1 to %d once", counts, n)
		}
	}
	r, err := v.Record(t.Context(), user, h.payments[0])
	wantRecent(t, r, err, n, n*100, FromRedis)
}

func TestVelocityWithoutRedis(t *testing.T) {
	t.Parallel()
	h := &fakeHistory{}
	v := newVelocity(t, noRedis, h)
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
	first := h.add(pay(100, 0))
	r, err := v.Record(t.Context(), user, first)
	wantRecent(t, r, err, 1, 100, FromRedis)
	h.check(first)

	down := NewVelocity(newRedis(t, noRedis), DefaultLimits(), h.list)
	second := h.add(pay(200, 0))
	r, err = down.Record(t.Context(), user, second)
	wantRecent(t, r, err, 2, 300, FromPostgres)
	h.check(second)

	time.Sleep(400 * time.Millisecond)
	r, err = v.Record(t.Context(), user, h.add(pay(400, 0)))
	wantRecent(t, r, err, 3, 700, FromRedis)
}

func TestVelocityOfABurst(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Microsecond)
	ids := make([]uuid.UUID, 4)
	for i := range ids {
		ids[i] = uuid.New()
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	burst := []Payment{
		{ID: ids[3], Amount: 1, At: now.Add(-time.Microsecond)},
		{ID: ids[0], Amount: 10, At: now},
		{ID: ids[1], Amount: 100, At: now},
		{ID: ids[2], Amount: 1000, At: now},
	}

	tests := []struct {
		name    string
		redis   string
		warm    bool
		checked []int
		order   []int
		counts  []int
		amounts []int64
	}{
		{"redis, in order", redisURL, false, nil, []int{0, 1, 2, 3}, []int{1, 2, 3, 4}, []int64{1, 11, 111, 1111}},
		{"redis, backwards", redisURL, false, nil, []int{3, 2, 1, 0}, []int{1, 2, 3, 4}, []int64{1000, 1100, 1110, 1111}},
		{"redis knows the user, backwards", redisURL, true, nil, []int{3, 2, 1, 0}, []int{2, 3, 4, 5}, []int64{6000, 6100, 6110, 6111}},
		{"redis, the last one is through already", redisURL, false, []int{3}, []int{0, 1}, []int{2, 3}, []int64{1001, 1011}},
		{"postgres, in order", noRedis, false, nil, []int{0, 1, 2, 3}, []int{1, 2, 3, 4}, []int64{1, 11, 111, 1111}},
		{"postgres, backwards", noRedis, false, nil, []int{3, 2, 1, 0}, []int{4, 3, 2, 1}, []int64{1111, 111, 11, 1}},
		{"postgres, the last one is through already", noRedis, false, []int{3}, []int{0, 1}, []int{2, 3}, []int64{1001, 1011}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := &fakeHistory{}
			v := newVelocity(t, tt.redis, h)
			user := uuid.New()
			if tt.warm {
				earlier := h.add(pay(5000, time.Minute))
				if _, err := v.Record(t.Context(), user, earlier); err != nil {
					t.Fatal(err)
				}
				h.check(earlier)
			}
			for _, p := range burst {
				h.add(p)
			}
			for _, i := range tt.checked {
				h.check(burst[i])
			}
			source := FromRedis
			if tt.redis == noRedis {
				source = FromPostgres
			}
			for i, n := range tt.order {
				r, err := v.Record(t.Context(), user, burst[n])
				wantRecent(t, r, err, tt.counts[i], tt.amounts[i], source)
			}
		})
	}
}
