package wallet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/fx"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

const (
	FXAccount     = "fx"
	FXFeesAccount = "fx_fees"
)

var (
	ErrQuoteNotFound   = fmt.Errorf("quote not found: %w", apperr.ErrNotFound)
	ErrQuoteExpired    = apperr.NewRule("quote_expired", "this quote has expired, ask for a new one")
	ErrQuoteUsed       = apperr.NewRule("quote_used", "this quote was already used")
	ErrRateUnavailable = apperr.NewRule("rate_unavailable", "no up-to-date exchange rate right now, try again later")
)

type FX struct {
	Rates    fx.Rates
	Charges  fx.Charges
	QuoteTTL time.Duration
}

type Quote struct {
	walletdb.FXQuote
	Expired bool
}

type QuoteRequest struct {
	From       string
	To         string
	SellAmount int64
	BuyAmount  int64
}

// WithFX returns a Service that can price conversions. Without it, every quote is refused.
func (s *Service) WithFX(cfg FX) *Service {
	c := *s
	c.fx = cfg
	return &c
}

func (s *Service) CreateQuote(ctx context.Context, req QuoteRequest) (Quote, error) {
	var v apperr.ValidationError
	from, err := s.walletField(ctx, "from", req.From, &v)
	if err != nil {
		return Quote{}, err
	}
	to, err := s.walletField(ctx, "to", req.To, &v)
	if err != nil {
		return Quote{}, err
	}
	if from.ID != uuid.Nil && to.ID != uuid.Nil {
		switch {
		case *from.OwnerID != *to.OwnerID:
			v.Add("to", "no such wallet")
		case from.Currency == to.Currency:
			v.Add("to", "must be a wallet in another currency")
		}
	}
	switch {
	case (req.SellAmount == 0) == (req.BuyAmount == 0):
		v.Add("sell_amount", "set either sell_amount or buy_amount")
	case req.SellAmount < 0:
		v.Add("sell_amount", "must be a positive number of minor units")
	case req.SellAmount > MaxAmount:
		v.Add("sell_amount", fmt.Sprintf("must be at most %d", MaxAmount))
	case req.BuyAmount < 0:
		v.Add("buy_amount", "must be a positive number of minor units")
	}
	if err := v.Err(); err != nil {
		return Quote{}, err
	}

	rate, err := s.fx.Rates.Rate(ctx, from.Currency, to.Currency)
	if errors.Is(err, fx.ErrNoRate) {
		return Quote{}, ErrRateUnavailable
	}
	if err != nil {
		return Quote{}, fmt.Errorf("rate for %s/%s: %w", from.Currency, to.Currency, err)
	}

	var offer fx.Offer
	field := "sell_amount"
	if req.SellAmount > 0 {
		offer, err = rate.OfferSell(from.Currency, req.SellAmount, s.fx.Charges)
	} else {
		field = "buy_amount"
		offer, err = rate.OfferBuy(from.Currency, req.BuyAmount, s.fx.Charges)
	}
	switch {
	case errors.Is(err, fx.ErrTooSmall):
		v.Add(field, "too small to buy anything")
	case errors.Is(err, fx.ErrTooLarge) || (err == nil && offer.Sell > MaxAmount):
		v.Add(field, fmt.Sprintf("would sell more than %d", MaxAmount))
	case err != nil:
		return Quote{}, err
	}
	if err := v.Err(); err != nil {
		return Quote{}, err
	}

	return s.store.CreateQuote(ctx, walletdb.CreateQuoteParams{
		ID:           uuid.Must(uuid.NewV7()),
		OwnerID:      *from.OwnerID,
		FromWalletID: from.ID,
		ToWalletID:   to.ID,
		SellCurrency: from.Currency,
		SellAmount:   offer.Sell,
		BuyCurrency:  to.Currency,
		BuyAmount:    offer.Buy,
		Fee:          offer.Fee,
		Spread:       offer.Spread,
		BaseCurrency: rate.Base,
		MidPrice:     rate.Mid,
		Price:        offer.Price,
		RateSource:   rate.Source,
		RateAsOf:     rate.AsOf,
		TtlSeconds:   s.fx.QuoteTTL.Seconds(),
	})
}

func (s *Service) Quote(ctx context.Context, quoteID string) (Quote, error) {
	var v apperr.ValidationError
	id := checkUUID("quote_id", quoteID, &v)
	if err := v.Err(); err != nil {
		return Quote{}, err
	}
	q, err := s.store.Quote(ctx, id)
	if err == nil && s.user != nil && q.OwnerID != *s.user {
		return Quote{}, ErrQuoteNotFound
	}
	return q, err
}

func (s *Service) Convert(ctx context.Context, quoteID string) (Quote, error) {
	q, err := s.Quote(ctx, quoteID)
	if err != nil {
		return Quote{}, err
	}
	return s.store.Convert(ctx, q.ID)
}

