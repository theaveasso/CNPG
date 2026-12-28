package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/config"
)

var required = map[string]string{
	"AUTH_DATABASE_URL":     "postgres://localhost/auth",
	"AUTH_PRIVATE_KEY_FILE": "auth.pem",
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
		{"empty is the same as not set", map[string]string{"AUTH_ACCESS_TOKEN_TTL": "", "AUTH_LOGIN_ACCOUNT_FAILURES": ""}, ""},
		{"no key", map[string]string{"AUTH_PRIVATE_KEY_FILE": ""}, "AUTH_PRIVATE_KEY_FILE: required"},
		{"access tokens that last too long", map[string]string{"AUTH_ACCESS_TOKEN_TTL": "2h"}, "AUTH_ACCESS_TOKEN_TTL"},
		{"refresh tokens that end first", map[string]string{"AUTH_REFRESH_TOKEN_TTL": "10m"}, "AUTH_REFRESH_TOKEN_TTL"},
		{"nobody may sign in", map[string]string{"AUTH_LOGIN_ACCOUNT_FAILURES": "0"}, "AUTH_LOGIN_ACCOUNT_FAILURES"},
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
