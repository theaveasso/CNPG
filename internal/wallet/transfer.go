package wallet

import (
	"bytes"
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

var (
	ErrInsufficientFunds = apperr.NewRule("insufficient_funds", "insufficient funds")
)

func (s *Store) Transfer(ctx context.Context, fromID, toID uuid.UUID, amount int64, currency string) (Transaction, error) {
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
		return err
	})
	if err != nil {
		return Transaction{}, fmt.Errorf("transfer: %w", err)
	}
	return posted, nil
}
