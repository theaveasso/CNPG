package fx

import (
	"errors"
	"math"
	"math/big"
	"math/rand/v2"
	"testing"
)

func price(t *testing.T, s string) Price {
	t.Helper()
	p, err := ParsePrice(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParsePrice(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"4012.5", "4012.5"},
		{"4012.50000000000000", "4012.5"},
		{"0.0000000001", "0.0000000001"},
		{"1", "1"},
		{"", ""},
		{"0", ""},
		{"0.0", ""},
		{"-1", ""},
		{"+1", ""},
		{".5", ""},
		{"1e3", ""},
		{"1.2.3", ""},
		{"NaN", ""},
		{"0.00000000001", ""},
		{"99999999999", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			p, err := ParsePrice(tt.in)
			if (err == nil) != (tt.want != "") {
				t.Fatalf("ParsePrice = %s, %v; want %q", p, err, tt.want)
			}
			if err == nil && p.String() != tt.want {
				t.Errorf("String = %s, want %s", p, tt.want)
			}
		})
	}
}

func TestFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		amount   int64
		currency string
		want     string
	}{
		{1250, "USD", "12.50 USD"},
		{5, "USD", "0.05 USD"},
		{401250, "KHR", "4012.50 KHR"},
		{7, "XXX", "7 minor units of XXX"},
	}
	for _, tt := range tests {
		if got := Format(tt.amount, tt.currency); got != tt.want {
			t.Errorf("Format(%d, %s) = %q, want %q", tt.amount, tt.currency, got, tt.want)
		}
	}
}

func TestDecimal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		amount int64
		want   string
	}{
		{0, "0.00"},
		{5, "0.05"},
		{-5, "-0.05"},
		{-1250, "-12.50"},
		{math.MaxInt64, "92233720368547758.07"},
		{math.MinInt64, "-92233720368547758.08"},
	}
	for _, tt := range tests {
		if got, err := Decimal(tt.amount, "USD"); got != tt.want || err != nil {
			t.Errorf("Decimal(%d) = %q, %v; want %q", tt.amount, got, err, tt.want)
		}
	}
	if _, err := Decimal(1, "XXX"); err == nil {
		t.Error("unknown currency: err = nil, want an error")
	}
}

func TestOffer(t *testing.T) {
	t.Parallel()
	mid := Rate{Base: "USD", Quote: "KHR", Mid: price(t, "4000")}
	free := Charges{}
	usual := Charges{SpreadBps: 25, FeeBps: 50}
	tests := []struct {
		name    string
		from    string
		sell    int64
		buy     int64
		charges Charges
		want    Offer
	}{
		{"sell dollars", "USD", 10_000, 0, usual, Offer{Sell: 10_000, Buy: 39_900_000, Fee: 50, Spread: 100_000, Price: price(t, "3990")}},
		{"sell riel", "KHR", 401_000_000, 0, usual, Offer{Sell: 401_000_000, Buy: 100_000, Fee: 2_005_000, Spread: 250, Price: price(t, "4010")}},
		{"buy riel", "USD", 0, 39_900_000, usual, Offer{Sell: 10_000, Buy: 39_900_000, Fee: 50, Spread: 100_000, Price: price(t, "3990")}},
		{"buy dollars", "KHR", 0, 100_000, usual, Offer{Sell: 401_000_000, Buy: 100_000, Fee: 2_005_000, Spread: 250, Price: price(t, "4010")}},
		{"part of a cent rounds down", "KHR", 7_999, 0, free, Offer{Sell: 7_999, Buy: 1, Price: price(t, "4000")}},
		{"part of a cent costs a cent", "USD", 0, 1, free, Offer{Sell: 1, Buy: 1, Spread: 3_999, Price: price(t, "4000")}},
		{"part of a cent of fee rounds up", "USD", 1, 0, Charges{FeeBps: 1}, Offer{Sell: 1, Buy: 4_000, Fee: 1, Price: price(t, "4000")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := mid.OfferSell(tt.from, tt.sell, tt.charges)
			if tt.buy > 0 {
				got, err = mid.OfferBuy(tt.from, tt.buy, tt.charges)
			}
			if err != nil || got != tt.want {
				t.Errorf("offer = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestOfferRefuses(t *testing.T) {
	t.Parallel()
	mid := Rate{Base: "USD", Quote: "KHR", Mid: price(t, "4000")}
	if _, err := mid.OfferSell("KHR", 3_999, Charges{}); !errors.Is(err, ErrTooSmall) {
		t.Errorf("less than a cent: err = %v, want ErrTooSmall", err)
	}
	if _, err := mid.OfferSell("USD", 1<<62, Charges{}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("overflow: err = %v, want ErrTooLarge", err)
	}
	if _, err := mid.OfferSell("EUR", 100, Charges{}); err == nil {
		t.Error("a currency outside the pair: err = nil")
	}
	if _, err := mid.OfferSell("USD", 100, Charges{SpreadBps: 10_000}); err == nil {
		t.Error("a spread of 100%: err = nil")
	}
}

func TestOfferNeverBeatsTheMidPrice(t *testing.T) {
	t.Parallel()
	for range 200_000 {
		r := Rate{Base: "USD", Quote: "KHR", Mid: Price(rand.Int64N(10_000*one) + 1)}
		c := Charges{SpreadBps: rand.Int64N(3) * rand.Int64N(500), FeeBps: rand.Int64N(3) * rand.Int64N(500)}
		from := []string{"USD", "KHR"}[rand.IntN(2)]
		amount := rand.Int64N(1<<rand.IntN(30)) + 1
		offer, err := r.OfferSell(from, amount, c)
		if rand.IntN(2) == 0 {
			offer, err = r.OfferBuy(from, amount, c)
		}
		if errors.Is(err, ErrTooSmall) {
			continue
		}
		if err != nil {
			t.Fatalf("%+v %+v %s %d: %v", r, c, from, amount, err)
		}

		usd, khr := offer.Sell, offer.Buy
		if from == "KHR" {
			usd, khr = offer.Buy, offer.Sell
		}
		usdValue := new(big.Int).Mul(big.NewInt(usd), big.NewInt(int64(r.Mid)))
		khrValue := new(big.Int).Mul(big.NewInt(khr), big.NewInt(one))
		paid, got := usdValue, khrValue
		if from == "KHR" {
			paid, got = khrValue, usdValue
		}
		if got.Cmp(paid) > 0 || offer.Spread < 0 || offer.Fee < 0 {
			t.Fatalf("%+v at %s with %+v: %+v is worth more than it costs", r, from, c, offer)
		}
	}
}
