package webhook

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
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

const (
	dueRows = ` FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id
		WHERE d.state = 'pending' AND d.next_attempt_at <= now()
			AND (d.leased_until IS NULL OR d.leased_until <= now())
			AND e.disabled_at IS NULL AND e.consecutive_failures = 0`
	lagSQL = `SELECT coalesce(extract(epoch FROM now() - min(d.next_attempt_at)), 0)::float8` + dueRows
	dueSQL = `SELECT count(*)::float8` + dueRows

	// Per user, because one of them can have several broken endpoints, and send them a lot.
	recentUsers = ` FROM (
		SELECT bool_or(a.error = '') AS works
		FROM webhook_attempts a
		JOIN webhook_deliveries d ON d.id = a.delivery_id
		JOIN webhook_endpoints e ON e.id = d.endpoint_id
		WHERE a.attempted_at > now() - interval '10 minutes' AND d.event_type <> '` + Ping + `'
		GROUP BY e.owner_id
	) AS users`
	activeUsersSQL  = `SELECT count(*)::float8` + recentUsers
	failingUsersSQL = `SELECT count(*)::float8` + recentUsers + ` WHERE NOT works`
)

// RegisterMetrics adds the queue. It leaves out receivers that are failing, because their
// queue is theirs to fix.
func RegisterMetrics(pool *pgxpool.Pool) {
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "webhook_lag_seconds",
		Help: "How long the oldest due delivery to a healthy endpoint has waited.",
	}, pool, lagSQL)
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "webhook_due_deliveries",
		Help: "Deliveries to healthy endpoints that are due, and that no worker has started.",
	}, pool, dueSQL)
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "webhook_active_users",
		Help: "Users we tried to send a webhook in the last 10 minutes, tests left out.",
	}, pool, activeUsersSQL)
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "webhook_failing_users",
		Help: "Those of them who got none of theirs.",
	}, pool, failingUsersSQL)
}
