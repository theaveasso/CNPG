// Package fx prices currency conversions: exact rates, and rounding that never favours the customer.
package fx

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	priceDecimals = 10
	one           = 10_000_000_000
)

// A Price is an exact decimal, kept as a whole number of ten-billionths.
type Price int64

func ParsePrice(s string) (Price, error) {
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" || strings.Trim(whole+frac, "0123456789") != "" {
		return 0, fmt.Errorf("fx: invalid price %q", s)
	}
	frac = strings.TrimRight(frac, "0")
	if len(frac) > priceDecimals {
		return 0, fmt.Errorf("fx: price %q has more than %d decimal places", s, priceDecimals)
	}
	n, err := strconv.ParseInt(whole+frac+strings.Repeat("0", priceDecimals-len(frac)), 10, 64)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("fx: invalid price %q", s)
	}
	return Price(n), nil
}

func (p Price) String() string {
	s := fmt.Sprintf("%d.%0*d", p/one, priceDecimals, p%one)
	return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
}

func (p Price) MarshalText() ([]byte, error) {
	return []byte(p.String()), nil
}

func (p *Price) UnmarshalText(b []byte) (err error) {
	*p, err = ParsePrice(string(b))
	return err
}
