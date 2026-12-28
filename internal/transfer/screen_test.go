package transfer

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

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
		{"redis is down, counted in postgres", "redis://127.0.0.1:1", risk.FromPostgres},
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
	for _, url := range []string{redisURL, "redis://127.0.0.1:1"} {
		w := newFakeWallet(10_000)
		opts := testOptions(t)
		opts.Redis = newTestRedis(t, url)
		opts.Limits.MaxCount = 3
		svc := NewService(pool, w, newSigner(t), opts)
		owner, req := uuid.New(), newRequest(100)

		warm(t, pool)
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				if _, err := svc.Create(context.WithoutCancel(t.Context()), owner, fmt.Sprint("key-", i), req); err != nil {
					t.Errorf("create: %v", err)
				}
			})
		}
		wg.Wait()
		if w.bob > 300 {
			t.Errorf("%d got through, want at most 300", w.bob)
		}
		if w.alice+w.bob != 10_000 {
			t.Errorf("alice = %d, bob = %d, some money is missing", w.alice, w.bob)
		}
	}
}
