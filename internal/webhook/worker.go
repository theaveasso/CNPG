package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/webhook/signature"
	"github.com/theaveasso/cnpg/internal/webhook/webhookdb"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	// MaxTimeout leaves time to save the result before the lease ends.
	MaxTimeout = 30 * time.Second

	lease         = time.Minute
	recordTimeout = 10 * time.Second
	pollInterval  = time.Second
	pruneInterval = time.Hour
	pruneBatch    = 1000

	// A quiet endpoint isn't disabled for one or two bad answers a long time apart.
	minFailures = 5
)

// Schedule is the wait before each retry. All of it is longer than the default DisableAfter,
// so an endpoint that is down is disabled before it uses up the retries of any delivery.
var Schedule = []time.Duration{
	5 * time.Second, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour, 10 * time.Hour, 10 * time.Hour,
}

type WorkerOptions struct {
	Schedule     []time.Duration
	Concurrency  int           // deliveries at once
	PerEndpoint  int           // of those, to one endpoint
	DisableAfter time.Duration // how long every attempt has to fail
	Retention    time.Duration // how long the delivery log is kept
}

type Worker struct {
	pool   *pgxpool.Pool
	q      *webhookdb.Queries
	client *http.Client
	sealer *Sealer
	logger *slog.Logger
	opts   WorkerOptions
	wake   chan struct{}
}

func NewWorker(pool *pgxpool.Pool, client *http.Client, sealer *Sealer, logger *slog.Logger, opts WorkerOptions) *Worker {
	return &Worker{
		pool: pool, q: webhookdb.New(pool), client: client, sealer: sealer, logger: logger, opts: opts,
		wake: make(chan struct{}, 1),
	}
}

// Wake makes Run look for work now instead of at its next tick.
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run sends deliveries until ctx ends, and then finishes the ones it started. Each one has
// its own slot, so a slow receiver never holds up a batch.
func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()

	slots := make(chan struct{}, w.opts.Concurrency)
	for ctx.Err() == nil {
		due, err := w.claim(ctx, cap(slots)-len(slots))
		if err != nil && ctx.Err() == nil {
			w.logger.WarnContext(ctx, "claim webhook deliveries", "err", err)
		}
		for _, d := range due {
			slots <- struct{}{}
			wg.Go(func() {
				defer w.Wake()
				defer func() { <-slots }()
				w.deliver(context.WithoutCancel(ctx), d)
			})
		}
		select {
		case <-ctx.Done():
		case <-w.wake:
		case <-ticker.C:
		}
	}
}

func (w *Worker) claim(ctx context.Context, n int) ([]webhookdb.ClaimDueRow, error) {
	if n == 0 {
		return nil, nil
	}
	return w.q.ClaimDue(ctx, webhookdb.ClaimDueParams{
		BatchSize: int64(n), PerEndpoint: int64(w.opts.PerEndpoint), LeaseSeconds: lease.Seconds(),
	})
}

type attempt struct {
	status   int // 0 without an answer
	err      error
	reason   string // err, in words for the endpoint's owner
	duration time.Duration
}

func (w *Worker) deliver(ctx context.Context, d webhookdb.ClaimDueRow) {
	ctx, span := tracer.Start(telemetry.Extract(ctx, d.TraceContext), "deliver "+d.EventType,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("webhook.delivery_id", d.ID.String())))
	defer span.End()
	logger := w.logger.With("delivery", d.ID, "endpoint", d.EndpointID, "event_type", d.EventType, "attempt", d.Attempts+1)

	// Not the receiver's fault, so it doesn't count as an attempt. It is tried again when the lease ends.
	secrets, err := w.openSecrets(d)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		logger.ErrorContext(ctx, "webhook not signed", "err", err)
		return
	}

	a := w.send(ctx, d, secrets)
	attemptDuration.Observe(a.duration.Seconds())
	span.SetAttributes(attribute.Int("http.response.status_code", a.status))
	if a.err != nil {
		span.SetStatus(codes.Error, a.err.Error())
	}

	recordCtx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	o, err := w.record(recordCtx, d, a)
	if err != nil {
		logger.ErrorContext(ctx, "save webhook attempt", "err", err)
		return
	}
	if o.result == "" {
		logger.WarnContext(ctx, "webhook attempt not saved: the endpoint is gone, or another worker took over")
		return
	}
	attemptsTotal.WithLabelValues(o.result).Inc()
	if a.err == nil {
		logger.InfoContext(ctx, "webhook delivered", "status", a.status, "duration", a.duration)
		return
	}
	logger.WarnContext(ctx, "webhook failed", "result", o.result, "retry_in", o.retryIn, "status", a.status, "err", a.err)
	if o.disabled != "" {
		endpointsDisabled.Inc()
		logger.WarnContext(ctx, "webhook endpoint disabled", "reason", o.disabled)
	}
}

func (w *Worker) openSecrets(d webhookdb.ClaimDueRow) ([]string, error) {
	secrets := make([]string, len(d.SealedSecrets))
	for i, sealed := range d.SealedSecrets {
		secret, err := w.sealer.open(d.EndpointID, sealed)
		if err != nil {
			return nil, err
		}
		secrets[i] = secret
	}
	return secrets, nil
}

func (w *Worker) send(ctx context.Context, d webhookdb.ClaimDueRow, secrets []string) attempt {
	start := time.Now()
	status, err := w.post(ctx, d, secrets)
	a := attempt{status: status, err: err, duration: time.Since(start)}
	switch {
	case err != nil && status == 0:
		a.reason = explain(err)
	case err != nil:
		a.reason = err.Error()
	}
	return a
}

