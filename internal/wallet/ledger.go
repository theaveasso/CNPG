package wallet

import (
	"context"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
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
	if s.tx != nil {
		return fn(s.q)
	}
	return postgres.Retry(ctx, func() error {
		return s.tryTx(ctx, fn)
	})
}

func (s *Store) tryTx(ctx context.Context, fn func(q *walletdb.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := fn(s.q.WithTx(tx)); err != nil {
		return fmt.Errorf("tx %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func (s *Store) PostTransaction(ctx context.Context, nt NewTransaction) (Transaction, error) {
	var posted Transaction
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		var err error
		posted, err = insertTransaction(ctx, q, nt)
		return err
	})
	if err != nil {
		return Transaction{}, fmt.Errorf("post transaction: %w", err)
	}
	return posted, nil
}

func insertTransaction(ctx context.Context, q *walletdb.Queries, nt NewTransaction) (Transaction, error) {
	journal, err := q.CreateTransaction(ctx, nt.Description)
	if err != nil {
		return Transaction{}, fmt.Errorf("create transaction: %w", err)
	}
	posted := Transaction{Transaction: journal}
	for _, p := range nt.Postings {
		entry, err := q.CreateEntry(ctx, walletdb.CreateEntryParams{
			TransactionID: journal.ID,
			AccountID:     p.AccountID,
			Direction:     p.Direction,
			Amount:        p.Amount,
			Currency:      p.Currency,
		})
		if err != nil {
			return Transaction{}, fmt.Errorf("create entry: %w", err)
		}
		posted.Entries = append(posted.Entries, entry)
	}
	return posted, nil
}

func (s *Store) Deposit(ctx context.Context, settlement, w Account, amount Money) (Transaction, error) {
	var posted Transaction
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		var err error
		posted, err = insertTransaction(ctx, q, NewTransaction{
			Description: "deposit",
			Postings: []Posting{
				{AccountID: settlement.ID, Direction: Debit, Amount: amount.Amount, Currency: w.Currency},
				{AccountID: w.ID, Direction: Credit, Amount: amount.Amount, Currency: w.Currency},
			},
		})
		if err != nil {
			return err
		}
		return enqueue(ctx, q, walletevents.DepositCompleted, w.ID, eventDeposit(posted, w, amount))
	})
	if err != nil {
		return Transaction{}, fmt.Errorf("deposit: %w", err)
	}
	return posted, nil
}
