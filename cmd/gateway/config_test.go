package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var required = map[string]string{
	"GATEWAY_AUTH_PUBLIC_KEY_FILE": "auth.pub.pem",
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
		{"empty is the same as not set", map[string]string{"GATEWAY_USER_LIMIT": "", "GATEWAY_CORS_ORIGINS": "", "GATEWAY_TRUSTED_PROXIES": ""}, ""},
		{"no key", map[string]string{"GATEWAY_AUTH_PUBLIC_KEY_FILE": ""}, "GATEWAY_AUTH_PUBLIC_KEY_FILE: required"},
		{"no requests allowed", map[string]string{"GATEWAY_IP_LIMIT": "0"}, "GATEWAY_IP_LIMIT"},
		{"proxies that are not networks", map[string]string{"GATEWAY_TRUSTED_PROXIES": "nginx"}, "GATEWAY_TRUSTED_PROXIES"},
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
		"GATEWAY_AUTH_URL":    "GATEWAY_AUTH_ADDR",
		"GATEWAY_WEBHOOK_URL": "GATEWAY_WEBHOOK_ADDR",
		"GATEWAY_WALLET_URL":  "GATEWAY_WALLET_HTTP_ADDR",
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
