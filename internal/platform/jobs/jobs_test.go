package jobs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/jobs/jobsdb"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), postgresURL, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func newTestJob(run func(ctx context.Context) (any, error)) Job {
	return Job{Name: "job-" + uuid.NewString(), Every: 24 * time.Hour, At: 2 * time.Hour, Timeout: time.Minute, Run: run}
}

func newTestRunner(pool *pgxpool.Pool, jobs ...Job) *Runner {
	r := NewRunner(pool, slog.New(slog.DiscardHandler), jobs...)
	r.check, r.poll = 50*time.Millisecond, 50*time.Millisecond
	return r
}

type run struct {
	Status  jobsdb.JobStatus
	Summary string
	Error   string
}

func history(t *testing.T, pool *pgxpool.Pool, job string) []run {
	t.Helper()
	rows, _ := pool.Query(context.Background(), `SELECT status, coalesce(summary::text, ''), error FROM job_runs WHERE job = $1 ORDER BY id`, job)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[run])
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	return out
}

func wantStatuses(t *testing.T, pool *pgxpool.Pool, job string, want ...jobsdb.JobStatus) []run {
	t.Helper()
	got := history(t, pool, job)
	ok := len(got) == len(want)
	for i := range got {
		ok = ok && got[i].Status == want[i]
	}
	if !ok {
		t.Fatalf("runs = %+v, want %v", got, want)
	}
	return got
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestSlots(t *testing.T) {
	t.Parallel()
	daily := Job{Every: 24 * time.Hour, At: 2 * time.Hour}
	often := Job{Every: 15 * time.Second, At: 2 * time.Hour}
	tests := []struct {
		name            string
		job             Job
		now, slot, next string
	}{
		{"before", daily, "2026-11-13T01:59:59Z", "2026-11-12T02:00:00Z", "2026-11-13T02:00:00Z"},
		{"on time", daily, "2026-11-13T02:00:00Z", "2026-11-13T02:00:00Z", "2026-11-14T02:00:00Z"},
		{"after", daily, "2026-11-13T23:30:00Z", "2026-11-13T02:00:00Z", "2026-11-14T02:00:00Z"},
		{"another time zone", daily, "2026-11-13T08:30:00+07:00", "2026-11-12T02:00:00Z", "2026-11-13T02:00:00Z"},
		{"every few seconds", often, "2026-11-13T10:00:07Z", "2026-11-13T10:00:00Z", "2026-11-13T10:00:15Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.job.slot(at(tt.now)); !got.Equal(at(tt.slot)) {
				t.Errorf("slot = %s, want %s", got, tt.slot)
			}
			if got := tt.job.next(at(tt.now)); !got.Equal(at(tt.next)) {
				t.Errorf("next = %s, want %s", got, tt.next)
			}
		})
	}
}

func TestMissedRunHappensOnce(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	var ran atomic.Int32
	j := newTestJob(func(context.Context) (any, error) { return map[string]int32{"n": ran.Add(1)}, nil })
	copies := []*Runner{newTestRunner(pool, j), newTestRunner(pool, j), newTestRunner(pool, j)}

	poll := func(now time.Time) {
		t.Helper()
		var wg sync.WaitGroup
		for _, r := range copies {
			for range 3 {
				wg.Go(func() {
					if err := r.runIfDue(t.Context(), j, now); err != nil {
						t.Errorf("run if due: %v", err)
					}
				})
			}
		}
		wg.Wait()
	}

	future := time.Now().Add(365 * 24 * time.Hour)
	poll(future)
	if n := ran.Load(); n != 1 {
		t.Fatalf("ran %d times the first time, want 1", n)
	}
	slot := j.slot(future)
	if _, err := copies[1].run(t.Context(), j, &slot); !errors.Is(err, errNotDue) {
		t.Errorf("a copy that checked just before the first one finished: err = %v, want errNotDue", err)
	}
	poll(future.Add(time.Minute))
	if n := ran.Load(); n != 1 {
		t.Errorf("ran %d times for one slot, want 1", n)
	}
	poll(future.Add(10 * 24 * time.Hour))
	if n := ran.Load(); n != 2 {
		t.Errorf("ran %d times after ten missed days, want 2", n)
	}
	got := wantStatuses(t, pool, j.Name, jobsdb.JobStatusSucceeded, jobsdb.JobStatusSucceeded)
	if got[1].Summary != `{"n": 2}` {
		t.Errorf("summary = %s, want what the job returned", got[1].Summary)
	}
}

