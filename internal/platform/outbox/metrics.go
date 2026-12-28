package outbox

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func RegisterMetrics(pool *pgxpool.Pool) {
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "outbox_pending_events",
		Help: "Events written to the outbox, and not published yet.",
	}, pool, `SELECT count(*)::float8 FROM outbox WHERE published_at IS NULL`)
	postgres.RegisterQuery(prometheus.GaugeOpts{
		Name: "outbox_lag_seconds",
		Help: "How long the oldest unpublished event has waited.",
	}, pool, `SELECT coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8 FROM outbox WHERE published_at IS NULL`)
}
