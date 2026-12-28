package notification

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/auth/authevents"
	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

type fakeMailer struct {
	mu   sync.Mutex
	err  error
	sent []Email
}

func (m *fakeMailer) Send(_ context.Context, e Email) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.sent = append(m.sent, e)
	return nil
}

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("NOTIFICATION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("NOTIFICATION_TEST_DATABASE_URL is not set")
	}
	pool, err := postgres.NewPool(t.Context(), dsn, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func newEvent(t *testing.T, kind string, data any) events.Event {
	t.Helper()
	e, err := events.New(kind, uuid.New(), data)
	if err != nil {
		t.Fatalf("new event: %v", err)
	}
	return e
}

func handle(t *testing.T, svc *Service, e events.Event) {
	t.Helper()
	if err := svc.Handle(t.Context(), e); err != nil {
		t.Fatalf("handle %s: %v", e.Type, err)
	}
}

type person struct {
	id     uuid.UUID
	wallet uuid.UUID
	email  string
}

func newPerson(name string) person {
	id := uuid.New()
	return person{id: id, wallet: uuid.New(), email: fmt.Sprintf("%s-%s@example.com", name, id)}
}

func (p person) registered(t *testing.T) events.Event {
	return newEvent(t, authevents.UserRegistered, authevents.User{ID: p.id, Email: p.email})
}

func (p person) opened(t *testing.T) events.Event {
	return newEvent(t, walletevents.WalletCreated, walletevents.Wallet{ID: p.wallet, OwnerID: p.id, Currency: "USD"})
}

func transferEvent(t *testing.T, from, to person) events.Event {
	return newEvent(t, transferevents.TransferCompleted, transferevents.Transfer{
		ID: uuid.New(), OwnerID: from.id, FromWalletID: from.wallet, ToWalletID: to.wallet, Amount: 300, Currency: "USD",
	})
}

func wantSubjects(t *testing.T, pool *pgxpool.Pool, p person, want ...string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT subject FROM emails WHERE recipient = $1 ORDER BY id`, p.email)
	if err != nil {
		t.Fatalf("list emails: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, s)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s has emails %q, want %q", p.email, got, want)
	}
}

func TestHandle(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	svc := NewService(pool, &fakeMailer{})
	alice, bob := newPerson("alice"), newPerson("bob")
	for _, p := range []person{alice, bob} {
		handle(t, svc, p.registered(t))
		handle(t, svc, p.opened(t))
	}
	deposit := newEvent(t, walletevents.DepositCompleted, walletevents.Deposit{
		TransactionID: uuid.New(), Wallet: walletevents.Wallet{ID: alice.wallet, OwnerID: alice.id, Currency: "USD"}, Amount: 1000,
	})
	transfer := transferEvent(t, alice, bob)

	var wg sync.WaitGroup
	for range 5 {
		for _, e := range []events.Event{deposit, transfer} {
			wg.Go(func() {
				if err := svc.Handle(t.Context(), e); err != nil {
					t.Errorf("handle %s: %v", e.Type, err)
				}
			})
		}
	}
	wg.Wait()
	handle(t, svc, newEvent(t, "wallet.something.else.v1", nil))

	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM emails WHERE recipient = $1`, alice.email).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("alice has %d emails, want 2", n)
	}
	wantSubjects(t, pool, bob, "You received $3.00")
}

func TestHandleBeforeAddressBookIsReady(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	svc := NewService(pool, &fakeMailer{})
	alice, bob := newPerson("alice"), newPerson("bob")
	handle(t, svc, alice.registered(t))
	transfer := transferEvent(t, alice, bob)

	for _, late := range []events.Event{bob.opened(t), bob.registered(t)} {
		if err := svc.Handle(t.Context(), transfer); !errors.Is(err, ErrUnknown) {
			t.Fatalf("err = %v, want ErrUnknown", err)
		}
		wantSubjects(t, pool, alice, "You sent $3.00")
		handle(t, svc, late)
	}
	handle(t, svc, transfer)
	wantSubjects(t, pool, alice, "You sent $3.00")
	wantSubjects(t, pool, bob, "You received $3.00")
}

func TestHandleSkips(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	svc := NewService(pool, &fakeMailer{})
	alice, bob := newPerson("alice"), newPerson("bob")

	registered := alice.registered(t)
	registered.OccurredAt = time.Now().Add(-90 * 24 * time.Hour)
	handle(t, svc, registered)
	old := transferEvent(t, alice, bob)
	old.OccurredAt = time.Now().Add(-25 * time.Hour)
	handle(t, svc, old)
	wantSubjects(t, pool, alice)

	broken := transferEvent(t, alice, bob)
	broken.Data = []byte(`"hello"`)
	if err := svc.Handle(t.Context(), broken); !errors.Is(err, ErrBadEvent) {
		t.Errorf("err = %v, want ErrBadEvent", err)
	}
	handle(t, svc, smallDeposit(t, alice))
	wantSubjects(t, pool, alice, "You added $1.00")
}

func smallDeposit(t *testing.T, p person) events.Event {
	return newEvent(t, walletevents.DepositCompleted, walletevents.Deposit{
		TransactionID: uuid.New(), Wallet: walletevents.Wallet{ID: p.wallet, OwnerID: p.id, Currency: "USD"}, Amount: 100,
	})
}

func TestMoney(t *testing.T) {
	t.Parallel()
	tests := []struct {
		amount   int64
		currency string
		want     string
	}{
		{5, "USD", "$0.05"},
		{123456, "USD", "$1234.56"},
		{400000, "KHR", "4000.00 KHR"},
	}
	for _, tt := range tests {
		if got := money(tt.amount, tt.currency); got != tt.want {
			t.Errorf("money(%d, %s) = %q, want %q", tt.amount, tt.currency, got, tt.want)
		}
	}
}
