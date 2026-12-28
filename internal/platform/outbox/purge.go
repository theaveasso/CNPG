package outbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/outbox/outboxdb"
)

// Published is the events that were published longer ago than keep.
func Published(pool *pgxpool.Pool, keep time.Duration) jobs.Purge {
	q := outboxdb.New(pool)
	return jobs.Purge{Table: "outbox", Delete: func(ctx context.Context, limit int32) (int64, error) {
		return q.DeletePublished(ctx, outboxdb.DeletePublishedParams{OlderThanSeconds: keep.Seconds(), BatchSize: limit})
	}}
}
