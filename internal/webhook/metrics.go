package webhook

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel"
)

var tracer = otel.Tracer("github.com/theaveasso/cnpg/internal/webhook")

const (
	resultSucceeded = "succeeded"
	resultRetrying  = "retrying"
	resultFailed    = "failed"
)

var (
	attemptsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "webhook_attempts_total",
		Help: "Webhook delivery attempts: succeeded, retrying later, or failed for good.",
	}, []string{"result"})
	attemptDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "webhook_attempt_duration_seconds",
		Help:    "How long receivers took to answer.",
		Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	})
	endpointsDisabled = promauto.NewCounter(prometheus.CounterOpts{
		Name: "webhook_endpoints_disabled_total",
		Help: "Endpoints turned off because every attempt failed.",
	})
)

// Every series starts at zero, so the first failure shows up in a rate.
func init() {
	for _, result := range []string{resultSucceeded, resultRetrying, resultFailed} {
		attemptsTotal.WithLabelValues(result)
	}
}

// RegisterMetrics adds the lag. It leaves out receivers that are failing, because their
// queue is theirs to fix.
func RegisterMetrics(pool *pgxpool.Pool) {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "webhook_lag_seconds",
		Help: "How long the oldest due delivery to a healthy endpoint has waited.",
	}, func() float64 { return lag(pool) })
}

func lag(pool *pgxpool.Pool) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var seconds float64
	err := pool.QueryRow(ctx, `
		SELECT coalesce(extract(epoch FROM now() - min(d.next_attempt_at)), 0)::float8
		FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id
		WHERE d.state = 'pending' AND d.next_attempt_at <= now()
			AND (d.leased_until IS NULL OR d.leased_until <= now())
			AND e.disabled_at IS NULL AND e.consecutive_failures = 0`).Scan(&seconds)
	if err != nil {
		return math.NaN()
	}
	return seconds
}
