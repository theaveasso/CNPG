package transfer

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const noRedis = "redis://127.0.0.1:1"

func screening(t *testing.T, svc *Service, id uuid.UUID) (decision string, findings []risk.Finding, signals risk.Signals) {
	t.Helper()
	r, err := svc.Review(t.Context(), id.String())
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	if len(r.Decisions) == 0 {
		t.Fatal("no decision was saved")
	}
	d := r.Decisions[0]
	if err := json.Unmarshal(d.Findings, &findings); err != nil {
		t.Fatalf("findings: %v", err)
	}
	if err := json.Unmarshal(d.Signals, &signals); err != nil {
		t.Fatalf("signals: %v", err)
	}
	return d.Decision, findings, signals
}

func TestDenied(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)

	tests := []struct {
		name   string
		redis  string
		source string
	}{
		{"counted in redis", redisURL, risk.FromRedis},
		{"redis is down, counted in postgres", noRedis, risk.FromPostgres},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newFakeWallet(1000)
			opts := testOptions(t)
			opts.Redis = newTestRedis(t, tt.redis)
			opts.Limits.MaxCount = 2
			svc := NewService(pool, w, newSigner(t), opts)
			owner, req := uuid.New(), newRequest(100)

			for i, want := range []Status{StatusCompleted, StatusCompleted, StatusFailed, StatusFailed} {
				tr, err := svc.Create(t.Context(), owner, fmt.Sprint("key-", i), req)
				if err != nil {
					t.Fatalf("create %d: %v", i, err)
				}
				if tr.Status != want {
					t.Fatalf("transfer %d is %s, want %s", i, tr.Status, want)
				}
				if want != StatusFailed {
					continue
				}
				decision, findings, signals := screening(t, svc, tr.ID)
				if tr.FailureCode != codeRiskDeclined || decision != string(risk.Deny) || w.holds[tr.ID.String()] != nil {
					t.Errorf("code = %q, decision = %s, hold = %v; want a deny before any hold", tr.FailureCode, decision, w.holds[tr.ID.String()])
				}
				if len(findings) != 1 || findings[0].Rule != "velocity_count" || findings[0].Numbers["count"] != 3 || findings[0].Numbers["limit"] != 2 {
					t.Errorf("findings = %+v, want 3 transfers of 2", findings)
				}
				if signals.Recent.Source != tt.source {
					t.Errorf("counted in %q, want %q", signals.Recent.Source, tt.source)
				}
			}
			w.want(t, 800, 200)

			u, err := svc.Usage(t.Context(), owner)
			if err != nil || u.Recent.Count != 2 || u.Recent.Amount != 200 {
				t.Errorf("usage = %+v, %v; want 2 transfers of 200, without the refused ones", u.Recent, err)
			}
		})
	}
}

func TestRetryIsScreenedOnce(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	w := newFakeWallet(1000)
	w.fault = fault{"place", true}
	svc := NewService(pool, w, newSigner(t), testOptions(t))
	owner, req := uuid.New(), newRequest(300)
	for range 3 {
		if _, err := svc.Create(t.Context(), owner, "key-1", req); status.Code(err) != codes.Unavailable {
			t.Fatalf("err = %v, want unavailable", err)
		}
	}
	w.want(t, 700, 0)

	w.fault = fault{}
	opts := testOptions(t)
	opts.Limits.MaxCount = 0
	strict := NewService(pool, w, newSigner(t), opts)
	tr, err := strict.Create(t.Context(), owner, "key-1", req)
	if err != nil || tr.Status != StatusCompleted {
		t.Fatalf("transfer is %s, %v; want completed, it already had money on hold", tr.Status, err)
	}
	w.want(t, 700, 300)

	r, err := svc.Review(t.Context(), tr.ID.String())
	if err != nil || len(r.Decisions) != 1 {
		t.Errorf("%d decisions, %v; want 1", len(r.Decisions), err)
	}
	p, _ := svc.payment(tr)
	recent, err := svc.velocity.Record(t.Context(), owner, p)
	if err != nil || recent.Count != 1 || recent.Amount != 300 {
		t.Errorf("velocity = %+v, %v; want one transfer of 300", recent, err)
	}
}

