package wallet

import (
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WALLET_TEST_DATABASE_URL is not set")
	}
	pool, err := postgres.NewPool(t.Context(), dsn, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func usd(amount int64) Money {
	return Money{Amount: amount, Currency: "USD"}
}

func newTestWallet(t *testing.T, svc *Service, balance int64) (*Service, string) {
	t.Helper()
	user := uuid.New()
	owner := svc.As(user)
	acc, err := owner.CreateWallet(t.Context(), user.String(), "USD")
	if err != nil {
		t.Fatalf("create wallet: %v", err)
	}
	if balance > 0 {
		if _, err := owner.Deposit(t.Context(), acc.ID.String(), usd(balance)); err != nil {
			t.Fatalf("deposit: %v", err)
		}
	}
	return owner, acc.ID.String()
}

func wantBalance(t *testing.T, svc *Service, id string, want int64) {
	t.Helper()
	b, err := svc.Balance(t.Context(), id)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if b.Balance != want {
		t.Errorf("balance = %d, want %d", b.Balance, want)
	}
}

func wantInvalid(t *testing.T, err error, field string) {
	t.Helper()
	invalid, ok := errors.AsType[*apperr.ValidationError](err)
	if !ok || invalid.Fields[field] == "" {
		t.Errorf("err = %v, want a problem with %q", err, field)
	}
}

func countEvents(t *testing.T, pool *pgxpool.Pool, subject, walletID string) int {
	t.Helper()
	var n int
	err := pool.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE subject = $1 AND payload->>'aggregate_id' = $2`,
		subject, walletID).Scan(&n)
	if err != nil {
		t.Fatalf("count events: %v", err)
	}
	return n
}

func inParallel(n int, fn func(i int) error) []error {
	start := make(chan struct{})
	results := make(chan error, n)
	for i := range n {
		go func() {
			<-start
			results <- fn(i)
		}()
	}
	close(start)
	errs := make([]error, n)
	for i := range errs {
		errs[i] = <-results
	}
	return errs
}

func depositOnce(t *testing.T, keys *idempotency.Store, owner *Service, id string, fail error) error {
	key, err := idempotency.BuildKey("POST", "/deposits", id, "key-1", usd(500))
	if err != nil {
		return err
	}
	_, err = keys.Run(t.Context(), key, func(tx pgx.Tx) (idempotency.Response, error) {
		if _, err := owner.WithTx(tx).Deposit(t.Context(), id, usd(500)); err != nil {
			return idempotency.Response{}, err
		}
		if fail != nil {
			return idempotency.Response{}, fail
		}
		return idempotency.NewResponse(201, "ok")
	})
	return err
}

func TestCreateWallet(t *testing.T) {
	t.Parallel()
	svc := NewService(NewStore(newTestPool(t)))
	user := uuid.NewString()

	if _, err := svc.CreateWallet(t.Context(), user, "USD"); err != nil {
		t.Fatalf("create wallet: %v", err)
	}
	if _, err := svc.CreateWallet(t.Context(), user, "USD"); !errors.Is(err, apperr.ErrConflict) {
		t.Errorf("second USD wallet: err = %v, want ErrConflict", err)
	}
	if _, err := svc.CreateWallet(t.Context(), user, "KHR"); err != nil {
		t.Errorf("KHR wallet: %v", err)
	}
	_, err := svc.CreateWallet(t.Context(), user, "EUR")
	wantInvalid(t, err, "currency")
}

func TestWalletIsPrivate(t *testing.T) {
	t.Parallel()
	svc := NewService(NewStore(newTestPool(t)))
	alice, aliceID := newTestWallet(t, svc, 1000)
	bob, _ := newTestWallet(t, svc, 0)

	if _, err := bob.Balance(t.Context(), aliceID); !errors.Is(err, ErrWalletNotFound) {
		t.Errorf("balance: err = %v, want ErrWalletNotFound", err)
	}
	if _, err := bob.ListEntries(t.Context(), aliceID, "", 10); !errors.Is(err, ErrWalletNotFound) {
		t.Errorf("entries: err = %v, want ErrWalletNotFound", err)
	}
	_, err := bob.PlaceHold(t.Context(), uuid.NewString(), aliceID, usd(100), 0)
	wantInvalid(t, err, "wallet_id")
	wantBalance(t, alice, aliceID, 1000)
}

func TestDepositRetryPaysOnce(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	keys := idempotency.NewStore(pool, nil)
	owner, id := newTestWallet(t, NewService(NewStore(pool)), 0)

	errCrash := errors.New("crash after the deposit")
	if err := depositOnce(t, keys, owner, id, errCrash); !errors.Is(err, errCrash) {
		t.Fatalf("first try: err = %v, want errCrash", err)
	}
	wantBalance(t, owner, id, 0)
	if n := countEvents(t, pool, walletevents.DepositCompleted, id); n != 0 {
		t.Errorf("%d deposit events after a rollback, want 0", n)
	}

	for range 2 {
		if err := depositOnce(t, keys, owner, id, nil); err != nil {
			t.Fatalf("retry: %v", err)
		}
	}
	wantBalance(t, owner, id, 500)
	if n := countEvents(t, pool, walletevents.DepositCompleted, id); n != 1 {
		t.Errorf("%d deposit events, want 1", n)
	}
}

func TestDepositSameKeyConcurrent(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	keys := idempotency.NewStore(pool, nil)
	owner, id := newTestWallet(t, NewService(NewStore(pool)), 0)

	errs := inParallel(10, func(int) error { return depositOnce(t, keys, owner, id, nil) })
	for _, err := range errs {
		if err != nil && !errors.Is(err, idempotency.ErrInProgress) {
			t.Errorf("err = %v, want nil or ErrInProgress", err)
		}
	}
	wantBalance(t, owner, id, 500)
}

func TestListEntriesPages(t *testing.T) {
	t.Parallel()
	svc := NewService(NewStore(newTestPool(t)))
	owner, id := newTestWallet(t, svc, 0)
	for amount := range int64(5) {
		if _, err := owner.Deposit(t.Context(), id, usd(amount+1)); err != nil {
			t.Fatalf("deposit: %v", err)
		}
	}

	var got []int64
	cursor := ""
	for range 3 {
		page, err := owner.ListEntries(t.Context(), id, cursor, 2)
		if err != nil {
			t.Fatalf("list entries: %v", err)
		}
		for _, e := range page.Entries {
			got = append(got, e.Amount)
		}
		cursor = page.NextCursor
	}
	want := []int64{5, 4, 3, 2, 1}
	if len(got) != len(want) {
		t.Fatalf("amounts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("amounts = %v, want %v", got, want)
		}
	}
	if cursor != "" {
		t.Errorf("last page has a cursor %q, want none", cursor)
	}

	_, err := owner.ListEntries(t.Context(), id, "not a cursor", 2)
	wantInvalid(t, err, "cursor")
	_, err = owner.ListEntries(t.Context(), id, "", MaxPageSize+1)
	wantInvalid(t, err, "limit")
}