func TestFailures(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	tests := []struct {
		name string
		run  func(ctx context.Context) (any, error)
		want string
	}{
		{"error", func(context.Context) (any, error) { return nil, errors.New("disk full") }, "disk full"},
		{"panic", func(context.Context) (any, error) { panic("boom") }, "panic: boom"},
		{"too slow", func(ctx context.Context) (any, error) { <-ctx.Done(); return nil, ctx.Err() }, "context deadline exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			j := newTestJob(tt.run)
			j.Timeout = 100 * time.Millisecond
			r := newTestRunner(pool, j)
			for range maxAttempts + 2 {
				r.runIfDue(t.Context(), j, time.Now())
			}
			failed := jobsdb.JobStatusFailed
			for _, got := range wantStatuses(t, pool, j.Name, failed, failed, failed) {
				if got.Error != tt.want {
					t.Errorf("error = %q, want %q", got.Error, tt.want)
				}
			}
			if late := r.overdue(j); late != 0 {
				t.Errorf("overdue by %v seconds before the next slot, want 0", late)
			}
		})
	}
}

func TestRetryAfterFailure(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	tries := 0
	j := newTestJob(func(context.Context) (any, error) {
		if tries++; tries == 1 {
			return nil, errors.New("not yet")
		}
		return nil, nil
	})
	r := newTestRunner(pool, j)
	for range 4 {
		r.runIfDue(t.Context(), j, time.Now())
	}
	wantStatuses(t, pool, j.Name, jobsdb.JobStatusFailed, jobsdb.JobStatusSucceeded)
}

func TestRunNow(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	started, finish := make(chan struct{}, 10), make(chan struct{})
	j := newTestJob(func(ctx context.Context) (any, error) {
		started <- struct{}{}
		select {
		case <-finish:
			return "done", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	j.Timeout = 10 * time.Second
	byHand, leader := newTestRunner(pool, j), newTestRunner(pool, j)

	result := make(chan error, 1)
	go func() {
		summary, err := byHand.RunNow(t.Context(), j.Name)
		if err == nil && summary != "done" {
			err = errors.New("no summary")
		}
		result <- err
	}()
	receive(t, started, "the job to start")
	if _, err := leader.RunNow(t.Context(), j.Name); !errors.Is(err, ErrRunning) {
		t.Errorf("second run: err = %v, want ErrRunning", err)
	}
	if err := leader.runIfDue(t.Context(), j, time.Now()); err != nil {
		t.Errorf("scheduled run: err = %v, want it to wait", err)
	}
	close(finish)
	if err := <-result; err != nil {
		t.Fatalf("run now: %v", err)
	}
	if err := leader.runIfDue(t.Context(), j, time.Now()); err != nil {
		t.Errorf("after the run by hand: %v", err)
	}
	wantStatuses(t, pool, j.Name, jobsdb.JobStatusSucceeded)

	if _, err := leader.RunNow(t.Context(), "nope"); err == nil || !strings.Contains(err.Error(), j.Name) {
		t.Errorf("unknown job: err = %v, want one that lists the jobs", err)
	}
}

func TestLeftoverRunIsClosed(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	j := newTestJob(func(context.Context) (any, error) { return nil, nil })
	r := newTestRunner(pool, j)
	now := time.Now()
	slot := j.slot(now)
	if _, err := r.q.StartRun(t.Context(), jobsdb.StartRunParams{Job: j.Name, Slot: &slot}); err != nil {
		t.Fatal(err)
	}
	if err := r.runIfDue(t.Context(), j, now); err != nil {
		t.Fatal(err)
	}
	wantStatuses(t, pool, j.Name, jobsdb.JobStatusStopped, jobsdb.JobStatusSucceeded)
}

func TestOverdue(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	j := newTestJob(func(context.Context) (any, error) { return nil, nil })
	r := newTestRunner(pool, j)
	r.since = j.slot(time.Now()).Add(-24 * time.Hour)
	if late := r.overdue(j); late <= 0 {
		t.Errorf("never succeeded since yesterday: overdue by %v seconds, want more than 0", late)
	}
	if _, err := r.RunNow(t.Context(), j.Name); err != nil {
		t.Fatal(err)
	}
	if late := r.overdue(j); late != 0 {
		t.Errorf("after a success: overdue by %v seconds, want 0", late)
	}
}

func TestRetention(t *testing.T) {
	t.Parallel()
	left, calls := int64(2*batchSize+5), 0
	summary, err := Retention(
		Purge{"broken", func(context.Context, int32) (int64, error) { return 0, errors.New("no such table") }},
		Purge{"outbox", func(_ context.Context, limit int32) (int64, error) {
			calls++
			n := min(left, int64(limit))
			left -= n
			return n, nil
		}},
	)(t.Context())
	if err == nil || !strings.Contains(err.Error(), "broken: no such table") {
		t.Errorf("err = %v, want the table that failed", err)
	}
	if got := summary.(map[string]int64)["outbox"]; got != 2*batchSize+5 || calls != 3 || left != 0 {
		t.Errorf("deleted %d in %d batches, %d left; want all of them in 3", got, calls, left)
	}
}
