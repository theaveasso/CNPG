// Package jobs runs scheduled work once, however many copies of a service there are,
// and records every run in the job_runs table.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/theaveasso/cnpg/internal/platform/jobs/jobsdb"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
)

const (
	pollInterval = time.Minute // also the wait between two tries of the same slot
	maxAttempts  = 3
)

var (
	ErrRunning = errors.New("the job is already running")

	errNotDue = errors.New("another copy ran it first")

	tracer = otel.Tracer("github.com/theaveasso/cnpg/internal/platform/jobs")

	// The label is name, because Prometheus has its own label called job.
	runs = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "job_runs_total",
		Help: "Runs of scheduled jobs, by name and how they ended.",
	}, []string{"name", "status"})
)

type Job struct {
	Name    string
	Every   time.Duration
	At      time.Duration // how far into each period, counted from midnight UTC: 2h, once a day, is 02:00
	Timeout time.Duration
	// Run does the work and returns what it found, for the job's history. The same slot can
	// run again after a failure, so it must be safe to repeat.
	Run func(ctx context.Context) (summary any, err error)
}

// slot is the last moment the job was due, at t or before. Every copy gets the same answer.
func (j Job) slot(t time.Time) time.Time {
	return t.UTC().Add(-j.At).Truncate(j.Every).Add(j.At)
}

func (j Job) next(t time.Time) time.Time {
	return j.slot(t).Add(j.Every)
}

type Runner struct {
	pool   *pgxpool.Pool
	q      *jobsdb.Queries
	logger *slog.Logger
	jobs   []Job
	since  time.Time
	poll   time.Duration
	check  time.Duration
}

func NewRunner(pool *pgxpool.Pool, logger *slog.Logger, jobs ...Job) *Runner {
	for _, j := range jobs {
		// From zero, so the first failure already counts as an increase.
		for _, status := range []jobsdb.JobStatus{jobsdb.JobStatusSucceeded, jobsdb.JobStatusFailed, jobsdb.JobStatusStopped} {
			runs.WithLabelValues(j.Name, string(status))
		}
	}
	return &Runner{
		pool: pool, q: jobsdb.New(pool), logger: logger, jobs: jobs,
		since: time.Now(), poll: pollInterval, check: checkInterval,
	}
}

// Run starts each job when it is due, until ctx ends. Only the leader calls it.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, j := range r.jobs {
		wg.Go(func() { r.schedule(ctx, j) })
	}
	wg.Wait()
}

func (r *Runner) schedule(ctx context.Context, j Job) {
	for ctx.Err() == nil {
		if err := r.runIfDue(ctx, j, time.Now()); err != nil && ctx.Err() == nil {
			r.logger.WarnContext(ctx, "job: will retry", "job", j.Name, "err", err)
		}
		sleep(ctx, min(time.Until(j.next(time.Now())), r.poll))
	}
}

// runIfDue asks the database whether the last slot was run, so one missed while every copy
// was down runs now. Slots before it are not made up for.
func (r *Runner) runIfDue(ctx context.Context, j Job, now time.Time) error {
	slot := j.slot(now)
	due, err := r.q.IsDue(ctx, jobsdb.IsDueParams{Job: j.Name, Slot: slot, MaxAttempts: maxAttempts})
	if err != nil {
		return fmt.Errorf("is it due: %w", err)
	}
	if !due {
		return nil
	}
	_, err = r.run(ctx, j, &slot)
	if errors.Is(err, ErrRunning) || errors.Is(err, errNotDue) {
		return nil
	}
	return err
}

// RunNow runs a job right away, on any copy or from the command line.
func (r *Runner) RunNow(ctx context.Context, name string) (summary any, err error) {
	var names []string
	for _, j := range r.jobs {
		if j.Name == name {
			return r.run(ctx, j, nil)
		}
		names = append(names, j.Name)
	}
	slices.Sort(names)
	return nil, fmt.Errorf("no job called %q, only: %s", name, strings.Join(names, ", "))
}

