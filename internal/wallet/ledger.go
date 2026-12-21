package wallet

import (
	"context"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

type (
	Entry = walletdb.Entry
)

type Posting struct {
	AccountID uuid.UUID
	Direction Direction
	Amount    int64
	Currency  string
}

type NewTransaction struct {
	Description string
	Postings    []Posting
}

type Transaction struct {
	walletdb.Transaction
	Entries []Entry `json:"entries"`
}

func (s *Store) ListEntries(ctx context.Context, id uuid.UUID, before int64, limit int32) ([]Entry, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	e, err := s.q.ListEntriesByAccount(ctx, walletdb.ListEntriesByAccountParams{AccountID: id, BeforeID: before, PageSize: limit})
	if err != nil {
		return nil, fmt.Errorf("wallet: list entries %s: %w", id, err)
	}
	return e, nil
}

func (s *Store) inTx(ctx context.Context, fn func(q *walletdb.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("wallet: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := fn(s.q.WithTx(tx)); err != nil {
		return fmt.Errorf("wallet: tx %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("wallet: commit: %w", err)
	}
	return nil
}

func (s *Store) PostTransaction(ctx context.Context, nt NewTransaction) (Transaction, error) {
	var posted Transaction
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		journal, err := q.CreateTransaction(ctx, nt.Description)
		if err != nil {
			return fmt.Errorf("wallet: insert transaction: %w", err)
		}
		posted.Transaction = journal

		for _, p := range nt.Postings {
			e, err := q.CreateEntry(ctx, walletdb.CreateEntryParams{
				TransactionID: journal.ID,
				AccountID:     p.AccountID,
				Direction:     p.Direction,
				Amount:        p.Amount,
				Currency:      p.Currency,
			})
			if err != nil {
				return fmt.Errorf("wallet: insert entry: %w", err)
			}
			posted.Entries = append(posted.Entries, e)
		}
		return nil
	})
	if err != nil {
		return Transaction{}, fmt.Errorf("wallet: post transaction: %w", err)
	}
	return posted, nil
}
