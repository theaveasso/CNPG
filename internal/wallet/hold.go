package wallet

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

var (
	ErrInsufficientFunds = apperr.NewRule("insufficient_funds", "insufficient funds")
	ErrHoldNotFound      = fmt.Errorf("hold not found: %w", apperr.ErrNotFound)
	ErrHoldSettled       = fmt.Errorf("hold already settled another way: %w", apperr.ErrConflict)
	ErrHoldExpired       = apperr.NewRule("hold_expired", "this hold has expired")
	ErrHoldMismatch      = fmt.Errorf("hold id already used for something else: %w", apperr.ErrConflict)
	ErrNotRefundable     = apperr.NewRule("not_refundable", "only money this wallet received can be refunded")
	ErrRefundTooBig      = apperr.NewRule("refund_too_big", "refunds can't add up to more than the transfer")
)

const (
	HoldsAccount      = "holds"
	MaxHoldTTLSeconds = 30 * 24 * 60 * 60

	HoldStatusHeld     = walletdb.HoldStatusHeld
	HoldStatusCaptured = walletdb.HoldStatusCaptured
	HoldStatusReleased = walletdb.HoldStatusReleased
)

type (
	Hold       = walletdb.Hold
	HoldStatus = walletdb.HoldStatus
)

func (s *Store) PlaceHold(ctx context.Context, id uuid.UUID, w Account, money Money, ttlSeconds int64) (Hold, error) {
	return s.placeHold(ctx, id, w, money, ttlSeconds, nil)
}

// PlaceRefundHold holds money that w received through the captured hold refundOf, to give it back.
func (s *Store) PlaceRefundHold(ctx context.Context, id uuid.UUID, w Account, money Money, ttlSeconds int64, refundOf uuid.UUID) (Hold, error) {
	return s.placeHold(ctx, id, w, money, ttlSeconds, &refundOf)
}

func (s *Store) placeHold(ctx context.Context, id uuid.UUID, w Account, money Money, ttlSeconds int64, refundOf *uuid.UUID) (Hold, error) {
	var hold Hold
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		if _, err := q.LockAccount(ctx, w.ID); err != nil {
			return fmt.Errorf("lock account %s: %w", w.ID, err)
		}

		exists, err := q.GetHoldByID(ctx, id)
		if err == nil {
			hold, err = sameHold(exists, w, money, ttlSeconds)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("get hold %s: %w", id, err)
		}
		if refundOf != nil {
			if err := checkRefund(ctx, q, *refundOf, w, money); err != nil {
				return err
			}
		}

		b, err := q.GetAccountBalance(ctx, w.ID)
		if err != nil {
			return fmt.Errorf("get account balance %s: %w", w.ID, err)
		}
		if b.Balance < money.Amount {
			return fmt.Errorf("wallet %s: %w", w.ID, ErrInsufficientFunds)
		}

		holds, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{Name: HoldsAccount, Currency: money.Currency})
		if err != nil {
			return fmt.Errorf("get system account %s: %w", money.Currency, err)
		}

		posted, err := insertTransaction(ctx, q, NewTransaction{
			Description: describeHold("hold", refundOf),
			Postings: []Posting{
				{AccountID: w.ID, Direction: Debit, Amount: money.Amount, Currency: money.Currency},
				{AccountID: holds.ID, Direction: Credit, Amount: money.Amount, Currency: money.Currency},
			},
		})
		if err != nil {
			return err
		}

		hold, err = q.CreateHold(ctx, walletdb.CreateHoldParams{
			ID:         id,
			WalletID:   w.ID,
			Amount:     money.Amount,
			Currency:   money.Currency,
			HoldTxID:   posted.ID,
			RefundOf:   refundOf,
			TtlSeconds: ttlSeconds,
		})
		return err
	})
	if isUniqueViolation(err) {
		return Hold{}, ErrHoldMismatch
	}
	if err != nil {
		return Hold{}, fmt.Errorf("place hold: %w", err)
	}
	return hold, nil
}

