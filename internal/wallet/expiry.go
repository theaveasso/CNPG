package wallet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

const (
	expiryInterval = 5 * time.Second
	expiryBatch    = 100
)

func (s *Store) ExpireHolds(ctx context.Context) {
	ticker := time.NewTicker(expiryInterval)
	defer ticker.Stop()

	for {
		n, err := s.expireBatch(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "expire holds", "err", err)
		}
		if err == nil && n == expiryBatch {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Store) expireBatch(ctx context.Context) (int, error) {
	ids, err := s.q.ListExpiredHolds(ctx, expiryBatch)
	if err != nil {
		return 0, fmt.Errorf("list expired holds: %w", err)
	}
	released := 0
	for _, id := range ids {
		_, err := s.ReleaseHold(ctx, id)
		switch {
		case ctx.Err() != nil:
			return released, ctx.Err()
		case errors.Is(err, ErrHoldSettled):
		case err != nil:
			slog.WarnContext(ctx, "expire hold, will retry", "id", id, "err", err)
		default:
			released++
			slog.InfoContext(ctx, "hold expired", "id", id)
		}
	}
	return released, nil
}
