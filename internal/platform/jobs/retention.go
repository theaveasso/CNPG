package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/jobs/jobsdb"
)

const (
	batchSize  = 1000
	batchPause = 20 * time.Millisecond
	keepRuns   = 90 * 24 * time.Hour
)

// A Purge deletes finished rows from one table, at most limit at a time.
type Purge struct {
	Table  string
	Delete func(ctx context.Context, limit int32) (int64, error)
}

// Retention deletes in small batches, so no statement holds its locks for long. A table that
// fails doesn't stop the others. The summary is how many rows went from each table.
func Retention(purges ...Purge) func(ctx context.Context) (any, error) {
	return func(ctx context.Context) (any, error) {
		deleted := make(map[string]int64, len(purges))
		var errs []error
		for _, p := range purges {
			n, err := deleteAll(ctx, p)
			deleted[p.Table] = n
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p.Table, err))
			}
		}
		return deleted, errors.Join(errs...)
	}
}

func deleteAll(ctx context.Context, p Purge) (total int64, err error) {
	for {
		n, err := p.Delete(ctx, batchSize)
		total += n
		if err != nil || n < batchSize {
			return total, err
		}
		sleep(ctx, batchPause)
	}
}

// OldRuns is the jobs' own history, after 90 days.
func OldRuns(pool *pgxpool.Pool) Purge {
	q := jobsdb.New(pool)
	return Purge{Table: "job_runs", Delete: func(ctx context.Context, limit int32) (int64, error) {
		return q.DeleteOldRuns(ctx, jobsdb.DeleteOldRunsParams{OlderThanSeconds: keepRuns.Seconds(), BatchSize: limit})
	}}
}
