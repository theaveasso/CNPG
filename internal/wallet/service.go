package wallet

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/money"
)

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

const (
	SettlementAccount = "settlement"

	DefaultPageSize = 20
	MaxPageSize     = 100
)

type Service struct {
	store *Store
	user  *uuid.UUID
	fx    FX
}

type EntryPage struct {
	Entries    []HistoryEntry
	NextCursor string
}

func NewService(store *Store) *Service {
	return &Service{store: store}
}

func (s *Service) As(user uuid.UUID) *Service {
	c := *s
	c.user = &user
	return &c
}

func (s *Service) anyone() *Service {
	c := *s
	c.user = nil
	return &c
}

func (s *Service) sees(acc Account) bool {
	if acc.Kind != KindWallet {
		return false
	}
	return s.user == nil || (acc.OwnerID != nil && *acc.OwnerID == *s.user)
}

func (s *Service) WithTx(tx pgx.Tx) *Service {
	c := *s
	c.store = s.store.WithTx(tx)
	return &c
}

func (s *Service) CreateWallet(ctx context.Context, id, currency string) (Account, error) {
	var v apperr.ValidationError
	uid := checkUUID("owner_id", id, &v)
	checkCurrency(currency, &v)
	if err := v.Err(); err != nil {
		return Account{}, err
	}

	_, err := s.store.GetSettlementAccount(ctx, SettlementAccount, currency)
	if errors.Is(err, ErrAccountNotFound) {
		v.Add("currency", "unsupported currency")
		return Account{}, v.Err()
	}
	if err != nil {
		return Account{}, err
	}

	acc, err := s.store.CreateAccount(ctx, NewAccount{
		Kind:          KindWallet,
		OwnerID:       &uid,
		Name:          currency + " wallet",
		Currency:      currency,
		NormalBalance: Credit,
	})
	if errors.Is(err, ErrAccountExists) {
		return Account{}, fmt.Errorf("%w: owner already has a wallet in %s", apperr.ErrConflict, currency)
	}
	return acc, err
}

func (s *Service) Wallet(ctx context.Context, id string) (Account, error) {
	var v apperr.ValidationError
	uid := checkUUID("id", id, &v)
	if err := v.Err(); err != nil {
		return Account{}, err
	}
	return s.wallet(ctx, uid)
}

func (s *Service) Describe(ctx context.Context, id string) (Account, error) {
	var v apperr.ValidationError
	acc, err := s.anyone().walletField(ctx, "wallet_id", id, &v)
	if err != nil {
		return Account{}, err
	}
	return acc, v.Err()
}

func (s *Service) Balance(ctx context.Context, id string) (AccountBalance, error) {
	w, err := s.Wallet(ctx, id)
	if err != nil {
		return AccountBalance{}, err
	}
	return s.store.GetBalance(ctx, w.ID)
}

func (s *Service) Deposit(ctx context.Context, id string, amount Money) (Transaction, error) {
	var v apperr.ValidationError
	uid := checkUUID("id", id, &v)
	checkAmount(amount, &v)
	checkCurrency(amount.Currency, &v)
	if err := v.Err(); err != nil {
		return Transaction{}, err
	}

	w, err := s.wallet(ctx, uid)
	if err != nil {
		return Transaction{}, err
	}
	if amount.Currency != w.Currency {
		v.Add("currency", "must match the wallet's currency, "+w.Currency)
		return Transaction{}, v.Err()
	}

	settlement, err := s.store.GetSettlementAccount(ctx, SettlementAccount, w.Currency)
	if err != nil {
		return Transaction{}, fmt.Errorf("settlement account for %s: %w", w.Currency, err)
	}

	return s.store.Deposit(ctx, settlement, w, amount)
}

