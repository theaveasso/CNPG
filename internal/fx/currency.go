package fx

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// Digits after the decimal point, from ISO 4217. Riel are spent in whole notes, but
// the ledger and the emails already keep two digits for them: 100 is 1.00 KHR.
var exponents = map[string]int{
	"KHR": 2,
	"USD": 2,
}

// Format writes an amount in minor units, like 12.50 USD.
func Format(amount int64, currency string) string {
	d, err := Decimal(amount, currency)
	if err != nil {
		return fmt.Sprintf("%d minor units of %s", amount, currency)
	}
	return d + " " + currency
}

// Decimal writes an amount in minor units as a plain number, like -12.50.
func Decimal(amount int64, currency string) (string, error) {
	e, ok := exponents[currency]
	if !ok {
		return "", fmt.Errorf("unknown currency %q", currency)
	}
	digits, sign := strconv.FormatInt(amount, 10), ""
	if amount < 0 {
		digits, sign = digits[1:], "-"
	}
	if e == 0 {
		return sign + digits, nil
	}
	if missing := e + 1 - len(digits); missing > 0 {
		digits = strings.Repeat("0", missing) + digits
	}
	point := len(digits) - e
	return sign + digits[:point] + "." + digits[point:], nil
}

func pow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}