func (s *Store) Hold(ctx context.Context, id uuid.UUID) (Hold, error) {
	h, err := s.q.GetHoldByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Hold{}, ErrHoldNotFound
	}
	if err != nil {
		return Hold{}, fmt.Errorf("hold %s: %w", id, err)
	}
	return h, err
}

func (s *Store) CaptureHold(ctx context.Context, id uuid.UUID, to Account) (Hold, error) {
	return s.settleHold(ctx, id, HoldStatusCaptured, &to.ID)
}

func (s *Store) ReleaseHold(ctx context.Context, id uuid.UUID) (Hold, error) {
	return s.settleHold(ctx, id, HoldStatusReleased, nil)
}

func (s *Store) settleHold(ctx context.Context, id uuid.UUID, status HoldStatus, to *uuid.UUID) (Hold, error) {
	var settled Hold
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		locked, err := q.LockHold(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrHoldNotFound
		}
		if err != nil {
			return fmt.Errorf("lock hold %s, %w", id, err)
		}

		hold := locked.Hold
		dst := hold.WalletID
		if to != nil {
			dst = *to
		}
		if hold.Status != HoldStatusHeld {
			if hold.Status != status || *hold.SettledTo != dst {
				return ErrHoldSettled
			}
			settled = hold
			return nil
		}

		if status == HoldStatusCaptured && locked.Expired {
			return ErrHoldExpired
		}

		holds, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{Name: HoldsAccount, Currency: hold.Currency})
		if err != nil {
			return fmt.Errorf("get system account %s: %w", hold.Currency, err)
		}

		posted, err := insertTransaction(ctx, q, NewTransaction{
			Description: describeHold("hold "+string(status), hold.RefundOf),
			Postings: []Posting{
				{AccountID: holds.ID, Direction: Debit, Amount: hold.Amount, Currency: hold.Currency},
				{AccountID: dst, Direction: Credit, Amount: hold.Amount, Currency: hold.Currency},
			},
		})
		if err != nil {
			return err
		}

		settled, err = q.SettleHold(ctx, walletdb.SettleHoldParams{
			ID:         id,
			Status:     status,
			SettledTo:  &dst,
			SettleTxID: &posted.ID,
		})
		if err != nil {
			return fmt.Errorf("settle hold %s: %w", id, err)
		}
		if status != HoldStatusCaptured {
			return nil
		}
		return enqueueTransfer(ctx, q, settled)
	})
	if err != nil {
		return Hold{}, fmt.Errorf("settleHold %w", err)
	}
	return settled, nil
}

// checkRefund needs w to be locked. Every refund of one payment leaves the wallet that got it,
// so two of them can't both take the last of it.
func checkRefund(ctx context.Context, q *walletdb.Queries, original uuid.UUID, w Account, money Money) error {
	paid, err := q.GetHoldByID(ctx, original)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotRefundable
	}
	if err != nil {
		return fmt.Errorf("get hold %s: %w", original, err)
	}
	if paid.Status != HoldStatusCaptured || *paid.SettledTo != w.ID {
		return ErrNotRefundable
	}
	refunded, err := q.SumRefundHolds(ctx, original)
	if err != nil {
		return fmt.Errorf("sum refunds of %s: %w", original, err)
	}
	if money.Amount > paid.Amount-refunded {
		return ErrRefundTooBig
	}
	return nil
}

// describeHold is what a statement calls the money that moved.
func describeHold(what string, refundOf *uuid.UUID) string {
	if refundOf == nil {
		return what
	}
	return "refund of " + refundOf.String() + strings.TrimPrefix(strings.TrimSuffix(what, " captured"), "hold")
}

func sameHold(h Hold, w Account, m Money, ttlSeconds int64) (Hold, error) {
	var ttl int64
	if h.ExpiresAt.Valid {
		ttl = int64(h.ExpiresAt.Time.Sub(h.CreatedAt).Seconds())
	}
	if h.WalletID == w.ID && h.Currency == m.Currency && h.Amount == m.Amount && ttl == ttlSeconds {
		return h, nil
	}
	return Hold{}, ErrHoldMismatch
}
