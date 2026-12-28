package transfer

import (
	"context"
	"crypto/ed25519"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/money"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/redis"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var errDown = status.Error(codes.Unavailable, "wallet is down")

type fault struct {
	call  string
	after bool
}

type fakeHold struct {
	from     string
	amount   int64
	status   string
	refundOf string
}

type fakeWallet struct {
	mu         sync.Mutex
	alice      int64
	bob        int64
	bobClosed  bool
	noReceiver bool
	holds      map[string]*fakeHold
	fault      fault

	bobID     uuid.UUID
	bobWallet string
	bobSince  time.Time
}

func newFakeWallet(balance int64) *fakeWallet {
	return &fakeWallet{alice: balance, holds: map[string]*fakeHold{}, bobID: uuid.New(), bobSince: time.Now().AddDate(-1, 0, 0)}
}

func (w *fakeWallet) balance(wallet string) *int64 {
	if wallet == w.bobWallet {
		return &w.bob
	}
	return &w.alice
}

func (w *fakeWallet) DescribeWallet(_ context.Context, req *walletv1.DescribeWalletRequest, _ ...grpc.CallOption) (*walletv1.DescribeWalletResponse, error) {
	resp := &walletv1.DescribeWalletResponse{Wallet: &walletv1.Wallet{
		Id: req.GetWalletId(), OwnerId: w.bobID.String(), Currency: "USD", CreateTime: timestamppb.New(w.bobSince),
	}}
	return resp, w.do("describe", func() error {
		if w.noReceiver {
			return status.Error(codes.InvalidArgument, "no such wallet")
		}
		return nil
	})
}

func (w *fakeWallet) do(call string, work func() error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	broken := w.fault.call == call
	if broken && !w.fault.after {
		return errDown
	}
	err := work()
	if broken {
		return errDown
	}
	return err
}

func (w *fakeWallet) PlaceHold(_ context.Context, req *walletv1.PlaceHoldRequest, _ ...grpc.CallOption) (*walletv1.PlaceHoldResponse, error) {
	return &walletv1.PlaceHoldResponse{}, w.do("place", func() error {
		if w.holds[req.GetHoldId()] != nil {
			return nil
		}
		amount := req.GetAmount().GetAmountMinor()
		balance := w.balance(req.GetWalletId())
		if *balance < amount {
			return grpcx.ToStatus(apperr.NewRule("insufficient_funds", "insufficient funds")).Err()
		}
		*balance -= amount
		w.holds[req.GetHoldId()] = &fakeHold{from: req.GetWalletId(), amount: amount, status: "held", refundOf: req.GetRefundOfHoldId()}
		return nil
	})
}

func (w *fakeWallet) CaptureHold(_ context.Context, req *walletv1.CaptureHoldRequest, _ ...grpc.CallOption) (*walletv1.CaptureHoldResponse, error) {
	return &walletv1.CaptureHoldResponse{}, w.do("capture", func() error {
		if w.bobClosed {
			return status.Error(codes.InvalidArgument, "no such wallet")
		}
		if w.bobWallet == "" {
			w.bobWallet = req.GetToWalletId()
		}
		return w.settle(req.GetHoldId(), "captured", req.GetToWalletId())
	})
}

func (w *fakeWallet) ReleaseHold(_ context.Context, req *walletv1.ReleaseHoldRequest, _ ...grpc.CallOption) (*walletv1.ReleaseHoldResponse, error) {
	return &walletv1.ReleaseHoldResponse{}, w.do("release", func() error {
		return w.settle(req.GetHoldId(), "released", "")
	})
}

func (w *fakeWallet) settle(id, status, wallet string) error {
	h := w.holds[id]
	switch {
	case h == nil:
		return grpcx.ToStatus(apperr.ErrNotFound).Err()
	case h.status == status:
		return nil
	case h.status != "held":
		return grpcx.ToStatus(apperr.ErrConflict).Err()
	}
	if wallet == "" {
		wallet = h.from
	}
	h.status = status
	*w.balance(wallet) += h.amount
	return nil
}

func (w *fakeWallet) want(t *testing.T, alice, bob int64) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.alice != alice || w.bob != bob {
		t.Errorf("alice = %d, bob = %d, want %d and %d", w.alice, w.bob, alice, bob)
	}
}

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), postgresURL, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// warm opens every connection first, so concurrent work really overlaps in the database.
func warm(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	conns := make([]*pgxpool.Conn, pool.Config().MaxConns)
	for i := range conns {
		var err error
		if conns[i], err = pool.Acquire(t.Context()); err != nil {
			t.Fatalf("warm up: %v", err)
		}
	}
	for _, c := range conns {
		c.Release()
	}
}

func newSigner(t *testing.T) *authn.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return authn.NewSigner(key, time.Minute)
}

func testOptions(t *testing.T) Options {
	t.Helper()
	return Options{
		Redis:         newTestRedis(t, redisURL),
		Limits:        risk.DefaultLimits(),
		Rates:         risk.DefaultRates(),
		ReviewTimeout: time.Hour,
	}
}

func newTestRedis(t *testing.T, url string) *goredis.Client {
	t.Helper()
	rdb, err := redis.NewClient(url)
	if err != nil {
		t.Fatalf("redis: %v", err)
	}
	t.Cleanup(func() { rdb.Close() })
	return rdb
}

func newRequest(amount int64) Request {
	return Request{From: uuid.NewString(), To: uuid.NewString(), Amount: amount, Currency: "USD"}
}

