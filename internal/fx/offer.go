package fx

import (
	"errors"
	"fmt"
	"math/big"
)

const bpsOne = 10_000

var (
	ErrTooLarge = errors.New("fx: amount too large")
	ErrTooSmall = errors.New("fx: amount too small to buy anything")
)

// Charges are what we earn, in basis points: the spread is taken out of the
// price, and the fee is added to what the customer sells.
type Charges struct {
	SpreadBps int64
	FeeBps    int64
}

// An Offer has every amount in minor units. Fee is in the currency sold, on top of
// Sell. Spread is in the currency bought, and is already missing from Buy.
type Offer struct {
	Sell   int64
	Buy    int64
	Fee    int64
	Spread int64
	Price  Price
}

// OfferSell prices selling exactly amount of from.
func (r Rate) OfferSell(from string, amount int64, c Charges) (Offer, error) {
	price, err := r.against(from, c.SpreadBps)
	if err != nil {
		return Offer{}, err
	}
	buy, err := r.convert(from, amount, price)
	if err != nil {
		return Offer{}, err
	}
	return r.offer(from, amount, buy, price, c)
}

// OfferBuy prices buying exactly amount of the other currency with from.
func (r Rate) OfferBuy(from string, amount int64, c Charges) (Offer, error) {
	price, err := r.against(from, c.SpreadBps)
	if err != nil {
		return Offer{}, err
	}
	num, den, err := r.fraction(from, price)
	if err != nil {
		return Offer{}, err
	}
	sell, err := mulDiv(amount, den, num, true)
	if err != nil {
		return Offer{}, err
	}
	return r.offer(from, sell, amount, price, c)
}

func (r Rate) offer(from string, sell, buy int64, price Price, c Charges) (Offer, error) {
	if sell <= 0 || buy <= 0 {
		return Offer{}, ErrTooSmall
	}
	atMid, err := r.convert(from, sell, r.Mid)
	if err != nil {
		return Offer{}, err
	}
	fee, err := mulDiv(sell, big.NewInt(c.FeeBps), big.NewInt(bpsOne), true)
	if err != nil {
		return Offer{}, err
	}
	return Offer{Sell: sell, Buy: buy, Fee: fee, Spread: atMid - buy, Price: price}, nil
}

// against moves the mid price against someone who sells from.
func (r Rate) against(from string, bps int64) (Price, error) {
	factor := bpsOne + bps
	if from == r.Base {
		factor = bpsOne - bps
	}
	if factor <= 0 {
		return 0, fmt.Errorf("fx: a spread of %d basis points leaves no price", bps)
	}
	p, err := mulDiv(int64(r.Mid), big.NewInt(factor), big.NewInt(bpsOne), from != r.Base)
	if err != nil {
		return 0, err
	}
	return Price(p), nil
}

func (r Rate) convert(from string, amount int64, price Price) (int64, error) {
	num, den, err := r.fraction(from, price)
	if err != nil {
		return 0, err
	}
	return mulDiv(amount, num, den, false)
}

// fraction turns minor units of from into minor units of the other currency. One price
// serves both directions, so there is no rounded inverse to make a round trip profitable.
func (r Rate) fraction(from string, price Price) (num, den *big.Int, err error) {
	base, okBase := exponents[r.Base]
	quote, okQuote := exponents[r.Quote]
	if !okBase || !okQuote || price <= 0 || (from != r.Base && from != r.Quote) {
		return nil, nil, fmt.Errorf("fx: can't sell %s at %s %s/%s", from, price, r.Base, r.Quote)
	}
	num = new(big.Int).Mul(big.NewInt(int64(price)), pow10(quote))
	den = pow10(priceDecimals + base)
	if from == r.Quote {
		num, den = den, num
	}
	return num, den, nil
}

func mulDiv(amount int64, num, den *big.Int, up bool) (int64, error) {
	n := new(big.Int).Mul(big.NewInt(amount), num)
	q, rem := n.QuoRem(n, den, new(big.Int))
	if up && rem.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, ErrTooLarge
	}
	return q.Int64(), nil
}
