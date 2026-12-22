package postgres

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	MaxRetryAttempts    = 5
	baseBackoffDuration = 10 * time.Millisecond
)

func Retry(ctx context.Context, fn func() error) error {
	backoff := baseBackoffDuration
	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil || !retryable(err) {
			return err
		}
		if attempt == MaxRetryAttempts {
			return fmt.Errorf("gave up after %d attempts: %w", attempt, err)
		}

		select {
		case <-time.After(rand.N(backoff)):
		case <-ctx.Done():
			return err
		}
		backoff *= 2
	}
}

func retryable(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	switch pgErr.Code {
	case "40001", "40P01":
		return true
	default:
		return false
	}
}
