package wallet

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
)

func expire(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	_, err := pool.Exec(t.Context(),
		`UPDATE holds SET created_at = created_at - interval '1 hour', expires_at = expires_at - interval '1 hour' WHERE id = $1`, id)
	if err != nil {
		t.Fatalf("expire hold: %v", err)
	}
}

func TestExpireHolds(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	store := NewStore(pool)

	tests := []struct {
		name    string
		ttl     int64
		expired bool
		status  HoldStatus
		balance int64
	}{
		{"no time limit", 0, false, HoldStatusHeld, 700},
		{"still valid", 300, false, HoldStatusHeld, 700},
		{"expired", 300, true, HoldStatusReleased, 1000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := holdContext(t)
			alice, w := newHoldWallet(t, store, 1000)
			id := uuid.New()
			if _, err := store.PlaceHold(ctx, id, w, usd(300), tt.ttl); err != nil {
				t.Fatalf("place hold: %v", err)
			}
			if tt.expired {
				expire(t, pool, id)
			}
			for _, err := range inParallel(3, func(int) error {
				_, err := store.expireBatch(ctx)
				return err
			}) {
				if err != nil {
					t.Fatalf("expire: %v", err)
				}
			}
			h, err := store.Hold(ctx, id)
			if err != nil {
				t.Fatalf("get hold: %v", err)
			}
			if h.Status != tt.status {
				t.Errorf("status = %s, want %s", h.Status, tt.status)
			}
			wantBalance(t, alice, w.ID.String(), tt.balance)
		})
	}
}

func TestCaptureExpiredHold(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	store := NewStore(pool)
	ctx := holdContext(t)
	alice, from := newHoldWallet(t, store, 1000)
	bob, to := newHoldWallet(t, store, 0)

	late, paid := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{late, paid} {
		if _, err := store.PlaceHold(ctx, id, from, usd(300), 300); err != nil {
			t.Fatalf("place hold: %v", err)
		}
	}
	if _, err := store.CaptureHold(ctx, paid, to); err != nil {
		t.Fatalf("capture in time: %v", err)
	}
	expire(t, pool, late)
	expire(t, pool, paid)

	if _, err := store.CaptureHold(ctx, late, to); !errors.Is(err, ErrHoldExpired) && !errors.Is(err, ErrHoldSettled) {
		t.Errorf("late capture: err = %v, want ErrHoldExpired or ErrHoldSettled", err)
	}
	if _, err := store.CaptureHold(ctx, paid, to); err != nil {
		t.Errorf("retry of a capture made in time: %v", err)
	}
	if _, err := store.expireBatch(ctx); err != nil {
		t.Fatalf("expire: %v", err)
	}
	wantBalance(t, alice, from.ID.String(), 700)
	wantBalance(t, bob, to.ID.String(), 300)
}

func TestPlaceHoldTTL(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	api := newHoldAPI(t, NewService(store))
	_, w := newHoldWallet(t, store, 1000)
	ctx := api.as(t, w)
	place := func(ctx context.Context, id string, ttl int64) (*walletv1.Hold, error) {
		resp, err := api.PlaceHold(ctx, &walletv1.PlaceHoldRequest{HoldId: id, WalletId: w.ID.String(), Amount: dollars(100), TtlSeconds: ttl})
		return resp.GetHold(), err
	}

	id := uuid.NewString()
	for range 2 {
		h, err := place(ctx, id, 300)
		if err != nil {
			t.Fatalf("place hold: %v", err)
		}
		if got := h.GetExpireTime().AsTime().Sub(h.GetCreateTime().AsTime()).Seconds(); got != 300 {
			t.Errorf("hold lasts %v seconds, want 300", got)
		}
	}
	if _, err := place(ctx, id, 600); err == nil {
		t.Error("same id with another ttl succeeded, want an error")
	}
	for _, ttl := range []int64{-1, MaxHoldTTLSeconds + 1} {
		if _, err := place(ctx, uuid.NewString(), ttl); err == nil {
			t.Errorf("ttl %d succeeded, want an error", ttl)
		}
	}
	h, err := place(ctx, uuid.NewString(), 0)
	if err != nil {
		t.Fatalf("no ttl: %v", err)
	}
	if h.GetExpireTime() != nil {
		t.Errorf("expire time = %v, want none", h.GetExpireTime())
	}
}
