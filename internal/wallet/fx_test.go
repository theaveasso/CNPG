package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/fx"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/money"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

var fxTest = FX{
	Rates:    fx.Rates{Providers: []fx.Provider{fx.Static{"USD/KHR": 40_000_000_000_000}}, MaxAge: time.Minute},
	Charges:  fx.Charges{SpreadBps: 25, FeeBps: 50},
	QuoteTTL: time.Minute,
}

type agedRate struct {
	name string
	age  time.Duration
}

func (a agedRate) Name() string { return a.name }

func (a agedRate) Rate(context.Context, string, string) (fx.Rate, error) {
	return fx.Rate{Base: "USD", Quote: "KHR", Mid: 40_000_000_000_000, AsOf: time.Now().Add(-a.age), Source: a.name}, nil
}

func newTraveller(t *testing.T, pool *pgxpool.Pool, cfg FX, balance int64) (alice *Service, usdID, khrID string) {
	t.Helper()
	alice, usdID = newTestWallet(t, NewService(NewStore(pool)).WithFX(cfg), balance)
	acc, err := alice.CreateWallet(t.Context(), alice.user.String(), "KHR")
	if err != nil {
		t.Fatalf("create KHR wallet: %v", err)
	}
	return alice, usdID, acc.ID.String()
}

func newQuote(t *testing.T, svc *Service, req QuoteRequest) string {
	t.Helper()
	q, err := svc.CreateQuote(t.Context(), req)
	if err != nil {
		t.Fatalf("create quote %+v: %v", req, err)
	}
	return q.ID.String()
}

func TestCreateQuote(t *testing.T) {
	t.Parallel()
	alice, dollars, riel := newTraveller(t, newTestPool(t), fxTest, 0)
	tests := []struct {
		name string
		req  QuoteRequest
		want fx.Offer
	}{
		{"sell dollars", QuoteRequest{From: dollars, To: riel, SellAmount: 10_000}, fx.Offer{Sell: 10_000, Buy: 39_900_000, Fee: 50, Spread: 100_000, Price: 39_900_000_000_000}},
		{"sell riel", QuoteRequest{From: riel, To: dollars, SellAmount: 40_100_000}, fx.Offer{Sell: 40_100_000, Buy: 10_000, Fee: 200_500, Spread: 25, Price: 40_100_000_000_000}},
		{"sell ten thousand dollars of riel", QuoteRequest{From: riel, To: dollars, SellAmount: 4_010_000_000}, fx.Offer{Sell: 4_010_000_000, Buy: 1_000_000, Fee: 20_050_000, Spread: 2_500, Price: 40_100_000_000_000}},
		{"buy riel", QuoteRequest{From: dollars, To: riel, BuyAmount: 39_900_000}, fx.Offer{Sell: 10_000, Buy: 39_900_000, Fee: 50, Spread: 100_000, Price: 39_900_000_000_000}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			created, err := alice.CreateQuote(t.Context(), tt.req)
			if err != nil {
				t.Fatalf("create quote: %v", err)
			}
			q, err := alice.Quote(t.Context(), created.ID.String())
			if err != nil {
				t.Fatalf("get quote: %v", err)
			}
			got := fx.Offer{Sell: q.SellAmount, Buy: q.BuyAmount, Fee: q.Fee, Spread: q.Spread, Price: q.Price}
			if got != tt.want || q.MidPrice != 40_000_000_000_000 || q.RateSource != "offline" {
				t.Errorf("quote = %+v, want %+v at the offline price", q, tt.want)
			}
			if ttl := q.ExpiresAt.Sub(q.CreatedAt); ttl != time.Minute || q.Expired || q.TransactionID != nil {
				t.Errorf("lasts %s, expired %v, used by %v; want a new quote for 1m", ttl, q.Expired, q.TransactionID)
			}
		})
	}
}

