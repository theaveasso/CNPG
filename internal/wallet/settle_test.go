package wallet

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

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
