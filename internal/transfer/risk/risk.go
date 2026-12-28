// Package risk decides whether a transfer may go ahead, needs a person to look at it, or is refused.
package risk

import (
	"fmt"
	"time"
)

type Decision string

const (
	Allow  Decision = "allow"
	Review Decision = "review" // hold the money and ask a person
	Deny   Decision = "deny"   // refuse, before any money moves
)

func (d Decision) strength() int {
	switch d {
	case Allow:
		return 0
	case Review:
		return 1
	default:
		return 2
	}
}

// Signals are gathered before the rules run, so a rule never does I/O. Amounts are US cents.
type Signals struct {
	Amount             int64  `json:"amount"`
	Recent             Recent `json:"recent"`
	ReceiverAgeSeconds int64  `json:"receiver_age_seconds"`
	PaidBefore         bool   `json:"paid_before"`
	RateUnknown        bool   `json:"rate_unknown,omitempty"`
}

// A Rule returns the numbers it compared, and whether they break it.
type Rule struct {
	Name     string
	Decision Decision
	Check    func(Signals) (numbers map[string]int64, broken bool)
}

type Finding struct {
	Rule     string           `json:"rule"`
	Decision Decision         `json:"decision"`
	Numbers  map[string]int64 `json:"numbers,omitempty"`
}

type Assessment struct {
	Decision Decision
	Findings []Finding
}

// Evaluate runs every rule, even after a Deny, so the record says everything that was wrong.
// The strongest decision wins.
func Evaluate(rules []Rule, s Signals) Assessment {
	a := Assessment{Decision: Allow, Findings: []Finding{}}
	for _, r := range rules {
		numbers, broken := r.Check(s)
		if !broken {
			continue
		}
		a.Findings = append(a.Findings, Finding{Rule: r.Name, Decision: r.Decision, Numbers: numbers})
		if r.Decision.strength() > a.Decision.strength() {
			a.Decision = r.Decision
		}
	}
	return a
}

// Limits are the thresholds of the rules. Amounts are US cents.
type Limits struct {
	MaxCount       int           // transfers in CountWindow: one more is denied
	CountWindow    time.Duration // never longer than AmountWindow
	MaxAmount      int64         // sent in AmountWindow: more needs a review
	AmountWindow   time.Duration
	ReviewAbove    int64         // one transfer this big needs a review
	FirstTimeAbove int64         // the most a new wallet or a new recipient gets without one
	NewWalletAge   time.Duration // a wallet younger than this is new
}

func DefaultLimits() Limits {
	return Limits{
		MaxCount:       10,
		CountWindow:    10 * time.Minute,
		MaxAmount:      200_000,
		AmountWindow:   24 * time.Hour,
		ReviewAbove:    100_000,
		FirstTimeAbove: 25_000,
		NewWalletAge:   24 * time.Hour,
	}
}

func (l Limits) Check() error {
	switch {
	case l.MaxCount < 1 || l.MaxAmount < 1 || l.ReviewAbove < 1:
		return fmt.Errorf("limits must be at least 1")
	case l.FirstTimeAbove < 0 || l.NewWalletAge < 0:
		return fmt.Errorf("limits can't be negative")
	case l.CountWindow < time.Second || l.AmountWindow < l.CountWindow:
		return fmt.Errorf("the count window must be at least 1s, and no longer than the amount window")
	}
	return nil
}