func (w *Worker) post(ctx context.Context, d webhookdb.ClaimDueRow, secrets []string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Url, bytes.NewReader(d.Payload))
	if err != nil {
		return 0, httpx.WithoutURL(err)
	}
	// The event's ID stays the same on every retry and replay, so a receiver can skip repeats.
	if err := signature.Sign(req.Header, d.EventID.String(), time.Now(), d.Payload, secrets...); err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "cnpg-webhooks/1")
	resp, err := w.client.Do(req)
	if err != nil {
		// Whoever knows the URL can often post to it, so it stays out of the logs and traces.
		return 0, httpx.WithoutURL(err)
	}
	defer resp.Body.Close()
	// Enough to use the connection again after a normal answer, and never an endless body.
	io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return resp.StatusCode, fmt.Errorf("the receiver answered %d, and redirects are not followed", resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return resp.StatusCode, fmt.Errorf("the receiver answered %s", strings.TrimSpace(fmt.Sprint(resp.StatusCode, " ", http.StatusText(resp.StatusCode))))
	}
	return resp.StatusCode, nil
}

type outcome struct {
	result   string // empty when there was nothing left to save
	retryIn  time.Duration
	disabled string // why the endpoint was disabled, if this attempt did it
}

// record saves the attempt, plans the next one and updates the endpoint's health. It locks
// the endpoint first, like a delete does.
func (w *Worker) record(ctx context.Context, d webhookdb.ClaimDueRow, a attempt) (outcome, error) {
	var o outcome
	err := postgres.InTxRetry(ctx, w.pool, func(tx pgx.Tx) error {
		q := w.q.WithTx(tx)
		health, err := q.LockHealth(ctx, d.EndpointID)
		if errors.Is(err, pgx.ErrNoRows) {
			o = outcome{}
			return nil
		}
		if err != nil {
			return err
		}
		o = w.decide(d, a, health)
		n, err := q.FinishAttempt(ctx, webhookdb.FinishAttemptParams{
			ID: d.ID, LeasedUntil: d.LeasedUntil, State: stateAfter[o.result], RetryInSeconds: o.retryIn.Seconds(),
		})
		if err != nil {
			return err
		}
		if n == 0 {
			o = outcome{}
			return nil
		}
		err = q.InsertAttempt(ctx, webhookdb.InsertAttemptParams{
			DeliveryID: d.ID, Status: statusOrNil(a.status), Error: a.reason, DurationMs: int32(a.duration.Milliseconds()),
		})
		if err != nil {
			return err
		}
		if a.err == nil {
			return q.MarkHealthy(ctx, d.EndpointID)
		}
		if err := q.MarkFailing(ctx, d.EndpointID); err != nil {
			return err
		}
		if o.disabled != "" {
			return q.DisableEndpoint(ctx, webhookdb.DisableEndpointParams{ID: d.EndpointID, Reason: o.disabled})
		}
		return nil
	})
	return o, err
}

var stateAfter = map[string]string{
	resultSucceeded: StateSucceeded,
	resultRetrying:  StatePending,
	resultFailed:    StateFailed,
}

func (w *Worker) decide(d webhookdb.ClaimDueRow, a attempt, health webhookdb.LockHealthRow) outcome {
	if a.err == nil {
		return outcome{result: resultSucceeded}
	}
	var o outcome
	failingFor := time.Duration(health.FailingSeconds * float64(time.Second))
	switch {
	case health.Disabled:
	case a.status == http.StatusGone:
		o.disabled = "the receiver answered 410 Gone"
	case health.ConsecutiveFailures+1 >= minFailures && failingFor >= w.opts.DisableAfter:
		o.disabled = fmt.Sprintf("every attempt failed for %s, the last one with: %s", failingFor.Round(time.Second), a.reason)
	}

	done := int(d.Attempts)
	switch {
	case d.EventType == Ping:
		o.result = resultFailed
	case o.disabled != "" || health.Disabled:
		// It waits with the rest until the owner enables the endpoint.
		o.result = resultRetrying
	case done >= len(w.opts.Schedule):
		o.result = resultFailed
	default:
		// Up to a tenth more, so the retries don't all arrive together when a receiver comes back.
		wait := w.opts.Schedule[done]
		o.result, o.retryIn = resultRetrying, wait+rand.N(wait/10+1)
	}
	return o
}

func statusOrNil(status int) *int32 {
	if status == 0 {
		return nil
	}
	s := int32(status)
	return &s
}

// Prune deletes deliveries older than the retention time until ctx ends.
func (w *Worker) Prune(ctx context.Context) {
	ticker := time.NewTicker(pruneInterval)
	defer ticker.Stop()
	for {
		n, err := w.pruneOnce(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			w.logger.WarnContext(ctx, "delete old webhook deliveries", "err", err)
		case n > 0:
			w.logger.InfoContext(ctx, "old webhook deliveries deleted", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) pruneOnce(ctx context.Context) (int64, error) {
	var total int64
	for {
		n, err := w.q.DeleteOldDeliveries(ctx, webhookdb.DeleteOldDeliveriesParams{
			RetentionSeconds: w.opts.Retention.Seconds(), BatchSize: pruneBatch,
		})
		total += n
		if err != nil || n < pruneBatch {
			return total, err
		}
	}
}
