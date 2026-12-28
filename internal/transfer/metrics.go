package transfer

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"go.opentelemetry.io/otel"
)

var tracer = otel.Tracer("github.com/theaveasso/cnpg/internal/transfer")

var (
	transfersFinished = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "transfers_finished_total",
		Help: "Transfers that completed or failed.",
	}, []string{"status"})
	stepErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "transfer_step_errors_total",
		Help: "Transfer steps that got no clear answer and will be tried again.",
	}, []string{"step"})
	transferDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "transfer_duration_seconds",
		Help:    "From the request to the end of the transfer. Without the ones a person reviewed.",
		Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300},
	}, []string{"status"})
	riskDecisions = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "risk_decisions_total",
		Help: "Transfers screened (allow, review, deny), and reviews that ended (approve, reject, expire).",
	}, []string{"decision"})
)

// Every series starts at zero, so the first transfer shows up on the dashboard.
func init() {
	for _, s := range []Status{StatusCompleted, StatusFailed} {
		transfersFinished.WithLabelValues(string(s))
		transferDuration.WithLabelValues(string(s))
	}
	for _, s := range []Status{StatusPending, StatusInReview, StatusHeld, StatusReleasing} {
		stepErrors.WithLabelValues(stepName(s))
	}
	for _, d := range []string{string(risk.Allow), string(risk.Review), string(risk.Deny), verdictApprove, verdictReject, verdictExpire} {
		riskDecisions.WithLabelValues(d)
	}
}

const (
	unfinishedSQL = `SELECT count(*)::float8 FROM transfers WHERE status IN ('pending', 'held', 'releasing')`

	// A review can take a day, so it is only late once its time is up.
	stuckSQL = `SELECT greatest(0,
		(SELECT extract(epoch FROM now() - min(updated_at)) FROM transfers WHERE status IN ('pending', 'held', 'releasing')),
		(SELECT extract(epoch FROM now() - min(review_expires_at)) FROM transfers WHERE status = 'in_review'))::float8`
)

func RegisterMetrics(pool *pgxpool.Pool) {
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "transfers_unfinished",
		Help: "Transfers between two steps. Without the ones that wait for a review.",
	}, pool, unfinishedSQL)
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "transfers_in_review",
		Help: "Transfers that wait for a person.",
	}, pool, `SELECT count(*)::float8 FROM transfers WHERE status = 'in_review'`)
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "transfer_oldest_step_seconds",
		Help: "How long the slowest unfinished transfer has waited for its next step.",
	}, pool, stuckSQL)
}
