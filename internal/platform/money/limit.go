package money

const defaultMax = 100_000_000

// About a million US dollars each, in minor units.
var maxAmounts = map[string]int64{
	"USD": 100_000_000,
	"KHR": 400_000_000_000,
}

// MaxAmount is the most that one operation may move in this currency.
func MaxAmount(currency string) int64 {
	if limit, ok := maxAmounts[currency]; ok {
		return limit
	}
	return defaultMax
}
