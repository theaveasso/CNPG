package wallet

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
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
