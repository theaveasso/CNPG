package risk

type numbers = map[string]int64

func Rules(l Limits) []Rule {
	return []Rule{
		{"velocity_count", Deny, func(s Signals) (numbers, bool) {
			return numbers{
				"count": int64(s.Recent.Count), "limit": int64(l.MaxCount), "window_seconds": int64(l.CountWindow.Seconds()),
			}, s.Recent.Count > l.MaxCount
		}},
		{"velocity_amount", Review, func(s Signals) (numbers, bool) {
			return numbers{
				"amount": s.Recent.Amount, "limit": l.MaxAmount, "window_seconds": int64(l.AmountWindow.Seconds()),
			}, s.Recent.Amount > l.MaxAmount
		}},
		{"large_amount", Review, func(s Signals) (numbers, bool) {
			return numbers{"amount": s.Amount, "limit": l.ReviewAbove}, s.Amount >= l.ReviewAbove
		}},
		{"new_wallet", Review, func(s Signals) (numbers, bool) {
			minAge := int64(l.NewWalletAge.Seconds())
			return numbers{
				"amount": s.Amount, "limit": l.FirstTimeAbove, "age_seconds": s.ReceiverAgeSeconds, "min_age_seconds": minAge,
			}, s.ReceiverAgeSeconds < minAge && s.Amount > l.FirstTimeAbove
		}},
		{"new_recipient", Review, func(s Signals) (numbers, bool) {
			return numbers{"amount": s.Amount, "limit": l.FirstTimeAbove}, !s.PaidBefore && s.Amount > l.FirstTimeAbove
		}},
		{"unknown_rate", Review, func(s Signals) (numbers, bool) {
			return nil, s.RateUnknown
		}},
	}
}
