package main

import (
	"log/slog"
	"maps"
	"net/url"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func TestRetentionJob(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	owner, err := url.Parse(postgresURL)
	if err != nil {
		t.Fatal(err)
	}
	owner.Path = "/retention"
	app := *owner
	app.User = url.UserPassword("transfer_app", "secret")
	pool, err := postgres.Open(t.Context(), postgres.Options{
		URL: app.String(), OwnerURL: owner.String(), MaxConns: 5, Migrations: db.Migrations("transfer"), Migrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	for _, sql := range []string{
		`INSERT INTO outbox (event_id, subject, payload, created_at, published_at)
		SELECT gen_random_uuid(), 'old', '{}', now() - interval '8 days', now() - interval '8 days' FROM generate_series(1, 2500)`,
		`INSERT INTO outbox (event_id, subject, payload, created_at, published_at)
		VALUES (gen_random_uuid(), 'recent', '{}', now() - interval '6 days', now() - interval '6 days'),
			(gen_random_uuid(), 'stuck', '{}', now() - interval '30 days', NULL)`,
		`INSERT INTO job_runs (job, status, started_at, finished_at)
		VALUES ('old', 'failed', now() - interval '91 days', now() - interval '91 days'), ('recent', 'failed', now(), now())`,
	} {
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	runner := jobs.NewRunner(pool, slog.New(slog.DiscardHandler), transferJobs(pool, 7*24*time.Hour)...)
	for i, want := range []map[string]int64{{"outbox": 2500, "job_runs": 1}, {"outbox": 0, "job_runs": 0}} {
		summary, err := runner.RunNow(t.Context(), retentionJob)
		if err != nil {
			t.Fatal(err)
		}
		if got := summary.(map[string]int64); !maps.Equal(got, want) {
			t.Errorf("run %d deleted %v, want %v", i+1, got, want)
		}
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM outbox WHERE subject IN ('recent', 'stuck')`:               2,
		`SELECT count(*) FROM job_runs WHERE job = 'recent'`:                             1,
		`SELECT count(*) FROM job_runs WHERE job = 'retention' AND status = 'succeeded'`: 2,
	} {
		var got int
		if err := pool.QueryRow(t.Context(), query).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %d, %v; want %d", query, got, err, want)
		}
	}
}