func TestCreate(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)

	tests := []struct {
		name      string
		amount    int64
		bobClosed bool
		status    Status
		reason    string
		alice     int64
		bob       int64
	}{
		{"completed", 300, false, StatusCompleted, "", 700, 300},
		{"not enough money", 1001, false, StatusFailed, "insufficient_funds", 1000, 0},
		{"capture refused", 300, true, StatusFailed, "invalid_wallet", 1000, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newFakeWallet(1000)
			w.bobClosed = tt.bobClosed
			svc := NewService(pool, w, newSigner(t), testOptions(t))
			owner, req := uuid.New(), newRequest(tt.amount)

			for range 2 {
				tr, err := svc.Create(t.Context(), owner, "key-1", req)
				if err != nil {
					t.Fatalf("create: %v", err)
				}
				if tr.Status != tt.status || tr.FailureCode != tt.reason {
					t.Errorf("transfer is %s (%q), want %s (%q)", tr.Status, tr.FailureCode, tt.status, tt.reason)
				}
				w.want(t, tt.alice, tt.bob)

				completed, failed := 1, 0
				if tt.status == StatusFailed {
					completed, failed = 0, 1
				}
				if n := countEvents(t, pool, transferevents.TransferCompleted, tr.ID); n != completed {
					t.Errorf("%d completed events, want %d", n, completed)
				}
				if n := countEvents(t, pool, transferevents.TransferFailed, tr.ID); n != failed {
					t.Errorf("%d failed events, want %d", n, failed)
				}
			}
		})
	}
}

func TestCreateResumesAfterFault(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)

	tests := []struct {
		name      string
		fault     fault
		bobClosed bool
		status    Status
		alice     int64
		bob       int64
	}{
		{"hold never arrives", fault{"place", false}, false, StatusCompleted, 700, 300},
		{"hold answer is lost", fault{"place", true}, false, StatusCompleted, 700, 300},
		{"capture never arrives", fault{"capture", false}, false, StatusCompleted, 700, 300},
		{"capture answer is lost", fault{"capture", true}, false, StatusCompleted, 700, 300},
		{"receiver is not found out", fault{"describe", false}, false, StatusCompleted, 700, 300},
		{"release never arrives", fault{"release", false}, true, StatusFailed, 1000, 0},
		{"release answer is lost", fault{"release", true}, true, StatusFailed, 1000, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newFakeWallet(1000)
			w.fault, w.bobClosed = tt.fault, tt.bobClosed
			svc := NewService(pool, w, newSigner(t), testOptions(t))
			owner, req := uuid.New(), newRequest(300)

			if _, err := svc.Create(t.Context(), owner, "key-1", req); status.Code(err) != codes.Unavailable {
				t.Fatalf("err = %v, want unavailable", err)
			}
			w.fault = fault{}
			tr, err := svc.Create(t.Context(), owner, "key-1", req)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if tr.Status != tt.status {
				t.Errorf("status = %s, want %s", tr.Status, tt.status)
			}
			w.want(t, tt.alice, tt.bob)
		})
	}
}

func TestCreateSameKeyConcurrent(t *testing.T) {
	t.Parallel()
	w := newFakeWallet(1000)
	svc := NewService(newTestPool(t), w, newSigner(t), testOptions(t))
	owner, req := uuid.New(), newRequest(300)

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := svc.Create(t.Context(), owner, "key-1", req); err != nil && !errors.Is(err, idempotency.ErrInProgress) {
				t.Errorf("create: %v", err)
			}
		})
	}
	wg.Wait()
	w.want(t, 700, 300)
}

func TestCreateKeys(t *testing.T) {
	t.Parallel()
	w := newFakeWallet(1000)
	svc := NewService(newTestPool(t), w, newSigner(t), testOptions(t))
	owner, req := uuid.New(), newRequest(300)
	if _, err := svc.Create(t.Context(), owner, "key-1", req); err != nil {
		t.Fatalf("create: %v", err)
	}

	bigger := req
	bigger.Amount = 400
	if _, err := svc.Create(t.Context(), owner, "key-1", bigger); !errors.Is(err, idempotency.ErrKeyReused) {
		t.Errorf("same key, another amount: err = %v, want ErrKeyReused", err)
	}
	if _, err := svc.Create(t.Context(), owner, "", req); !errors.Is(err, idempotency.ErrKeyRequired) {
		t.Errorf("no key: err = %v, want ErrKeyRequired", err)
	}
	w.want(t, 700, 300)

	if _, err := svc.Create(t.Context(), uuid.New(), "key-1", req); err != nil {
		t.Errorf("another user, same key: %v", err)
	}
	w.want(t, 400, 600)
}

func TestCreateInvalid(t *testing.T) {
	t.Parallel()
	svc := NewService(newTestPool(t), newFakeWallet(1000), newSigner(t), testOptions(t))
	from, to := uuid.NewString(), uuid.NewString()

	tests := []struct {
		name  string
		req   Request
		field string
	}{
		{"from is not a uuid", Request{"alice", to, 100, "USD"}, "from"},
		{"to is not a uuid", Request{from, "bob", 100, "USD"}, "to"},
		{"same wallet", Request{from, from, 100, "USD"}, "to"},
		{"zero", Request{from, to, 0, "USD"}, "amount"},
		{"negative", Request{from, to, -100, "USD"}, "amount"},
		{"over the limit", Request{from, to, money.MaxAmount("USD") + 1, "USD"}, "amount"},
		{"over the riel limit", Request{from, to, money.MaxAmount("KHR") + 1, "KHR"}, "amount"},
		{"bad currency", Request{from, to, 100, "usd"}, "currency"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.Create(t.Context(), uuid.New(), "key-1", tt.req)
			invalid, ok := errors.AsType[*apperr.ValidationError](err)
			if !ok || invalid.Fields[tt.field] == "" {
				t.Errorf("err = %v, want a problem with %q", err, tt.field)
			}
		})
	}
}
