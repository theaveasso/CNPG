package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

var (
	ErrHoldNotFound = fmt.Errorf("hold not found: %w", apperr.ErrNotFound)
	ErrHoldSettled  = fmt.Errorf("hold already settled another way: %w", apperr.ErrConflict)
	ErrHoldExpired  = apperr.NewRule("hold_expired", "this hold has expired")
)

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
			Description: "hold " + string(status),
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
		return err
	})
	if err != nil {
		return Hold{}, fmt.Errorf("settleHold %w", err)
	}
	return settled, nil
}
