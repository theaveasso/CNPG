package wallet

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
)

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

const (
	SettlementAccount = "settlement"
	MaxDepositAmount  = 100_000_000

	DefaultPageSize = 20
	MaxPageSize     = 100
)

type Service struct {
	store *Store
}

type EntryPage struct {
	Entries    []Entry
	NextCursor string
}

func NewService(store *Store) *Service {
	return &Service{store: store}
}

func (s *Service) CreateWallet(ctx context.Context, ownerID, currency string) (Account, error) {
	var v apperr.ValidationError
	owner, err := uuid.Parse(ownerID)
	if err != nil || owner == uuid.Nil {
		v.Add("owner_id", "must be a UUID")
	}
	if !currencyCode.MatchString(currency) {
		v.Add("currency", "must be a three letter ISO 4217 code, like KHR")
	}
	if err := v.Err(); err != nil {
		return Account{}, err
	}

	_, err = s.store.GetSettlementAccount(ctx, SettlementAccount, currency)
	if errors.Is(err, ErrAccountNotFound) {
		v.Add("currency", "unsupported currency")
		return Account{}, v.Err()
	}
	if err != nil {
		return Account{}, err
	}

	acc, err := s.store.CreateAccount(ctx, NewAccount{
		Kind:          KindWallet,
		OwnerID:       &owner,
		Name:          currency + " wallet",
		Currency:      currency,
		NormalBalance: Credit,
	})
	if errors.Is(err, ErrAccountExists) {
		return Account{}, fmt.Errorf("%w: owner already has a wallet in %s", apperr.ErrConflict, currency)
	}
	return acc, err
}

func (s *Service) GetWallet(ctx context.Context, walletID string) (Account, error) {
	var v apperr.ValidationError
	id, err := uuid.Parse(walletID)
	if err != nil || id == uuid.Nil {
		v.Add("id", "must be a UUID")
	}
	if err := v.Err(); err != nil {
		return Account{}, err
	}

	acc, err := s.store.GetAccount(ctx, id)
	if errors.Is(err, ErrAccountNotFound) || (err == nil && acc.Kind != KindWallet) {
		return Account{}, ErrWalletNotFound
	}
	return acc, err
}

func (s *Service) GetBalance(ctx context.Context, walletID string) (AccountBalance, error) {
	// GetWallet validates the ID and rejects system accounts, so their balances stay private.
	w, err := s.GetWallet(ctx, walletID)
	if err != nil {
		return AccountBalance{}, err
	}

	ab, err := s.store.GetBalance(ctx, w.ID)
	if errors.Is(err, ErrAccountNotFound) {
		return AccountBalance{}, ErrWalletNotFound
	}
	return ab, err
}

func (s *Service) Deposit(ctx context.Context, walletID string, amount Money) (Transaction, error) {
	var v apperr.ValidationError
	id, err := uuid.Parse(walletID)
	if err != nil || id == uuid.Nil {
		v.Add("id", "must be a UUID")
	}
	if !currencyCode.MatchString(amount.Currency) {
		v.Add("currency", "must be a three letter ISO 4217 code, like KHR")
	}
	switch {
	case amount.Amount <= 0:
		v.Add("amount", "must be a positive number of minor units")
	case amount.Amount > MaxDepositAmount:
		v.Add("amount", fmt.Sprintf("must be at most %d", MaxDepositAmount))
	}
	// Report every input problem at once, before any database lookup.
	if err := v.Err(); err != nil {
		return Transaction{}, err
	}

	w, err := s.GetWallet(ctx, walletID)
	if err != nil {
		return Transaction{}, err
	}
	if amount.Currency != w.Currency {
		// TODO: Implemnt cross currency deposit
		v.Add("currency", "must match the wallet's currency "+w.Currency)
	}
	if err := v.Err(); err != nil {
		return Transaction{}, err
	}

	settlement, err := s.store.GetSettlementAccount(ctx, SettlementAccount, w.Currency)
	if err != nil {
		return Transaction{}, fmt.Errorf("settlement account for %s: %w", w.Currency, err)
	}

	return s.store.PostTransaction(ctx, NewTransaction{
		Description: "deposit",
		Postings: []Posting{
			{AccountID: settlement.ID, Direction: Debit, Amount: amount.Amount, Currency: w.Currency},
			{AccountID: w.ID, Direction: Credit, Amount: amount.Amount, Currency: w.Currency},
		},
	})
}

func (s *Service) ListEntries(ctx context.Context, walletID, cursor string, limit int) (EntryPage, error) {
	var v apperr.ValidationError
	id, err := uuid.Parse(walletID)
	if err != nil || id == uuid.Nil {
		v.Add("id", "must be a UUID")
	}
	if limit < 1 || limit > MaxPageSize {
		v.Add("limit", fmt.Sprintf("must be between 1 and %d", MaxPageSize))
	}
	before, err := decodeCursor(cursor)
	if err != nil {
		v.Add("cursor", "invalid cursor")
	}
	if err := v.Err(); err != nil {
		return EntryPage{}, err
	}
	if _, err := s.GetWallet(ctx, walletID); err != nil {
		return EntryPage{}, err
	}

	entries, err := s.store.ListEntries(ctx, id, before, int32(limit+1))
	if err != nil {
		return EntryPage{}, err
	}
	page := EntryPage{Entries: entries}
	if len(entries) > limit {
		page.Entries = entries[:limit]
		page.NextCursor = encodeCursor(entries[limit-1].ID)
	}
	return page, nil
}

func encodeCursor(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

func decodeCursor(cursor string) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(b), 10, 64)
}
