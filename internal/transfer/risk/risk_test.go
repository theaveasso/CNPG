package risk

import (
	"strings"
	"testing"
	"time"
)

func TestRules(t *testing.T) {
	t.Parallel()
	rules := Rules(DefaultLimits())
	year := int64((365 * 24 * time.Hour).Seconds())

	tests := []struct {
		name    string
		signals Signals
		want    string
	}{
		{"ordinary", Signals{Amount: 1500, Recent: Recent{Count: 1, Amount: 1500}, ReceiverAgeSeconds: year, PaidBefore: true}, "allow"},
		{"last one allowed", Signals{Recent: Recent{Count: 10}, ReceiverAgeSeconds: year, PaidBefore: true}, "allow"},
		{"one too many", Signals{Recent: Recent{Count: 11}, ReceiverAgeSeconds: year, PaidBefore: true}, "deny velocity_count"},
		{"$2,000 today", Signals{Recent: Recent{Amount: 200_000}, ReceiverAgeSeconds: year, PaidBefore: true}, "allow"},
		{"$2,000.01 today", Signals{Recent: Recent{Amount: 200_001}, ReceiverAgeSeconds: year, PaidBefore: true}, "review velocity_amount"},
		{"$999.99", Signals{Amount: 99_999, ReceiverAgeSeconds: year, PaidBefore: true}, "allow"},
		{"$1,000", Signals{Amount: 100_000, ReceiverAgeSeconds: year, PaidBefore: true}, "review large_amount"},
		{"$250 to someone new", Signals{Amount: 25_000, ReceiverAgeSeconds: year}, "allow"},
		{"$250.01 to someone new", Signals{Amount: 25_001, ReceiverAgeSeconds: year}, "review new_recipient"},
		{"$250.01 to a new wallet", Signals{Amount: 25_001, ReceiverAgeSeconds: 60, PaidBefore: true}, "review new_wallet"},
		{"unknown currency", Signals{ReceiverAgeSeconds: year, PaidBefore: true, RateUnknown: true}, "review unknown_rate"},
		{"deny wins and every reason is kept", Signals{Amount: 150_000, Recent: Recent{Count: 11, Amount: 1}, ReceiverAgeSeconds: year},
			"deny velocity_count large_amount new_recipient"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := Evaluate(rules, tt.signals)
			got := []string{string(a.Decision)}
			for _, f := range a.Findings {
				got = append(got, f.Rule)
			}
			if strings.Join(got, " ") != tt.want {
				t.Errorf("got %q, want %q", strings.Join(got, " "), tt.want)
			}
		})
	}
}

func TestFindingsKeepTheNumbers(t *testing.T) {
	t.Parallel()
	a := Evaluate(Rules(DefaultLimits()), Signals{Recent: Recent{Count: 12}, PaidBefore: true})
	if len(a.Findings) != 1 {
		t.Fatalf("findings = %+v, want one", a.Findings)
	}
	n := a.Findings[0].Numbers
	if n["count"] != 12 || n["limit"] != 10 || n["window_seconds"] != 600 {
		t.Errorf("numbers = %v, want 12 of 10 in 600 seconds", n)
	}
}

func TestRates(t *testing.T) {
	t.Parallel()
	rates, err := ParseRates("KHR=4000, EUR=0.92")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	tests := []struct {
		amount   int64
		currency string
		cents    int64
		known    bool
	}{
		{1500, "USD", 1500, true},
		{100_000_000, "KHR", 25_000, true},
		{4001, "KHR", 2, true},
		{1, "KHR", 1, true},
		{92, "EUR", 100, true},
		{100, "JPY", 100, false},
	}
	for _, tt := range tests {
		if cents, known := rates.Cents(tt.amount, tt.currency); cents != tt.cents || known != tt.known {
			t.Errorf("%d %s = %d, %v; want %d, %v", tt.amount, tt.currency, cents, known, tt.cents, tt.known)
		}
	}

	for _, bad := range []string{"KHR", "KHR=", "KHR=0", "KHR=-1", "khr=4000", "USD=2", "KHR=many"} {
		if _, err := ParseRates(bad); err == nil {
			t.Errorf("ParseRates(%q) succeeded, want an error", bad)
		}
	}
}

func TestLimitsCheck(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*Limits)
		ok     bool
	}{
		{"defaults", func(*Limits) {}, true},
		{"no transfers at all", func(l *Limits) { l.MaxCount = 0 }, false},
		{"negative amount", func(l *Limits) { l.FirstTimeAbove = -1 }, false},
		{"count window longer than amount window", func(l *Limits) { l.CountWindow = 48 * time.Hour }, false},
		{"no window", func(l *Limits) { l.CountWindow = 0 }, false},
	}
	for _, tt := range tests {
		l := DefaultLimits()
		tt.change(&l)
		if err := l.Check(); (err == nil) != tt.ok {
			t.Errorf("%s: err = %v, want ok = %v", tt.name, err, tt.ok)
		}
	}
}
