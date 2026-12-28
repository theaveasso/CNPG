package transfer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
)

const (
	recoverInterval = 10 * time.Second
	idleSeconds     = 30
	recoverBatch    = 50
)

func (s *Service) Recover(ctx context.Context) {
	ticker := time.NewTicker(recoverInterval)
	defer ticker.Stop()

	for {
		if err := s.recoverBatch(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "recover transfers", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) recoverBatch(ctx context.Context) error {
	rows, err := s.q.ListUnfinished(ctx, transferdb.ListUnfinishedParams{IdleSeconds: idleSeconds, BatchSize: recoverBatch})
	if err != nil {
		return fmt.Errorf("list unfinished transfers: %w", err)
	}
	for _, row := range rows {
		id, ctx := row.ID, telemetry.Extract(ctx, row.TraceContext)
		t, err := s.resume(ctx, id)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, idempotency.ErrInProgress):
		case err != nil:
			slog.WarnContext(ctx, "transfer still unfinished, will retry", "id", id, "err", err)
		default:
			slog.InfoContext(ctx, "transfer recovered", "id", id, "status", t.Status)
		}
	}
	return nil
}
