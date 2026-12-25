package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

var (
	ErrAccountNotFound = fmt.Errorf("account not found: %w", apperr.ErrNotFound)
	ErrAccountExists   = fmt.Errorf("account already exists: %w", apperr.ErrConflict)

	ErrWalletNotFound = fmt.Errorf("wallet not found: %w", apperr.ErrNotFound)
)

type (
	Direction      = walletdb.EntryDirection
	NewAccount     = walletdb.CreateAccountParams
	Account        = walletdb.Account
	AccountBalance = walletdb.AccountBalance
	Kind           = walletdb.AccountKind
)

type Money struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

const (
	Debit  = walletdb.EntryDirectionDebit
	Credit = walletdb.EntryDirectionCredit

	KindWallet = walletdb.AccountKindWallet
	KindSystem = walletdb.AccountKindSystem
)

func (s *Store) CreateAccount(ctx context.Context, a NewAccount) (Account, error) {
	var acc Account
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		var err error
		acc, err = q.CreateAccount(ctx, a)
		if err != nil {
			return err
		}
		if acc.Kind != KindWallet {
			return nil
		}
		return enqueue(ctx, q, walletevents.WalletCreated, acc.ID, eventWallet(acc))
	})
	if isUniqueViolation(err) {
		return Account{}, ErrAccountExists
	}
	if err != nil {
		return Account{}, fmt.Errorf("wallet: create account: %w", err)
	}
	return acc, nil
}

func (s *Store) GetAccount(ctx context.Context, id uuid.UUID) (Account, error) {
	acc, err := s.q.GetAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("wallet: get account %s: %w", id, err)
	}
	return acc, nil
}

func (s *Store) GetSettlementAccount(ctx context.Context, name, currency string) (Account, error) {
	acc, err := s.q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{Name: name, Currency: currency})
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("wallet: get system account %s %s: %w", name, currency, err)
	}
	return acc, nil
}

func (s *Store) GetBalance(ctx context.Context, id uuid.UUID) (AccountBalance, error) {
	b, err := s.q.GetAccountBalance(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccountBalance{}, ErrAccountNotFound
	}
	if err != nil {
		return AccountBalance{}, fmt.Errorf("wallet: get balance %s: %w", id, err)
	}
	return b, nil
}

func isUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23505"
}
