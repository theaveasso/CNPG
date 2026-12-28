package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/config"
)

var required = map[string]string{
	"WALLET_DATABASE_URL":             "postgres://localhost/wallet",
	"WALLET_REDIS_URL":                "redis://localhost:6379",
	"WALLET_NATS_URL":                 "nats://localhost:4222",
	"WALLET_AUTH_PUBLIC_KEY_FILE":     "auth.pub.pem",
	"WALLET_TRANSFER_PUBLIC_KEY_FILE": "transfer.pub.pem",
}

func load(vars map[string]string) (Config, error) {
	all := maps.Clone(required)
	maps.Copy(all, vars)
	return loadConfig(config.New(func(key string) (string, bool) {
		v, ok := all[key]
		return v, ok
	}))
}

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name string
		vars map[string]string
		want string
	}{
		{"defaults", map[string]string{}, ""},
		{"defaults in prod", map[string]string{"APP_ENV": "prod"}, ""},
		{"empty is the same as not set", map[string]string{"WALLET_FX_RATES_URL": "", "WALLET_DB_MAX_CONNS": "", "WALLET_DRAIN_DELAY": ""}, ""},
		{"nothing to connect to", map[string]string{"WALLET_DATABASE_URL": ""}, "WALLET_DATABASE_URL: required"},
		{"rates over http in dev", map[string]string{"WALLET_FX_RATES_URL": "http://rates.example"}, ""},
		{"rates over http in prod", map[string]string{"APP_ENV": "prod", "WALLET_FX_RATES_URL": "http://rates.example"}, "WALLET_FX_RATES_URL: must be https in prod"},
		{"fallback over http in prod", map[string]string{"APP_ENV": "prod", "WALLET_FX_RATES_URL": "https://rates.example", "WALLET_FX_FALLBACK_URL": "http://other.example"}, "WALLET_FX_FALLBACK_URL: must be https in prod"},
		{"rates over https in prod", map[string]string{"APP_ENV": "prod", "WALLET_FX_RATES_URL": "https://rates.example", "WALLET_FX_FALLBACK_URL": "https://other.example"}, ""},
		{"rates URL with a mistake and a key", map[string]string{"WALLET_FX_RATES_URL": "https://rates.example/%zz?key=SECRET"}, "WALLET_FX_RATES_URL: not a valid URL"},
		{"rates URL without a host", map[string]string{"WALLET_FX_RATES_URL": "rates.example"}, "WALLET_FX_RATES_URL: must be an http or https URL"},
		{"only a fallback", map[string]string{"WALLET_FX_FALLBACK_URL": "https://other.example"}, "needs WALLET_FX_RATES_URL"},
		{"spread too big", map[string]string{"WALLET_FX_SPREAD_BPS": "1001"}, "WALLET_FX_SPREAD_BPS"},
		{"no reports", map[string]string{"WALLET_DB_REPORT_CONNS": "0"}, "WALLET_DB_REPORT_CONNS"},
		{"events deleted too soon", map[string]string{"WALLET_OUTBOX_RETENTION": "1m"}, "WALLET_OUTBOX_RETENTION"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(tt.vars)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("err = %v, want one with %q", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "SECRET") {
				t.Errorf("err = %v, want no secrets in it", err)
			}
		})
	}
}

func TestExchangeRateProviders(t *testing.T) {
	t.Parallel()
	const primary, fallback = "WALLET_FX_RATES_URL", "WALLET_FX_FALLBACK_URL"
	tests := []struct {
		name string
		vars map[string]string
		want []string
	}{
		{"dev without a URL uses the made-up rate", map[string]string{}, []string{"offline"}},
		{"prod without a URL has no rate", map[string]string{"APP_ENV": "prod"}, nil},
		{"prod", map[string]string{"APP_ENV": "prod", primary: "https://a.example/r", fallback: "https://b.example/r"}, []string{"a.example", "b.example"}},
		{"dev", map[string]string{primary: "http://a.example/r"}, []string{"a.example"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := load(tt.vars)
			if err != nil {
				t.Fatal(err)
			}
			providers, err := fxProviders(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, p := range providers {
				names = append(names, p.Name())
			}
			if !slices.Equal(names, tt.want) {
				t.Errorf("providers = %v, want %v", names, tt.want)
			}
		})
	}
}
