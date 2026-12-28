package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/outbox"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

const retentionJob = "retention"

func transferJobs(pool *pgxpool.Pool, outboxRetention time.Duration) []jobs.Job {
	return []jobs.Job{{
		Name:    retentionJob,
		Every:   time.Hour,
		Timeout: 10 * time.Minute,
		Run:     jobs.Retention(outbox.Published(pool, outboxRetention), jobs.OldRuns(pool)),
	}}
}

// runJob needs only the database URL, like the wallet's.
func runJob(w io.Writer, name string) error {
	env := config.New(os.LookupEnv)
	url, retention := databaseURL(env), outboxRetention(env)
	if err := env.Err(); err != nil {
		return err
	}
	logger := logging.New(os.Stderr, logging.Options{Service: "transfer", Version: version, Format: "text"})
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := postgres.Open(ctx, postgres.Options{URL: url, MaxConns: 4, Migrations: db.Migrations("transfer")})
	if err != nil {
		return err
	}
	defer pool.Close()
	summary, err := jobs.NewRunner(pool, logger, transferJobs(pool, retention)...).RunNow(ctx, name)
	return errors.Join(err, printSummary(w, summary))
}

func printSummary(w io.Writer, summary any) error {
	deleted, _ := summary.(map[string]int64)
	for _, table := range slices.Sorted(maps.Keys(deleted)) {
		if _, err := fmt.Fprintf(w, "deleted %d from %s\n", deleted[table], table); err != nil {
			return err
		}
	}
	return nil
}
