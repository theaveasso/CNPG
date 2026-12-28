package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/config"
)

func TestExchangeRateSettings(t *testing.T) {
	t.Parallel()
	const primary, fallback = "WALLET_FX_RATES_URL", "WALLET_FX_FALLBACK_URL"
	tests := []struct {
		name      string
		env       map[string]string
		providers []string
		invalid   string
	}{
		{"dev without a URL uses the made-up rate", map[string]string{}, []string{"offline"}, ""},
		{"prod without a URL has no rate", map[string]string{"APP_ENV": "prod"}, nil, ""},
		{"prod over https", map[string]string{"APP_ENV": "prod", primary: "https://a.example/r", fallback: "https://b.example/r"},
			[]string{"a.example", "b.example"}, ""},
		{"dev over http", map[string]string{primary: "http://a.example/r"}, []string{"a.example"}, ""},
		{"prod over http", map[string]string{"APP_ENV": "prod", primary: "http://a.example/r"}, nil, primary + ": must be https in prod"},
		{"prod with an http fallback", map[string]string{"APP_ENV": "prod", primary: "https://a.example/r", fallback: "http://b.example/r"},
			nil, fallback + ": must be https in prod"},
		{"only a fallback", map[string]string{fallback: "https://b.example/r"}, nil, fallback + ": needs " + primary},
		{"not a URL", map[string]string{primary: "a.example"}, nil, primary + ": must be an http or https URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				"WALLET_DATABASE_URL": "x", "WALLET_REDIS_URL": "x", "WALLET_NATS_URL": "x",
				"WALLET_AUTH_PUBLIC_KEY_FILE": "x", "WALLET_TRANSFER_PUBLIC_KEY_FILE": "x",
			}
			for k, v := range tt.env {
				env[k] = v
			}
			cfg, err := loadConfig(config.New(func(key string) (string, bool) { v, ok := env[key]; return v, ok }))
			if tt.invalid != "" {
				if err == nil || !strings.Contains(err.Error(), tt.invalid) {
					t.Errorf("err = %v, want %q", err, tt.invalid)
				}
				return
			}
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
			if !slices.Equal(names, tt.providers) {
				t.Errorf("providers = %v, want %v", names, tt.providers)
			}
		})
	}
}
