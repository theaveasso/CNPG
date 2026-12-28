package transfer

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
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
)

// Every series starts at zero, so the first transfer shows up on the dashboard.
func init() {
	for _, s := range []Status{StatusCompleted, StatusFailed} {
		transfersFinished.WithLabelValues(string(s))
	}
	for _, s := range []Status{StatusPending, StatusHeld} {
		stepErrors.WithLabelValues(stepName(s))
	}
}