// run holds a lock of the job's own, so two runs never overlap, whoever starts them.
func (r *Runner) run(ctx context.Context, j Job, slot *time.Time) (any, error) {
	s, err := openSession(ctx, r.pool, r.check)
	if err != nil {
		return nil, err
	}
	defer s.close(ctx)
	locked, err := s.tryLock(ctx, "job:"+j.Name)
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, ErrRunning
	}
	id, err := r.start(ctx, j, slot)
	if err != nil {
		return nil, err
	}

	began := time.Now()
	var summary any
	var runErr error
	lost := s.guard(ctx, func(ctx context.Context) { summary, runErr = r.execute(ctx, j) })

	status := jobsdb.JobStatusSucceeded
	switch {
	case runErr == nil:
	case lost != nil:
		status, runErr = jobsdb.JobStatusStopped, lost
	case ctx.Err() != nil:
		status, runErr = jobsdb.JobStatusStopped, fmt.Errorf("asked to stop: %w", context.Cause(ctx))
	default:
		status = jobsdb.JobStatusFailed
	}
	runs.WithLabelValues(j.Name, string(status)).Inc()
	log := r.logger.With("job", j.Name, "run", id, "took", time.Since(began).Round(time.Millisecond))
	switch status {
	case jobsdb.JobStatusFailed:
		log.ErrorContext(ctx, "job failed", "err", runErr)
	case jobsdb.JobStatusStopped:
		log.WarnContext(ctx, "job stopped, the next leader runs it again", "err", runErr)
	default:
		log.InfoContext(ctx, "job succeeded")
	}
	if err := r.finish(ctx, id, status, summary, runErr); err != nil {
		return summary, errors.Join(runErr, err)
	}
	return summary, runErr
}

// start records the run. With the job's lock held, a run still marked as running was cut off.
func (r *Runner) start(ctx context.Context, j Job, slot *time.Time) (id int64, err error) {
	err = postgres.InTxRetry(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if _, err := q.StopLeftovers(ctx, j.Name); err != nil {
			return fmt.Errorf("stop leftover runs: %w", err)
		}
		if slot != nil {
			due, err := q.IsDue(ctx, jobsdb.IsDueParams{Job: j.Name, Slot: *slot, MaxAttempts: maxAttempts})
			if err != nil {
				return fmt.Errorf("is it due: %w", err)
			}
			if !due {
				return errNotDue
			}
		}
		id, err = q.StartRun(ctx, jobsdb.StartRunParams{Job: j.Name, Slot: slot})
		if err != nil {
			return fmt.Errorf("record the run: %w", err)
		}
		return nil
	})
	return id, err
}

func (r *Runner) execute(ctx context.Context, j Job) (summary any, err error) {
	ctx, cancel := context.WithTimeout(ctx, j.Timeout)
	defer cancel()
	ctx, span := tracer.Start(ctx, "job "+j.Name)
	defer span.End()
	defer func() {
		if v := recover(); v != nil {
			r.logger.ErrorContext(ctx, "job panicked", "job", j.Name, "panic", v, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", v)
		}
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
	}()
	return j.Run(ctx)
}

// finish works even when ctx has ended, so the history says how the run did.
func (r *Runner) finish(ctx context.Context, id int64, status jobsdb.JobStatus, summary any, runErr error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	p := jobsdb.FinishRunParams{ID: id, Status: status}
	if runErr != nil {
		p.Error = runErr.Error()
	}
	if summary != nil {
		var err error
		if p.Summary, err = json.Marshal(summary); err != nil {
			return fmt.Errorf("encode the summary of run %d: %w", id, err)
		}
	}
	if _, err := r.q.FinishRun(ctx, p); err != nil {
		return fmt.Errorf("record the end of run %d: %w", id, err)
	}
	return nil
}

// RegisterMetrics reports how late each job is. It reads the database, so every copy says
// the same, whoever leads.
func (r *Runner) RegisterMetrics() {
	for _, j := range r.jobs {
		promauto.NewGaugeFunc(prometheus.GaugeOpts{
			Name:        "job_overdue_seconds",
			Help:        "How long ago the job should have succeeded again. 0 when it is on time.",
			ConstLabels: prometheus.Labels{"name": j.Name},
		}, func() float64 { return r.overdue(j) })
	}
}

func (r *Runner) overdue(j Job) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	last, err := r.q.LastSuccess(ctx, j.Name)
	if err != nil {
		return math.NaN()
	}
	if last.Unix() == 0 {
		last = r.since
	}
	return max(0, time.Since(j.next(last)).Seconds())
}
