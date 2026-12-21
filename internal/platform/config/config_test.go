package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/config"
)

func TestEnvRreportsEveryProblems(t *testing.T) {
	vars := map[string]string{"PORT": "one", "MODE": "fast", "NAME": "   "}
	env := config.New(func(key string) (string, bool) {
		v, ok := vars[key]
		return v, ok
	})

	port := env.Int("PORT", 1000)
	env.OneOf("MODE", "safe", "safe", "strict")
	env.Required("NAME")
	timeout := env.Duration("TIMEOUT", 5*time.Second)

	if port != 1000 || timeout != 5*time.Second {
		t.Errorf("got port %d and timeout %s, want the defaults", port, timeout)
	}
	err := env.Err()
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	for _, key := range []string{"PORT", "MODE", "NAME"} {
		if !strings.Contains(err.Error(), key+":") {
			t.Errorf("error doesn't mention %s:\n%v", key, err)
		}
	}
}
