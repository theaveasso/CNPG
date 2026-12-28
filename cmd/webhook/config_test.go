package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/config"
)

var required = map[string]string{
	"WEBHOOK_DATABASE_URL": "postgres://localhost/webhook",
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
		{"empty is the same as not set", map[string]string{"WEBHOOK_TIMEOUT": "", "WEBHOOK_RETRY_SCHEDULE": "", "WEBHOOK_MAX_ENDPOINTS": ""}, ""},
		{"nothing to connect to", map[string]string{"WEBHOOK_DATABASE_URL": ""}, "WEBHOOK_DATABASE_URL: required"},
		{"private addresses in dev", map[string]string{"WEBHOOK_ALLOW_PRIVATE_ADDRESSES": "true"}, ""},
		{"private addresses in prod", map[string]string{"APP_ENV": "prod", "WEBHOOK_ALLOW_PRIVATE_ADDRESSES": "true"}, "WEBHOOK_ALLOW_PRIVATE_ADDRESSES: is for local development"},
		{"slower than the lease", map[string]string{"WEBHOOK_TIMEOUT": "31s"}, "WEBHOOK_TIMEOUT"},
		{"retries that go back in time", map[string]string{"WEBHOOK_RETRY_SCHEDULE": "5s,-1s"}, "WEBHOOK_RETRY_SCHEDULE"},
		{"log deleted before the last retry", map[string]string{"WEBHOOK_RETRY_SCHEDULE": "10h,10h", "WEBHOOK_RETENTION": "20h"}, "WEBHOOK_RETENTION"},
		{"no workers", map[string]string{"WEBHOOK_CONCURRENCY": "0"}, "WEBHOOK_CONCURRENCY"},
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