func TestVelocityLimitConcurrent(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	tests := []struct {
		name   string
		redis  string
		before int
		burst  int
		wantOK int
	}{
		{"redis, at the limit", redisURL, 0, 10, 10},
		{"redis, one over", redisURL, 0, 11, 10},
		{"redis, far over", redisURL, 0, 25, 10},
		{"redis knows the user", redisURL, 1, 15, 9},
		{"postgres, at the limit", noRedis, 0, 10, 10},
		{"postgres, one over", noRedis, 0, 11, 10},
		{"postgres, far over", noRedis, 0, 25, 10},
		{"postgres, after an earlier one", noRedis, 1, 15, 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newFakeWallet(10_000)
			opts := testOptions(t)
			opts.Redis = newTestRedis(t, tt.redis)
			opts.Limits.MaxCount = 10
			svc := NewService(pool, w, newSigner(t), opts)
			owner, req := uuid.New(), newRequest(100)
			for i := range tt.before {
				if _, err := svc.Create(t.Context(), owner, fmt.Sprint("before-", i), req); err != nil {
					t.Fatalf("create: %v", err)
				}
			}

			warm(t, pool)
			got := createAtOnce(t, svc, owner, tt.burst, req)
			if got[StatusCompleted] != tt.wantOK || got[StatusFailed] != tt.burst-tt.wantOK {
				t.Errorf("%d at once: %v, want %d completed and the rest failed", tt.burst, got, tt.wantOK)
			}
			paid := int64(100 * (tt.before + tt.wantOK))
			w.want(t, 10_000-paid, paid)
		})
	}
}

func TestAmountLimitConcurrent(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	for _, url := range []string{redisURL, noRedis} {
		w := newFakeWallet(1_000_000)
		opts := testOptions(t)
		opts.Redis = newTestRedis(t, url)
		svc := NewService(pool, w, newSigner(t), opts)
		owner, req := uuid.New(), newRequest(25_000)
		if _, err := svc.Create(t.Context(), owner, "first", req); err != nil {
			t.Fatalf("create: %v", err)
		}

		req.Amount = 70_000
		warm(t, pool)
		got := createAtOnce(t, svc, owner, 3, req)
		if got[StatusCompleted] != 2 || got[StatusInReview] != 1 {
			t.Errorf("%s: 250 dollars, then 3 times 700 at once: %v, want 2 completed and 1 in review", url, got)
		}
	}
}

func createAtOnce(t *testing.T, svc *Service, owner uuid.UUID, n int, req Request) map[Status]int {
	t.Helper()
	var mu sync.Mutex
	got := map[Status]int{}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			tr, err := svc.Create(context.WithoutCancel(t.Context()), owner, fmt.Sprint("key-", i), req)
			if err != nil {
				t.Errorf("create: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			got[tr.Status]++
		})
	}
	wg.Wait()
	return got
}

func TestTransfersOfOneUserTakeTurns(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	svc := NewService(pool, newFakeWallet(1000), newSigner(t), testOptions(t))
	owner := uuid.New()
	forget(t, pool, owner)
	params := func(owner uuid.UUID, key string) transferdb.CreateTransferParams {
		return transferdb.CreateTransferParams{
			ID: uuid.New(), OwnerID: owner, IdempotencyKey: key, FromWalletID: uuid.New(), ToWalletID: uuid.New(),
			Amount: 100, Currency: "USD", TraceContext: propagation.MapCarrier{},
		}
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := svc.q.WithTx(tx).CreateTransfer(t.Context(), params(owner, "first")); err != nil {
		t.Fatal(err)
	}

	other := uuid.New()
	forget(t, pool, other)
	if err := svc.q.CreateTransfer(t.Context(), params(other, "first")); err != nil {
		t.Fatalf("another user: %v", err)
	}
	second := make(chan error, 1)
	go func() { second <- svc.q.CreateTransfer(t.Context(), params(owner, "second")) }()
	select {
	case err := <-second:
		t.Fatalf("the second transfer didn't wait for the first: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	var committing time.Time
	if err := tx.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(&committing); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	tr, err := svc.q.GetTransferByKey(t.Context(), transferdb.GetTransferByKeyParams{OwnerID: owner, IdempotencyKey: "second"})
	if err != nil || tr.CreatedAt.Before(committing) {
		t.Errorf("the second was created at %s, %v; want after %s, when the first was saved", tr.CreatedAt, err, committing)
	}
}
