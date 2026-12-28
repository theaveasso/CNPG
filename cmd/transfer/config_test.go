package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var required = map[string]string{
	"TRANSFER_DATABASE_URL":         "postgres://localhost/transfer",
	"TRANSFER_NATS_URL":             "nats://localhost:4222",
	"TRANSFER_AUTH_PUBLIC_KEY_FILE": "auth.pub.pem",
	"TRANSFER_PRIVATE_KEY_FILE":     "transfer.pem",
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
		{"empty is the same as not set", map[string]string{"TRANSFER_RISK_MAX_AMOUNT": "", "TRANSFER_RISK_USD_RATES": "", "TRANSFER_REVIEW_TIMEOUT": ""}, ""},
		{"nothing to connect to", map[string]string{"TRANSFER_DATABASE_URL": ""}, "TRANSFER_DATABASE_URL: required"},
		{"no transfers allowed", map[string]string{"TRANSFER_RISK_MAX_COUNT": "0"}, "TRANSFER_RISK_*"},
		{"rates that are not rates", map[string]string{"TRANSFER_RISK_USD_RATES": "KHR"}, "TRANSFER_RISK_USD_RATES"},
		{"no time to review", map[string]string{"TRANSFER_REVIEW_TIMEOUT": "0s"}, "TRANSFER_REVIEW_TIMEOUT"},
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

func TestRetiredSettings(t *testing.T) {
	for old, now := range map[string]string{
		"TRANSFER_REVIEWERS": "make grant-role",
	} {
		log := testkit.Logs(t)
		if _, err := load(map[string]string{old: "something"}); err != nil {
			t.Errorf("%s: %v, want it to start with only a warning", old, err)
		}
		if got := log.String(); !strings.Contains(got, old+" is no longer used") || !strings.Contains(got, now) {
			t.Errorf("%s: log = %q, want a warning that names %s", old, got, now)
		}
	}
}
