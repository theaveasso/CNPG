package transfer

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("exec: %v", err)
	}
}

// forget keeps an abandoned transfer away from the other tests that recover some.
func forget(t *testing.T, pool *pgxpool.Pool, owner uuid.UUID) {
	t.Helper()
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM risk_decisions WHERE transfer_id IN (SELECT id FROM transfers WHERE owner_id = $1)`, owner)
		pool.Exec(context.Background(), `DELETE FROM transfers WHERE owner_id = $1`, owner)
	})
}

func getTransfer(t *testing.T, svc *Service, owner uuid.UUID) Transfer {
	t.Helper()
	tr, err := svc.q.GetTransferByKey(t.Context(), transferdb.GetTransferByKeyParams{OwnerID: owner, IdempotencyKey: "key-1"})
	if err != nil {
		t.Fatalf("get transfer: %v", err)
	}
	return tr
}

func countEvents(t *testing.T, pool *pgxpool.Pool, subject string, id uuid.UUID) int {
	t.Helper()
	var n int
	err := pool.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE subject = $1 AND payload->>'aggregate_id' = $2`,
		subject, id.String()).Scan(&n)
	if err != nil {
		t.Fatalf("count events: %v", err)
	}
	return n
}

func TestRecover(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)

	const abandoned, recent, leased = "now() - interval '1 hour'", "now()", "now() + interval '1 minute'"
	tests := []struct {
		name      string
		fault     fault
		bobClosed bool
		lockedAt  string
		status    Status
		alice     int64
		bob       int64
		events    int
	}{
		{"hold never arrives", fault{"place", false}, false, abandoned, StatusCompleted, 700, 300, 1},
		{"hold answer is lost", fault{"place", true}, false, abandoned, StatusCompleted, 700, 300, 1},
		{"capture never arrives", fault{"capture", false}, false, abandoned, StatusCompleted, 700, 300, 1},
		{"capture answer is lost", fault{"capture", true}, false, abandoned, StatusCompleted, 700, 300, 1},
		{"release answer is lost", fault{"release", true}, true, abandoned, StatusFailed, 1000, 0, 0},
		{"too recent", fault{"capture", false}, false, recent, StatusHeld, 700, 0, 0},
		{"someone is working on it", fault{"capture", false}, false, leased, StatusHeld, 700, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newFakeWallet(1000)
			w.fault, w.bobClosed = tt.fault, tt.bobClosed
			svc := NewService(pool, w, newSigner(t), testOptions(t))
			owner := uuid.New()
			forget(t, pool, owner)
			if _, err := svc.Create(t.Context(), owner, "key-1", newRequest(300)); status.Code(err) != codes.Unavailable {
				t.Fatalf("err = %v, want unavailable", err)
			}
			w.fault = fault{}
			exec(t, pool, `UPDATE transfers SET locked_until = `+tt.lockedAt+` WHERE owner_id = $1`, owner)

			for range 2 {
				if err := svc.recoverBatch(t.Context()); err != nil {
					t.Fatalf("recover: %v", err)
				}
			}
			tr := getTransfer(t, svc, owner)
			if tr.Status != tt.status {
				t.Errorf("status = %s, want %s", tr.Status, tt.status)
			}
			w.want(t, tt.alice, tt.bob)
			if n := countEvents(t, pool, transferevents.TransferCompleted, tr.ID); n != tt.events {
				t.Errorf("%d completed events, want %d", n, tt.events)
			}
		})
	}
}