func (s *Store) CreateQuote(ctx context.Context, p walletdb.CreateQuoteParams) (Quote, error) {
	q, err := s.q.CreateQuote(ctx, p)
	if err != nil {
		return Quote{}, fmt.Errorf("create quote: %w", err)
	}
	return Quote{FXQuote: q}, nil
}

func (s *Store) Quote(ctx context.Context, id uuid.UUID) (Quote, error) {
	row, err := s.q.GetQuote(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Quote{}, ErrQuoteNotFound
	}
	if err != nil {
		return Quote{}, fmt.Errorf("quote %s: %w", id, err)
	}
	return Quote{FXQuote: row.FXQuote, Expired: row.Expired}, nil
}

// Convert posts the quote and marks it used in one transaction. The row lock makes
// requests for the same quote take turns, so only the first one converts.
func (s *Store) Convert(ctx context.Context, id uuid.UUID) (Quote, error) {
	var used Quote
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		locked, err := q.LockQuote(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrQuoteNotFound
		}
		if err != nil {
			return fmt.Errorf("lock quote %s: %w", id, err)
		}
		quote := locked.FXQuote
		switch {
		case quote.TransactionID != nil:
			return ErrQuoteUsed
		case locked.Expired:
			return ErrQuoteExpired
		}

		if _, err := q.LockAccount(ctx, quote.FromWalletID); err != nil {
			return fmt.Errorf("lock account %s: %w", quote.FromWalletID, err)
		}
		b, err := q.GetAccountBalance(ctx, quote.FromWalletID)
		if err != nil {
			return fmt.Errorf("get account balance %s: %w", quote.FromWalletID, err)
		}
		if b.Balance < quote.SellAmount+quote.Fee {
			return fmt.Errorf("wallet %s: %w", quote.FromWalletID, ErrInsufficientFunds)
		}

		nt, err := conversion(ctx, q, quote)
		if err != nil {
			return err
		}
		posted, err := insertTransaction(ctx, q, nt)
		if err != nil {
			return err
		}
		used.FXQuote, err = q.UseQuote(ctx, walletdb.UseQuoteParams{ID: id, TransactionID: &posted.ID})
		if err != nil {
			return fmt.Errorf("use quote %s: %w", id, err)
		}
		return enqueue(ctx, q, walletevents.ConversionCompleted, quote.FromWalletID, eventConversion(used.FXQuote))
	})
	if err != nil {
		return Quote{}, fmt.Errorf("convert: %w", err)
	}
	return used, nil
}

// conversion balances in each currency on its own: our fx accounts stand between
// the two wallets.
func conversion(ctx context.Context, q *walletdb.Queries, quote walletdb.FXQuote) (NewTransaction, error) {
	accounts := map[string]uuid.UUID{}
	for _, a := range []walletdb.GetSystemAccountParams{
		{Name: FXAccount, Currency: quote.SellCurrency},
		{Name: FXAccount, Currency: quote.BuyCurrency},
		{Name: FXFeesAccount, Currency: quote.SellCurrency},
	} {
		acc, err := q.GetSystemAccount(ctx, a)
		if err != nil {
			return NewTransaction{}, fmt.Errorf("get system account %s %s: %w", a.Name, a.Currency, err)
		}
		accounts[a.Name+a.Currency] = acc.ID
	}

	sell, buy := quote.SellCurrency, quote.BuyCurrency
	nt := NewTransaction{
		Description: "converted " + fx.Format(quote.SellAmount, sell) + " to " + fx.Format(quote.BuyAmount, buy),
		Postings: []Posting{
			{AccountID: quote.FromWalletID, Direction: Debit, Amount: quote.SellAmount, Currency: sell},
			{AccountID: accounts[FXAccount+sell], Direction: Credit, Amount: quote.SellAmount, Currency: sell},
			{AccountID: accounts[FXAccount+buy], Direction: Debit, Amount: quote.BuyAmount, Currency: buy},
			{AccountID: quote.ToWalletID, Direction: Credit, Amount: quote.BuyAmount, Currency: buy},
		},
	}
	if quote.Fee > 0 {
		nt.Description += ", fee " + fx.Format(quote.Fee, sell)
		nt.Postings = append(nt.Postings,
			Posting{AccountID: quote.FromWalletID, Direction: Debit, Amount: quote.Fee, Currency: sell},
			Posting{AccountID: accounts[FXFeesAccount+sell], Direction: Credit, Amount: quote.Fee, Currency: sell},
		)
	}
	return nt, nil
}

// quoteCurrency is the one the quote's price is in.
func quoteCurrency(q walletdb.FXQuote) string {
	if q.BaseCurrency == q.BuyCurrency {
		return q.SellCurrency
	}
	return q.BuyCurrency
}

// CleanupQuotes deletes quotes nobody used, a day after they expire.
func (s *Store) CleanupQuotes(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		deleted, err := s.q.DeleteOldQuotes(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "delete old quotes", "err", err)
		} else if deleted > 0 {
			slog.InfoContext(ctx, "deleted old quotes", "count", deleted)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
