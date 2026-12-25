package wallet

import (
	"bytes"
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

var (
	ErrInsufficientFunds = apperr.NewRule("insufficient_funds", "insufficient funds")
)

func (s *Store) Transfer(ctx context.Context, from, to Account, money Money) (Transaction, error) {
	fromID, toID := from.ID, to.ID
	amount, currency := money.Amount, money.Currency
	var posted Transaction
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		first, second := fromID, toID
		if bytes.Compare(fromID[:], toID[:]) > 0 {
			first, second = toID, fromID
		}
		for _, id := range []uuid.UUID{first, second} {
			if _, err := q.LockAccount(ctx, id); err != nil {
				return fmt.Errorf("lock account %s: %w", id, err)
			}
		}

		b, err := q.GetAccountBalance(ctx, fromID)
		if err != nil {
			return fmt.Errorf("get account balance %s: %w", fromID, err)
		}
		if b.Balance < amount {
			return fmt.Errorf("wallet %s: %w", fromID, ErrInsufficientFunds)
		}
		posted, err = insertTransaction(ctx, q, NewTransaction{
			Description: "transfer",
			Postings: []Posting{
				{AccountID: fromID, Direction: Debit, Amount: amount, Currency: currency},
				{AccountID: toID, Direction: Credit, Amount: amount, Currency: currency},
			},
		})
		if err != nil {
			return err
		}
		return enqueue(ctx, q, walletevents.TransferCompleted, fromID, eventTransfer(posted, from, to, amount))
	})
	if err != nil {
		return Transaction{}, fmt.Errorf("transfer: %w", err)
	}
	return posted, nil
}
