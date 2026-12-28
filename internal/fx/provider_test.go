package fx

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeProvider struct {
	name string
	rate Rate
	err  error
}

func (f fakeProvider) Name() string { return f.name }

func (f fakeProvider) Rate(context.Context, string, string) (Rate, error) { return f.rate, f.err }

func aged(name string, age time.Duration) fakeProvider {
	return fakeProvider{name: name, rate: Rate{Base: "USD", Quote: "KHR", Mid: 4000 * one, AsOf: time.Now().Add(-age), Source: name}}
}

func TestRates(t *testing.T) {
	t.Parallel()
	other := aged("main", 0)
	other.rate.Quote = "THB"
	free := aged("main", 0)
	free.rate.Mid = 0
	down := fakeProvider{name: "main", err: errors.New("down")}
	tests := []struct {
		name      string
		providers []Provider
		want      string
	}{
		{"fresh", []Provider{aged("main", 59*time.Minute), aged("backup", 0)}, "main"},
		{"stale", []Provider{aged("main", 61*time.Minute)}, ""},
		{"from the future", []Provider{aged("main", -time.Hour)}, ""},
		{"stale, with a backup", []Provider{aged("main", 61*time.Minute), aged("backup", 0)}, "backup"},
		{"down, with a backup", []Provider{down, aged("backup", 0)}, "backup"},
		{"both stale", []Provider{aged("main", 2*time.Hour), aged("backup", 3*time.Hour)}, ""},
		{"another pair", []Provider{other, aged("backup", 0)}, "backup"},
		{"no price", []Provider{free}, ""},
		{"no providers", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rate, err := Rates{Providers: tt.providers, MaxAge: time.Hour}.Rate(t.Context(), "KHR", "USD")
			if rate.Source != tt.want || errors.Is(err, ErrNoRate) != (tt.want == "") {
				t.Errorf("rate from %q, err = %v; want one from %q", rate.Source, err, tt.want)
			}
		})
	}
}

func TestOfflineRates(t *testing.T) {
	t.Parallel()
	static, err := Offline()
	if err != nil {
		t.Fatal(err)
	}
	rates := Rates{Providers: []Provider{static}, MaxAge: time.Minute}
	for _, pair := range [][2]string{{"USD", "KHR"}, {"KHR", "USD"}} {
		rate, err := rates.Rate(t.Context(), pair[0], pair[1])
		if err != nil || rate.Base != "USD" || rate.Quote != "KHR" {
			t.Errorf("%v: rate = %+v, %v; want USD/KHR", pair, rate, err)
		}
	}
	if _, err := rates.Rate(t.Context(), "USD", "EUR"); !errors.Is(err, ErrNoRate) {
		t.Errorf("USD/EUR: err = %v, want ErrNoRate", err)
	}
}
