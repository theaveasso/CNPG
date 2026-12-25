package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/platform/outbox/outboxdb"
)

const (
	batchSize    = 100
	pollInterval = 500 * time.Millisecond
)

type Relay struct {
	pool   *pgxpool.Pool
	q      *outboxdb.Queries
	js     jetstream.JetStream
	logger *slog.Logger
}

func NewRelay(pool *pgxpool.Pool, js jetstream.JetStream, logger *slog.Logger) *Relay {
	return &Relay{pool: pool, q: outboxdb.New(pool), js: js, logger: logger}
}

func (r *Relay) Run(ctx context.Context) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		n, err := r.PublishBatch(ctx)
		if err != nil && ctx.Err() == nil {
			r.logger.Warn("outbox relay: will retry", "err", err)
		}
		if n == batchSize {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Relay) PublishBatch(ctx context.Context) (int, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("outbox: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	q := r.q.WithTx(tx)

	rows, err := q.LockUnpublished(ctx, batchSize)
	if err != nil {
		return 0, fmt.Errorf("outbox: read: %w", err)
	}

	seqs, pubErr := r.publish(ctx, rows)
	if len(seqs) == 0 {
		return 0, pubErr
	}

	if err := q.MarkPublished(ctx, seqs); err != nil {
		return 0, fmt.Errorf("outbox: mark published: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("outbox: commit: %w", err)
	}
	return len(seqs), pubErr
}

func (r *Relay) publish(ctx context.Context, rows []outboxdb.LockUnpublishedRow) ([]int64, error) {
	var seqs []int64
	for _, row := range rows {
		_, err := r.js.Publish(ctx, row.Subject, row.Payload, jetstream.WithMsgID(row.EventID.String()))
		if err != nil {
			return seqs, fmt.Errorf("outbox: publish %s: %w", row.EventID, err)
		}
		seqs = append(seqs, row.Seq)
	}
	return seqs, nil
}
