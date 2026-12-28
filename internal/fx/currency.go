package fx

import (
	"fmt"
	"math/big"
)

// Digits after the decimal point, from ISO 4217. Riel are spent in whole notes, but
// the ledger and the emails already keep two digits for them: 100 is 1.00 KHR.
var exponents = map[string]int{
	"KHR": 2,
	"USD": 2,
}

// Format writes an amount in minor units, like 12.50 USD.
func Format(amount int64, currency string) string {
	e, ok := exponents[currency]
	switch {
	case !ok:
		return fmt.Sprintf("%d minor units of %s", amount, currency)
	case e == 0:
		return fmt.Sprintf("%d %s", amount, currency)
	}
	unit := pow10(e).Int64()
	return fmt.Sprintf("%d.%0*d %s", amount/unit, e, amount%unit, currency)
}

func pow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}
