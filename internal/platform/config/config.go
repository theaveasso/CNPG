package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Env struct {
	lookup   func(key string) (string, bool)
	problems []string
}

func New(lookup func(key string) (string, bool)) *Env {
	return &Env{lookup: lookup}
}

func Parse[T any](e *Env, key string, def T, parse func(string) (T, error)) T {
	v, ok := e.get(key)
	if !ok {
		return def
	}
	x, err := parse(v)
	if err != nil {
		e.Invalid(key, fmt.Sprintf("invalid value %q", v))
		return def
	}
	return x
}

func (e *Env) Err() error {
	if len(e.problems) == 0 {
		return nil
	}
	return errors.New("invalid configurations:\n " + strings.Join(e.problems, "\n "))
}

func (e *Env) Invalid(key, problem string) {
	e.problems = append(e.problems, key+": "+problem)
}

func (e *Env) String(key, def string) string {
	if v, ok := e.get(key); ok {
		return v
	}
	return def
}

func (e *Env) OneOf(key, def string, allowed ...string) string {
	v := e.String(key, def)
	if !slices.Contains(allowed, v) {
		e.Invalid(key, fmt.Sprintf("%q is not one of %s", v, strings.Join(allowed, ", ")))
	}
	return v
}

func (e *Env) Duration(key string, def time.Duration) time.Duration {
	return Parse(e, key, def, time.ParseDuration)
}

func (e *Env) Required(key string) string {
	v, ok := e.get(key)
	if !ok {
		e.Invalid(key, "required, but not set")
	}
	return v
}

func (e *Env) Int(key string, def int) int {
	return Parse(e, key, def, strconv.Atoi)
}

func (e *Env) Bool(key string, def bool) bool {
	return Parse(e, key, def, strconv.ParseBool)
}

// URL is nil when it isn't set. The value can have a password or an API key in it, so the
// problem doesn't show it.
func (e *Env) URL(key string) *url.URL {
	v, ok := e.get(key)
	if !ok {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil {
		e.Invalid(key, "not a valid URL. A % that is part of the text must be written as %25")
		return nil
	}
	return u
}

// Retired says that a variable no longer does anything, instead of quietly ignoring it.
func (e *Env) Retired(key, instead string) {
	if _, ok := e.get(key); ok {
		slog.Warn(key+" is no longer used", "instead", instead)
	}
}

func (e *Env) get(key string) (string, bool) {
	v, _ := e.lookup(key)
	v = strings.TrimSpace(v)
	return v, v != ""
}
