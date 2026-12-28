package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

func TestEnvRreportsEveryProblems(t *testing.T) {
	vars := map[string]string{"PORT": "one", "MODE": "fast", "NAME": "   ", "DEBUG": "maybe", "TRACE": "true", "RATES": "https://rates.example/%zz?key=SECRET"}
	env := config.New(func(key string) (string, bool) {
		v, ok := vars[key]
		return v, ok
	})

	port := env.Int("PORT", 1000)
	env.OneOf("MODE", "safe", "safe", "strict")
	env.Required("NAME")
	env.Bool("DEBUG", false)
	bad, unset := env.URL("RATES"), env.URL("OTHER")
	trace := env.Bool("TRACE", false)
	timeout := env.Duration("TIMEOUT", 5*time.Second)

	if port != 1000 || timeout != 5*time.Second {
		t.Errorf("got port %d and timeout %s, want the defaults", port, timeout)
	}
	if bad != nil || unset != nil {
		t.Errorf("URLs = %v and %v, want none", bad, unset)
	}
	if !trace {
		t.Error("TRACE = false, want true")
	}
	err := env.Err()
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	for _, key := range []string{"PORT", "MODE", "NAME", "DEBUG", "RATES"} {
		if !strings.Contains(err.Error(), key+":") {
			t.Errorf("error doesn't mention %s:\n%v", key, err)
		}
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("the error shows the key in a URL:\n%v", err)
	}
}

func TestRetired(t *testing.T) {
	log := testkit.Logs(t)
	env := config.New(func(key string) (string, bool) {
		v, ok := map[string]string{"OLD": "x"}[key]
		return v, ok
	})
	env.Retired("OLDER", "NEW")
	if log.Len() > 0 {
		t.Errorf("not set: log = %s", log)
	}
	env.Retired("OLD", "NEW")
	if !strings.Contains(log.String(), "OLD is no longer used") || env.Err() != nil {
		t.Errorf("log = %q, err = %v, want only a warning", log, env.Err())
	}
}