func (s *Service) ListEntries(ctx context.Context, id, cursor string, limit int) (EntryPage, error) {
	var v apperr.ValidationError
	uid := checkUUID("id", id, &v)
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

	w, err := s.wallet(ctx, uid)
	if err != nil {
		return EntryPage{}, err
	}

	entries, err := s.store.ListEntries(ctx, w.ID, before, int32(limit+1))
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

func (s *Service) PlaceHold(ctx context.Context, holdID, walletID string, amount Money, ttlSeconds int64) (Hold, error) {
	return s.PlaceRefundHold(ctx, holdID, walletID, amount, ttlSeconds, "")
}

// PlaceRefundHold is PlaceHold, for a refund when refundOf isn't empty.
func (s *Service) PlaceRefundHold(ctx context.Context, holdID, walletID string, amount Money, ttlSeconds int64, refundOf string) (Hold, error) {
	var v apperr.ValidationError
	id := checkUUID("hold_id", holdID, &v)
	checkAmount(amount, &v)
	checkCurrency(amount.Currency, &v)
	var original uuid.UUID
	if refundOf != "" {
		original = checkUUID("refund_of_hold_id", refundOf, &v)
	}
	if ttlSeconds < 0 || ttlSeconds > MaxHoldTTLSeconds {
		v.Add("ttl_seconds", fmt.Sprintf("must be between 0 and %d", MaxHoldTTLSeconds))
	}
	w, err := s.walletField(ctx, "wallet_id", walletID, &v)
	if err != nil {
		return Hold{}, err
	}
	if w.ID != uuid.Nil && amount.Currency != w.Currency {
		v.Add("currency", "must match the wallet's currency, "+w.Currency)
	}
	if err := v.Err(); err != nil {
		return Hold{}, err
	}
	if refundOf != "" {
		return s.store.PlaceRefundHold(ctx, id, w, amount, ttlSeconds, original)
	}
	return s.store.PlaceHold(ctx, id, w, amount, ttlSeconds)
}

func (s *Service) CaptureHold(ctx context.Context, holdID, toID string) (Hold, error) {
	h, err := s.hold(ctx, holdID)
	if err != nil {
		return Hold{}, err
	}
	var v apperr.ValidationError
	to, err := s.anyone().walletField(ctx, "to_wallet_id", toID, &v)
	if err != nil {
		return Hold{}, err
	}
	if to.ID != uuid.Nil {
		switch {
		case to.ID == h.WalletID:
			v.Add("to_wallet_id", "must be a different wallet")
		case to.Currency != h.Currency:
			v.Add("to_wallet_id", "must be a "+h.Currency+" wallet, like the hold")
		}
	}
	if err := v.Err(); err != nil {
		return Hold{}, err
	}
	return s.store.CaptureHold(ctx, h.ID, to)
}

func (s *Service) ReleaseHold(ctx context.Context, holdID string) (Hold, error) {
	h, err := s.hold(ctx, holdID)
	if err != nil {
		return Hold{}, err
	}
	return s.store.ReleaseHold(ctx, h.ID)
}

func (s *Service) hold(ctx context.Context, holdID string) (Hold, error) {
	var v apperr.ValidationError
	id := checkUUID("hold_id", holdID, &v)
	if err := v.Err(); err != nil {
		return Hold{}, err
	}
	h, err := s.store.Hold(ctx, id)
	if err != nil {
		return Hold{}, err
	}
	_, err = s.wallet(ctx, h.WalletID)
	if errors.Is(err, ErrWalletNotFound) {
		return Hold{}, ErrHoldNotFound
	}
	return h, err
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
	id, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil || id <= 0 || encodeCursor(id) != cursor {
		return 0, errors.New("invalid cursor")
	}
	return id, nil
}

func (s *Service) wallet(ctx context.Context, id uuid.UUID) (Account, error) {
	acc, err := s.store.GetAccount(ctx, id)
	if errors.Is(err, ErrAccountNotFound) || (err == nil && !s.sees(acc)) {
		return Account{}, ErrWalletNotFound
	}
	return acc, err
}

func (s *Service) walletField(ctx context.Context, field, id string, v *apperr.ValidationError) (Account, error) {
	uid := checkUUID(field, id, v)
	if uid == uuid.Nil {
		return Account{}, nil
	}
	w, err := s.wallet(ctx, uid)
	if errors.Is(err, ErrWalletNotFound) {
		v.Add(field, "no such wallet")
		return Account{}, nil
	}
	return w, err
}

func checkUUID(field, id string, v *apperr.ValidationError) uuid.UUID {
	uid, err := uuid.Parse(id)
	if err != nil || uid == uuid.Nil {
		v.Add(field, "must be a UUID")
		return uuid.Nil
	}
	return uid
}

func checkAmount(amount Money, v *apperr.ValidationError) {
	switch {
	case amount.Amount <= 0:
		v.Add("amount", "must be a positive number of minor units")
	case amount.Amount > money.MaxAmount(amount.Currency):
		v.Add("amount", fmt.Sprintf("must be at most %d", money.MaxAmount(amount.Currency)))
	}
}

func checkCurrency(currency string, v *apperr.ValidationError) {
	if !currencyCode.MatchString(currency) {
		v.Add("currency", "must be a three letter ISO 4217 code, like KHR")
	}
}
