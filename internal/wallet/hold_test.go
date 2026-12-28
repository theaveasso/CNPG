package wallet

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

func newHoldWallet(t *testing.T, store *Store, balance int64) (*Service, Account) {
	t.Helper()
	owner, id := newTestWallet(t, NewService(store), balance)
	acc, err := owner.Wallet(t.Context(), id)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	return owner, acc
}

func holdContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestPlaceHold(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	alice, w := newHoldWallet(t, store, 1000)
	id := uuid.New()

	hold, err := store.PlaceHold(holdContext(t), id, w, usd(300), 0)
	if err != nil {
		t.Fatalf("place hold: %v", err)
	}
	if hold.ID != id || hold.WalletID != w.ID || hold.Amount != 300 || hold.Currency != "USD" {
		t.Errorf("hold = %+v, want 300 USD from wallet %s with id %s", hold, w.ID, id)
	}
	if hold.Status != walletdb.HoldStatusHeld {
		t.Errorf("status = %s, want held", hold.Status)
	}
	wantBalance(t, alice, w.ID.String(), 700)
}

func TestPlaceHoldInsufficientFunds(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	alice, w := newHoldWallet(t, store, 1000)

	if _, err := store.PlaceHold(holdContext(t), uuid.New(), w, usd(1001), 0); !errors.Is(err, ErrInsufficientFunds) {
		t.Errorf("err = %v, want ErrInsufficientFunds", err)
	}
	wantBalance(t, alice, w.ID.String(), 1000)
}

func TestPlaceHoldSameID(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	alice, w := newHoldWallet(t, store, 1000)
	_, other := newHoldWallet(t, store, 1000)
	id := uuid.New()
	first, err := store.PlaceHold(holdContext(t), id, w, usd(300), 0)
	if err != nil {
		t.Fatalf("place hold: %v", err)
	}

	tests := []struct {
		name   string
		wallet Account
		amount Money
		want   error
	}{
		{"retry", w, usd(300), nil},
		{"another amount", w, usd(200), ErrHoldMismatch},
		{"another wallet", other, usd(300), ErrHoldMismatch},
		{"another currency", w, Money{Amount: 300, Currency: "KHR"}, ErrHoldMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hold, err := store.PlaceHold(holdContext(t), id, tt.wallet, tt.amount, 0)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if tt.want == nil && hold.HoldTxID != first.HoldTxID {
				t.Errorf("retry moved money again in transaction %s", hold.HoldTxID)
			}
		})
	}
	wantBalance(t, alice, w.ID.String(), 700)
}

func TestPlaceHoldSameIDConcurrent(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	alice, w := newHoldWallet(t, store, 1000)
	ctx, id := holdContext(t), uuid.New()

	for _, err := range inParallel(10, func(int) error {
		_, err := store.PlaceHold(ctx, id, w, usd(100), 0)
		return err
	}) {
		if err != nil {
			t.Errorf("place hold: %v", err)
		}
	}
	wantBalance(t, alice, w.ID.String(), 900)
}

func TestPlaceHoldConcurrentNeverOverdraws(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	alice, w := newHoldWallet(t, store, 1000)
	ctx := holdContext(t)

	succeeded := 0
	for _, err := range inParallel(20, func(int) error {
		_, err := store.PlaceHold(ctx, uuid.New(), w, usd(100), 0)
		return err
	}) {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrInsufficientFunds) {
			t.Errorf("err = %v, want ErrInsufficientFunds", err)
		}
	}
	if succeeded != 10 {
		t.Errorf("%d holds succeeded, want 10", succeeded)
	}
	wantBalance(t, alice, w.ID.String(), 0)
}

func TestSettleHold(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))

	tests := []struct {
		name      string
		capture   bool
		status    walletdb.HoldStatus
		wantAlice int64
		wantBob   int64
	}{
		{"capture", true, walletdb.HoldStatusCaptured, 700, 300},
		{"release", false, walletdb.HoldStatusReleased, 1000, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := holdContext(t)
			alice, from := newHoldWallet(t, store, 1000)
			bob, to := newHoldWallet(t, store, 0)
			_, carol := newHoldWallet(t, store, 0)
			id := uuid.New()
			if _, err := store.PlaceHold(ctx, id, from, usd(300), 0); err != nil {
				t.Fatalf("place hold: %v", err)
			}
			capture := func() (Hold, error) { return store.CaptureHold(ctx, id, to) }
			release := func() (Hold, error) { return store.ReleaseHold(ctx, id) }
			settle, opposite := capture, release
			if !tt.capture {
				settle, opposite = release, capture
			}

			for _, err := range inParallel(10, func(int) error {
				_, err := settle()
				return err
			}) {
				if err != nil {
					t.Errorf("settle: %v", err)
				}
			}
			hold, err := settle()
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if hold.Status != tt.status {
				t.Errorf("status = %s, want %s", hold.Status, tt.status)
			}
			if _, err := opposite(); !errors.Is(err, ErrHoldSettled) {
				t.Errorf("opposite: err = %v, want ErrHoldSettled", err)
			}
			if _, err := store.CaptureHold(ctx, id, carol); !errors.Is(err, ErrHoldSettled) {
				t.Errorf("capture to another wallet: err = %v, want ErrHoldSettled", err)
			}
			wantBalance(t, alice, from.ID.String(), tt.wantAlice)
			wantBalance(t, bob, to.ID.String(), tt.wantBob)

			events := 0
			if tt.capture {
				events = 1
			}
			if n := countEvents(t, store.pool, walletevents.TransferCompleted, from.ID.String()); n != events {
				t.Errorf("%d transfer events, want %d", n, events)
			}
		})
	}
}

