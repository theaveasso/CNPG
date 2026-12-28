package fx

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const maxClockSkew = time.Minute

var ErrNoRate = errors.New("fx: no usable rate")

var (
	rateFailures = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "fx_rate_failures_total",
		Help: "Times a rate provider had no usable rate, by provider.",
	}, []string{"provider"})
	ratesUnavailable = promauto.NewCounter(prometheus.CounterOpts{
		Name: "fx_rates_unavailable_total",
		Help: "Quotes refused because no provider had a fresh rate.",
	})
)

// A Rate says one unit of Base costs Mid units of Quote, before we charge anything.
type Rate struct {
	Base   string
	Quote  string
	Mid    Price
	AsOf   time.Time
	Source string
}

// A Provider knows mid-market rates. It may quote a pair in either direction, and
// says how old a rate is instead of judging it: Rates decides what is too old.
type Provider interface {
	Name() string
	Rate(ctx context.Context, a, b string) (Rate, error)
}

// Rates asks each provider in turn, and returns the first rate younger than MaxAge.
type Rates struct {
	Providers []Provider
	MaxAge    time.Duration
}

func (r Rates) Rate(ctx context.Context, a, b string) (Rate, error) {
	problems := []error{ErrNoRate}
	for _, p := range r.Providers {
		rate, err := p.Rate(ctx, a, b)
		if err == nil {
			err = r.check(rate, a, b)
		}
		if err == nil {
			return rate, nil
		}
		if ctx.Err() != nil {
			return Rate{}, ctx.Err()
		}
		rateFailures.WithLabelValues(p.Name()).Inc()
		slog.WarnContext(ctx, "no usable exchange rate", "provider", p.Name(), "pair", a+"/"+b, "err", err)
		problems = append(problems, fmt.Errorf("%s: %w", p.Name(), err))
	}
	ratesUnavailable.Inc()
	return Rate{}, errors.Join(problems...)
}

func (r Rates) check(rate Rate, a, b string) error {
	if (rate.Base != a || rate.Quote != b) && (rate.Base != b || rate.Quote != a) {
		return fmt.Errorf("asked for %s/%s, got %s/%s", a, b, rate.Base, rate.Quote)
	}
	if rate.Mid <= 0 {
		return fmt.Errorf("price %d is not positive", int64(rate.Mid))
	}
	age := time.Since(rate.AsOf)
	switch {
	case age > r.MaxAge:
		return fmt.Errorf("rate from %s is older than %s", rate.AsOf.Format(time.RFC3339), r.MaxAge)
	case age < -maxClockSkew:
		return fmt.Errorf("rate from %s is in the future", rate.AsOf.Format(time.RFC3339))
	}
	return nil
}

// Static has fixed prices by pair, like "USD/KHR". It calls them new every time,
// so it is for development and tests only.
type Static map[string]Price

func (s Static) Name() string { return "offline" }

func (s Static) Rate(_ context.Context, a, b string) (Rate, error) {
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		if p, ok := s[pair[0]+"/"+pair[1]]; ok {
			return Rate{Base: pair[0], Quote: pair[1], Mid: p, AsOf: time.Now(), Source: s.Name()}, nil
		}
	}
	return Rate{}, fmt.Errorf("no price for %s/%s", a, b)
}

//go:embed offline.json
var offline []byte

// Offline returns the development prices in offline.json.
func Offline() (Static, error) {
	var s Static
	if err := json.Unmarshal(offline, &s); err != nil {
		return nil, fmt.Errorf("fx: offline.json: %w", err)
	}
	return s, nil
}