func TestCreateQuoteRefuses(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 1000)
	_, bobDollars, bobRiel := newTraveller(t, pool, fxTest, 1000)
	tests := []struct {
		name  string
		req   QuoteRequest
		field string
	}{
		{"from someone else's wallet", QuoteRequest{From: bobDollars, To: riel, SellAmount: 100}, "from"},
		{"to someone else's wallet", QuoteRequest{From: dollars, To: bobRiel, SellAmount: 100}, "to"},
		{"same wallet", QuoteRequest{From: dollars, To: dollars, SellAmount: 100}, "to"},
		{"not a wallet id", QuoteRequest{From: "USD", To: riel, SellAmount: 100}, "from"},
		{"no amount", QuoteRequest{From: dollars, To: riel}, "sell_amount"},
		{"two amounts", QuoteRequest{From: dollars, To: riel, SellAmount: 100, BuyAmount: 100}, "sell_amount"},
		{"sell less than nothing", QuoteRequest{From: dollars, To: riel, SellAmount: -100}, "sell_amount"},
		{"buy less than nothing", QuoteRequest{From: dollars, To: riel, BuyAmount: -100}, "buy_amount"},
		{"sell too much", QuoteRequest{From: dollars, To: riel, SellAmount: money.MaxAmount("USD") + 1}, "sell_amount"},
		{"sell too much riel", QuoteRequest{From: riel, To: dollars, SellAmount: money.MaxAmount("KHR") + 1}, "sell_amount"},
		{"buy too much", QuoteRequest{From: riel, To: dollars, BuyAmount: money.MaxAmount("USD")}, "buy_amount"},
		{"buy more than an integer can hold", QuoteRequest{From: riel, To: dollars, BuyAmount: 1 << 62}, "buy_amount"},
		{"less than a cent", QuoteRequest{From: riel, To: dollars, SellAmount: 100}, "sell_amount"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := alice.CreateQuote(t.Context(), tt.req)
			wantInvalid(t, err, tt.field)
		})
	}

	_, err := NewService(NewStore(pool)).WithFX(fxTest).CreateQuote(t.Context(), QuoteRequest{From: dollars, To: bobRiel, SellAmount: 100})
	wantInvalid(t, err, "to")
}

func TestQuoteNeedsFreshRate(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	tests := []struct {
		name      string
		providers []fx.Provider
		source    string
	}{
		{"fresh", []fx.Provider{agedRate{"main", 50 * time.Second}}, "main"},
		{"stale", []fx.Provider{agedRate{"main", 70 * time.Second}}, ""},
		{"stale, with a backup", []fx.Provider{agedRate{"main", 70 * time.Second}, agedRate{"backup", 0}}, "backup"},
		{"no providers", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := fxTest
			cfg.Rates.Providers = tt.providers
			alice, dollars, riel := newTraveller(t, pool, cfg, 0)
			q, err := alice.CreateQuote(t.Context(), QuoteRequest{From: dollars, To: riel, SellAmount: 100})
			if q.RateSource != tt.source || errors.Is(err, ErrRateUnavailable) != (tt.source == "") {
				t.Errorf("rate from %q, err = %v; want one from %q", q.RateSource, err, tt.source)
			}
		})
	}
}

func TestConvertSameQuoteConcurrent(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
	quote := newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000})

	converted := 0
	for _, err := range inParallel(10, func(int) error {
		_, err := alice.Convert(t.Context(), quote)
		return err
	}) {
		switch {
		case err == nil:
			converted++
		case !errors.Is(err, ErrQuoteUsed):
			t.Errorf("err = %v, want nil or ErrQuoteUsed", err)
		}
	}
	if converted != 1 {
		t.Errorf("converted %d times, want 1", converted)
	}
	wantBalance(t, alice, dollars, 50_000-10_050)
	wantBalance(t, alice, riel, 39_900_000)
	if n := countEvents(t, pool, walletevents.ConversionCompleted, dollars); n != 1 {
		t.Errorf("%d conversion events, want 1", n)
	}
}

func TestConvertSameKeyConcurrent(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	keys := idempotency.NewStore(pool, nil)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
	quote := newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000})
	convert := func(int) error {
		key, err := idempotency.BuildKey("grpc", "convert", dollars, "key-1", quote)
		if err != nil {
			return err
		}
		_, err = keys.Run(t.Context(), key, func(tx pgx.Tx) (idempotency.Response, error) {
			q, err := alice.WithTx(tx).Convert(t.Context(), quote)
			if err != nil {
				return idempotency.Response{}, err
			}
			return idempotency.NewResponse(201, q.ID)
		})
		return err
	}
	for _, err := range inParallel(10, convert) {
		if err != nil && !errors.Is(err, idempotency.ErrInProgress) {
			t.Errorf("err = %v, want nil or ErrInProgress", err)
		}
	}
	if err := convert(0); err != nil {
		t.Errorf("retry: %v, want the saved response", err)
	}
	wantBalance(t, alice, dollars, 50_000-10_050)
}