func TestRecoverHoldFromBeforeRiskChecks(t *testing.T) {
	pool := newTestPool(t)
	tests := []struct {
		name       string
		noReceiver bool
		maxCount   int
		release    string
		status     Status
		code       string
		alice      int64
		bob        int64
	}{
		{"allowed", false, 2, "", StatusCompleted, "", 600, 400},
		{"declined", false, 1, "", StatusFailed, codeRiskDeclined, 900, 100},
		{"unknown receiver", true, 2, "", StatusFailed, "invalid_wallet", 900, 100},
		{"declined, and the release fails once", false, 1, "release", StatusFailed, codeRiskDeclined, 900, 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newFakeWallet(1000)
			opts := testOptions(t)
			opts.Limits.MaxCount = tt.maxCount
			svc := NewService(pool, w, newSigner(t), opts)
			owner, req := uuid.New(), newRequest(100)
			forget(t, pool, owner)
			if _, err := svc.Create(t.Context(), owner, "first", req); err != nil {
				t.Fatalf("create: %v", err)
			}

			id := uuid.New()
			err := svc.q.CreateTransfer(t.Context(), transferdb.CreateTransferParams{
				ID: id, OwnerID: owner, IdempotencyKey: "key-1", Amount: 300, Currency: "USD", TraceContext: propagation.MapCarrier{},
				FromWalletID: uuid.MustParse(req.From), ToWalletID: uuid.MustParse(req.To),
			})
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			if err := svc.hold(t.Context(), getTransfer(t, svc, owner)); err != nil {
				t.Fatalf("hold: %v", err)
			}
			w.want(t, 600, 100)
			w.noReceiver = tt.noReceiver
			for _, call := range []string{tt.release, ""} {
				w.fault = fault{call, false}
				exec(t, pool, `UPDATE transfers SET locked_until = now() - interval '1 hour' WHERE id = $1`, id)
				if err := svc.recoverBatch(t.Context()); err != nil {
					t.Fatalf("recover: %v", err)
				}
			}
			if tr := getTransfer(t, svc, owner); tr.Status != tt.status || tr.FailureCode != tt.code {
				t.Errorf("transfer is %s %q, want %s %q", tr.Status, tr.FailureCode, tt.status, tt.code)
			}
			w.want(t, tt.alice, tt.bob)
		})
	}
}

func TestRecoverManyAtOnce(t *testing.T) {
	pool := newTestPool(t)
	const transfers = 2*recoverBatch + 5
	w := newFakeWallet(1000)
	w.fault = fault{"place", false}
	svc := NewService(pool, w, newSigner(t), testOptions(t))
	req := newRequest(1)
	for range transfers {
		owner := uuid.New()
		forget(t, pool, owner)
		if _, err := svc.Create(t.Context(), owner, "key-1", req); status.Code(err) != codes.Unavailable {
			t.Fatalf("err = %v, want unavailable", err)
		}
		exec(t, pool, `UPDATE transfers SET locked_until = now() - interval '1 hour' WHERE owner_id = $1`, owner)
	}
	if err := svc.recoverBatch(t.Context()); err != nil {
		t.Fatalf("still down: %v", err)
	}
	exec(t, pool, `UPDATE transfers SET locked_until = now() - interval '1 hour' WHERE status = 'pending'`)

	w.fault = fault{}
	if err := svc.recoverBatch(t.Context()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	w.want(t, 1000-transfers, transfers)
}

func TestRecoverContinuesTrace(t *testing.T) {
	pool := newTestPool(t)
	if _, err := telemetry.Setup(t.Context(), telemetry.Options{}); err != nil {
		t.Fatalf("telemetry: %v", err)
	}
	request := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID(uuid.New()), SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled})
	w := newFakeWallet(1000)
	w.fault = fault{"capture", false}
	svc := NewService(pool, w, newSigner(t), testOptions(t))
	owner := uuid.New()
	forget(t, pool, owner)
	if _, err := svc.Create(trace.ContextWithSpanContext(t.Context(), request), owner, "key-1", newRequest(300)); err == nil {
		t.Fatal("create succeeded, want an error")
	}
	w.fault = fault{}
	exec(t, pool, `UPDATE transfers SET locked_until = now() - interval '1 hour' WHERE owner_id = $1`, owner)
	if err := svc.recoverBatch(t.Context()); err != nil {
		t.Fatalf("recover: %v", err)
	}

	var saved propagation.MapCarrier
	err := pool.QueryRow(t.Context(), `SELECT trace_context FROM outbox WHERE payload->>'aggregate_id' = $1`,
		getTransfer(t, svc, owner).ID.String()).Scan(&saved)
	if err != nil {
		t.Fatalf("read event: %v", err)
	}
	ctx := telemetry.Extract(t.Context(), saved)
	if got := trace.SpanContextFromContext(ctx).TraceID(); got != request.TraceID() {
		t.Errorf("event's trace ID = %s, want %s", got, request.TraceID())
	}
}
