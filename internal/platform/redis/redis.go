package redis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

func NewClient(url string) (*goredis.Client, error) {
	opts, err := goredis.ParseURL(url)
	if err != nil {
		// The error would show parts of it, and the password can be one of them.
		return nil, errors.New("redis: the URL is not valid. It looks like redis://:password@localhost:6379/0, and in the password, characters like @, / and % must be escaped")
	}

	opts.DialTimeout = 500 * time.Millisecond
	opts.ReadTimeout = 200 * time.Millisecond
	opts.WriteTimeout = 200 * time.Millisecond
	opts.DialerRetries = 1
	opts.MaxRetries = -1
	goredis.SetLogger(logger{})

	return goredis.NewClient(opts), nil
}

type logger struct{}

func (logger) Printf(ctx context.Context, format string, v ...any) {
	slog.DebugContext(ctx, fmt.Sprintf(format, v...), "component", "go-redis")
}
