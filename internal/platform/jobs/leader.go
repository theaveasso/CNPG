package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var leading = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "jobs_leader",
	Help: "1 while this copy of the service leads, and runs the jobs.",
})

// An Elector picks one leader among the copies of a service that share a database.
type Elector struct {
	pool   *pgxpool.Pool
	name   string
	logger *slog.Logger
	check  time.Duration
}

func NewElector(pool *pgxpool.Pool, name string, logger *slog.Logger) *Elector {
	return &Elector{pool: pool, name: name, logger: logger, check: checkInterval}
}

// Run calls lead whenever this copy becomes the leader. It cancels lead's context when it
// stops leading, and returns when ctx ends.
func (e *Elector) Run(ctx context.Context, lead func(ctx context.Context)) {
	for ctx.Err() == nil {
		if err := e.campaign(ctx, lead); err != nil && ctx.Err() == nil {
			e.logger.Warn("jobs: leader election, will retry", "err", err)
		}
		sleep(ctx, e.check)
	}
}

func (e *Elector) campaign(ctx context.Context, lead func(context.Context)) error {
	s, err := openSession(ctx, e.pool, e.check)
	if err != nil {
		return err
	}
	defer s.close(ctx)
	for {
		leader, err := s.tryLock(ctx, "leader:"+e.name)
		if err != nil {
			return err
		}
		if leader {
			break
		}
		sleep(ctx, e.check)
	}

	e.logger.Info("jobs: this copy is the leader")
	leading.Set(1)
	defer func() {
		leading.Set(0)
		e.logger.Info("jobs: no longer the leader")
	}()
	return s.guard(ctx, lead)
}
