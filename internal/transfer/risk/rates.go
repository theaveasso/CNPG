package risk

import (
	"fmt"
	"math/big"
	"strings"
)

// Rates say how many units of a currency make one US dollar, so every currency is held to the same limits.
type Rates map[string]*big.Rat

func DefaultRates() Rates {
	return Rates{"USD": big.NewRat(1, 1), "KHR": big.NewRat(4000, 1)}
}

// ParseRates reads a list like "KHR=4000,EUR=0.92".
func ParseRates(list string) (Rates, error) {
	rates := Rates{"USD": big.NewRat(1, 1)}
	for pair := range strings.SplitSeq(list, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		currency, value, _ := strings.Cut(pair, "=")
		rate, ok := new(big.Rat).SetString(value)
		if !ok || rate.Sign() <= 0 || len(currency) != 3 || currency != strings.ToUpper(currency) || currency == "USD" {
			return nil, fmt.Errorf("%q must look like KHR=4000", pair)
		}
		rates[currency] = rate
	}
	return rates, nil
}

// Cents rounds up, so a small amount never counts as nothing.
func (r Rates) Cents(amount int64, currency string) (cents int64, known bool) {
	rate, ok := r[currency]
	if !ok {
		return amount, false
	}
	x := new(big.Rat).Quo(new(big.Rat).SetInt64(amount), rate)
	q, m := new(big.Int).QuoRem(x.Num(), x.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return amount, false
	}
	return q.Int64(), true
}
