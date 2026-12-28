package redis_test

import (
	"strings"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/redis"
)

func TestNewClient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		url string
		ok  bool
	}{
		{"redis://localhost:6379/0", true},
		{"redis://:p%40ss%2F@localhost:6379/0", true},
		{"redis://:SECRET%zz@localhost:6379/0", false},
		{"redis://:SECRET#x@localhost:6379/0", false},
		{"redis://:12/SECRET@localhost:6379", false},
		{"SECRET", false},
	}
	for _, tt := range tests {
		c, err := redis.NewClient(tt.url)
		if (err == nil) != tt.ok {
			t.Errorf("%s: err = %v, want valid = %v", tt.url, err, tt.ok)
		}
		if err == nil {
			c.Close()
			continue
		}
		if strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "redis: the URL is not valid") {
			t.Errorf("%s: err = %v, want one about the URL without the password", tt.url, err)
		}
	}
}