func TestConvertRefuses(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 10_049)
	bob, _, _ := newTraveller(t, pool, fxTest, 0)
	quote := newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000})
	hurried := fxTest
	hurried.QuoteTTL = time.Millisecond
	expired := newQuote(t, alice.WithFX(hurried), QuoteRequest{From: dollars, To: riel, SellAmount: 100})
	time.Sleep(20 * time.Millisecond)

	tests := []struct {
		name string
		svc  *Service
		id   string
		want error
	}{
		{"someone else's quote", bob, quote, ErrQuoteNotFound},
		{"unknown quote", alice, uuid.NewString(), ErrQuoteNotFound},
		{"expired", alice, expired, ErrQuoteExpired},
		{"enough to sell but not for the fee", alice, quote, ErrInsufficientFunds},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.svc.Convert(t.Context(), tt.id); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := bob.Quote(t.Context(), quote); !errors.Is(err, ErrQuoteNotFound) {
		t.Errorf("read someone else's quote: err = %v, want ErrQuoteNotFound", err)
	}
	if q, err := alice.Quote(t.Context(), expired); err != nil || !q.Expired {
		t.Errorf("expired = %v, %v; want true", q.Expired, err)
	}
	wantBalance(t, alice, dollars, 10_049)
	wantBalance(t, alice, riel, 0)

	if _, err := alice.Deposit(t.Context(), dollars, usd(1)); err != nil {
		t.Fatalf("deposit: %v", err)
	}
	if _, err := alice.Convert(t.Context(), quote); err != nil {
		t.Errorf("convert after a deposit: %v, want the quote to still work", err)
	}
	wantBalance(t, alice, dollars, 0)
}

func TestConversionsAndHoldsCannotOverdraw(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 5*1005)
	quotes := make([]string, 10)
	for i := range quotes {
		quotes[i] = newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 1000})
	}
	paid := 0
	for _, err := range inParallel(20, func(i int) error {
		if i < len(quotes) {
			_, err := alice.Convert(t.Context(), quotes[i])
			return err
		}
		_, err := alice.PlaceHold(t.Context(), uuid.NewString(), dollars, usd(1005), 0)
		return err
	}) {
		switch {
		case err == nil:
			paid++
		case !errors.Is(err, ErrInsufficientFunds):
			t.Errorf("err = %v, want nil or ErrInsufficientFunds", err)
		}
	}
	if paid != 5 {
		t.Errorf("%d conversions and holds went through, want 5", paid)
	}
	wantBalance(t, alice, dollars, 0)
}

func TestConvertBothWaysAtOnce(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 1_000_000)
	if _, err := alice.Deposit(t.Context(), riel, Money{Amount: 100_000_000, Currency: "KHR"}); err != nil {
		t.Fatalf("deposit: %v", err)
	}
	quotes := make([]string, 40)
	for i := range quotes {
		req := QuoteRequest{From: dollars, To: riel, SellAmount: 100}
		if i%2 == 1 {
			req = QuoteRequest{From: riel, To: dollars, SellAmount: 401_000}
		}
		quotes[i] = newQuote(t, alice, req)
	}
	for _, err := range inParallel(2*len(quotes), func(i int) error {
		if i >= len(quotes) {
			_, err := alice.CreateQuote(t.Context(), QuoteRequest{From: riel, To: dollars, SellAmount: 401_000})
			return err
		}
		_, err := alice.Convert(t.Context(), quotes[i])
		return err
	}) {
		if err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	}
	wantBalance(t, alice, dollars, 1_000_000-20*101+20*100)
	wantBalance(t, alice, riel, 100_000_000+20*399_000-20*403_005)
}

