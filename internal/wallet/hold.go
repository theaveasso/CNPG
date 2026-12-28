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

var ErrHoldMismatch = fmt.Errorf("hold id already used for something else: %w", apperr.ErrConflict)

const (
	HoldsAccount = "holds"

	HoldStatusHeld     = walletdb.HoldStatusHeld
	HoldStatusCaptured = walletdb.HoldStatusCaptured
	HoldStatusReleased = walletdb.HoldStatusReleased
)

type (
	Hold       = walletdb.Hold
	HoldStatus = walletdb.HoldStatus
)

func (s *Store) PlaceHold(ctx context.Context, id uuid.UUID, w Account, money Money) (Hold, error) {
	var hold Hold
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		if _, err := q.LockAccount(ctx, w.ID); err != nil {
			return fmt.Errorf("lock account %s: %w", w.ID, err)
		}

		exists, err := q.GetHoldByID(ctx, id)
		if err == nil {
			hold, err = sameHold(exists, w, money)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("get hold %s: %w", id, err)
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
			Description: "hold",
			Postings: []Posting{
				{AccountID: w.ID, Direction: Debit, Amount: money.Amount, Currency: money.Currency},
				{AccountID: holds.ID, Direction: Credit, Amount: money.Amount, Currency: money.Currency},
			},
		})
		if err != nil {
			return err
		}

		hold, err = q.CreateHold(ctx, walletdb.CreateHoldParams{
			ID:       id,
			WalletID: w.ID,
			Amount:   money.Amount,
			Currency: money.Currency,
			HoldTxID: posted.ID,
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

func sameHold(h Hold, w Account, m Money) (Hold, error) {
	if h.WalletID == w.ID && h.Currency == m.Currency && h.Amount == m.Amount {
		return h, nil
	}
	return Hold{}, ErrHoldMismatch
}