func TestSettleHoldCaptureRacesRelease(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	ctx := holdContext(t)
	alice, from := newHoldWallet(t, store, 1000)
	bob, to := newHoldWallet(t, store, 0)
	id := uuid.New()
	if _, err := store.PlaceHold(ctx, id, from, usd(300), 0); err != nil {
		t.Fatalf("place hold: %v", err)
	}

	for _, err := range inParallel(20, func(i int) error {
		var err error
		if i%2 == 0 {
			_, err = store.CaptureHold(ctx, id, to)
		} else {
			_, err = store.ReleaseHold(ctx, id)
		}
		return err
	}) {
		if err != nil && !errors.Is(err, ErrHoldSettled) {
			t.Errorf("err = %v, want ErrHoldSettled", err)
		}
	}
	a, err := alice.Balance(ctx, from.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := bob.Balance(ctx, to.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	captured := a.Balance == 700 && b.Balance == 300
	released := a.Balance == 1000 && b.Balance == 0
	if !captured && !released {
		t.Errorf("alice = %d, bob = %d, want 700 and 300, or 1000 and 0", a.Balance, b.Balance)
	}
}

func TestSettleHoldNotFound(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	if _, err := store.ReleaseHold(holdContext(t), uuid.New()); !errors.Is(err, ErrHoldNotFound) {
		t.Errorf("err = %v, want ErrHoldNotFound", err)
	}
}

func TestRefundHold(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	store := NewStore(pool)
	ctx := holdContext(t)
	alice, from := newHoldWallet(t, store, 1000)
	bob, to := newHoldWallet(t, store, 5000)
	carol, other := newHoldWallet(t, store, 5000)
	paid, open := uuid.NewString(), uuid.NewString()
	for _, id := range []string{paid, open} {
		if _, err := alice.PlaceHold(ctx, id, from.ID.String(), usd(300), 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := alice.CaptureHold(ctx, paid, to.ID.String()); err != nil {
		t.Fatal(err)
	}
	refund := func(svc *Service, w Account, id, of string, amount int64) error {
		_, err := svc.PlaceRefundHold(ctx, id, w.ID.String(), usd(amount), 0, of)
		return err
	}

	first := uuid.NewString()
	steps := []struct {
		name   string
		svc    *Service
		wallet Account
		id     string
		of     string
		amount int64
		want   error
	}{
		{"part", bob, to, first, paid, 100, nil},
		{"retry", bob, to, first, paid, 100, nil},
		{"too much", bob, to, uuid.NewString(), paid, 201, ErrRefundTooBig},
		{"someone else's payment", carol, other, uuid.NewString(), paid, 100, ErrNotRefundable},
		{"not paid yet", bob, to, uuid.NewString(), open, 100, ErrNotRefundable},
		{"unknown", bob, to, uuid.NewString(), uuid.NewString(), 100, ErrNotRefundable},
	}
	for _, tt := range steps {
		if err := refund(tt.svc, tt.wallet, tt.id, tt.of, tt.amount); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
	if _, err := bob.ReleaseHold(ctx, first); err != nil {
		t.Fatal(err)
	}

	placed := 0
	for _, err := range inParallel(10, func(int) error { return refund(bob, to, uuid.NewString(), paid, 100) }) {
		switch {
		case err == nil:
			placed++
		case !errors.Is(err, ErrRefundTooBig):
			t.Errorf("err = %v, want ErrRefundTooBig", err)
		}
	}
	if placed != 3 {
		t.Errorf("%d refunds of 100 placed for a payment of 300, want 3", placed)
	}
	wantBalance(t, bob, to.ID.String(), 5000)
	checkBooks(t, pool)
}

func TestRefundOnStatements(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	store := NewStore(pool)
	ctx := holdContext(t)
	alice, from := newHoldWallet(t, store, 1000)
	bob, to := newHoldWallet(t, store, 0)
	paid, refund, returned := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := alice.PlaceHold(ctx, paid, from.ID.String(), usd(300), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.CaptureHold(ctx, paid, to.ID.String()); err != nil {
		t.Fatal(err)
	}
	for id, amount := range map[string]int64{refund: 120, returned: 30} {
		if _, err := bob.PlaceRefundHold(ctx, id, to.ID.String(), usd(amount), 0, paid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := bob.CaptureHold(ctx, refund, from.ID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.ReleaseHold(ctx, returned); err != nil {
		t.Fatal(err)
	}

	of := "refund of " + paid
	today := time.Now().UTC().Format(time.DateOnly)
	for _, tt := range []struct {
		svc    *Service
		wallet Account
		want   map[int64]string
	}{
		{bob, to, map[int64]string{300: "hold captured", -120: of, -30: of, 30: of + " released"}},
		{alice, from, map[int64]string{1000: "deposit", -300: "hold", 120: of}},
	} {
		lines := readStatement(t, tt.svc, tt.wallet.ID.String(), today, today)
		got := map[int64]string{}
		for _, l := range lines[1 : len(lines)-1] {
			got[l.Amount] = l.Description
		}
		if !maps.Equal(got, tt.want) {
			t.Errorf("statement has %v, want %v", got, tt.want)
		}
	}

	var refundOf string
	err := pool.QueryRow(ctx, `SELECT payload->'data'->>'refund_of' FROM outbox
		WHERE subject = $1 AND payload->'data'->'from'->>'id' = $2`, walletevents.TransferCompleted, to.ID).Scan(&refundOf)
	if err != nil || refundOf != paid {
		t.Errorf("the event is a refund of %q, %v; want %s", refundOf, err, paid)
	}
}