func TestRoundTripsNeverMakeMoney(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	const mid = 40_125_372_911_137
	tests := []struct {
		name    string
		charges fx.Charges
	}{
		{"rounding only", fx.Charges{}},
		{"spread and fee", fxTest.Charges},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := fxTest
			cfg.Charges = tt.charges
			cfg.Rates.Providers = []fx.Provider{fx.Static{"USD/KHR": mid}}
			alice, dollars, riel := newTraveller(t, pool, cfg, 5_000)
			balance := func(id string) int64 {
				b, err := alice.Balance(t.Context(), id)
				if err != nil {
					t.Fatalf("balance: %v", err)
				}
				return b.Balance
			}
			value := func(usd, khr int64) *big.Int {
				v := new(big.Int).Mul(big.NewInt(usd), big.NewInt(mid))
				return v.Add(v, new(big.Int).Mul(big.NewInt(khr), big.NewInt(10_000_000_000)))
			}

			before, done := value(5_000, 0), 0
			for range 300 {
				has := map[string]int64{dollars: balance(dollars), riel: balance(riel)}
				from, to := dollars, riel
				if rand.IntN(2) == 0 {
					from, to = riel, dollars
				}
				amount := rand.Int64N(has[from]/int64(1+rand.IntN(3))+1) + 1
				req := QuoteRequest{From: from, To: to, SellAmount: amount}
				if rand.IntN(3) == 0 {
					bought := amount / 5_000
					if from == dollars {
						bought = amount * 3_000
					}
					req = QuoteRequest{From: from, To: to, BuyAmount: bought + 1}
				}
				q, err := alice.CreateQuote(t.Context(), req)
				if _, refused := errors.AsType[*apperr.ValidationError](err); refused {
					continue
				}
				if err != nil {
					t.Fatalf("create quote: %v", err)
				}
				_, err = alice.Convert(t.Context(), q.ID.String())
				if errors.Is(err, ErrInsufficientFunds) {
					continue
				}
				if err != nil {
					t.Fatalf("convert: %v", err)
				}
				done++
				after := value(balance(dollars), balance(riel))
				if after.Cmp(before) > 0 {
					t.Fatalf("%+v made money: worth %s before and %s after", q.FXQuote, before, after)
				}
				before = after
			}
			if done < 50 {
				t.Errorf("only %d conversions went through, want at least 50", done)
			}
			t.Logf("%d conversions, $50.00 became %d cents and %d.%02d riel", done, balance(dollars), balance(riel)/100, balance(riel)%100)
		})
	}
}

func TestConversionHistoryAndEvent(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
	quote := newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000})
	used, err := alice.Convert(t.Context(), quote)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}

	const conversion = "converted 100.00 USD to 399000.00 KHR, fee 0.50 USD"
	type line struct {
		description string
		direction   Direction
		amount      int64
	}
	want := map[string][]line{
		dollars: {{conversion, Debit, 50}, {conversion, Debit, 10_000}, {"deposit", Credit, 50_000}},
		riel:    {{conversion, Credit, 39_900_000}},
	}
	for id, lines := range want {
		page, err := alice.ListEntries(t.Context(), id, "", 10)
		if err != nil || len(page.Entries) != len(lines) {
			t.Fatalf("entries = %+v, %v; want %d", page.Entries, err, len(lines))
		}
		for i, e := range page.Entries {
			if got := (line{e.Description, e.Direction, e.Amount}); got != lines[i] {
				t.Errorf("entry %d = %+v, want %+v", i, got, lines[i])
			}
		}
	}

	var data []byte
	err = pool.QueryRow(t.Context(), `SELECT payload->'data' FROM outbox WHERE subject = $1 AND payload->>'aggregate_id' = $2`,
		walletevents.ConversionCompleted, dollars).Scan(&data)
	if err != nil {
		t.Fatalf("event: %v", err)
	}
	var got walletevents.Conversion
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	wantEvent := walletevents.Conversion{
		TransactionID: *used.TransactionID,
		QuoteID:       used.ID,
		From:          walletevents.Wallet{ID: uuid.MustParse(dollars), OwnerID: *alice.user, Currency: "USD"},
		To:            walletevents.Wallet{ID: uuid.MustParse(riel), OwnerID: *alice.user, Currency: "KHR"},
		Sold:          10_000, Fee: 50, Bought: 39_900_000, Spread: 100_000,
		Pair: "USD/KHR", Rate: "3990",
	}
	if got != wantEvent {
		t.Errorf("event = %+v, want %+v", got, wantEvent)
	}
}

func TestOldQuotesAreDeleted(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
	req := QuoteRequest{From: dollars, To: riel, SellAmount: 100}
	fresh, old, oldUsed := newQuote(t, alice, req), newQuote(t, alice, req), newQuote(t, alice, req)
	if _, err := alice.Convert(t.Context(), oldUsed); err != nil {
		t.Fatalf("convert: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE fx_quotes SET created_at = created_at - interval '2 days',
		expires_at = expires_at - interval '2 days' WHERE id IN ($1, $2)`, old, oldUsed); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.store.q.DeleteOldQuotes(t.Context(), 1000); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]error{fresh: nil, old: ErrQuoteNotFound, oldUsed: nil} {
		if _, err := alice.Quote(t.Context(), id); !errors.Is(err, want) {
			t.Errorf("quote %s: err = %v, want %v", id, err, want)
		}
	}
}
