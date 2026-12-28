package postgres

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// RegisterMetrics reports on a pool. A request that waits for a connection is slow without any
// slow query, so nothing else shows it.
func RegisterMetrics(name string, pool *pgxpool.Pool) {
	labels := prometheus.Labels{"pool": name}
	gauge := func(name, help string, value func(*pgxpool.Stat) float64) {
		promauto.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help, ConstLabels: labels},
			func() float64 { return value(pool.Stat()) })
	}
	counter := func(name, help string, value func(*pgxpool.Stat) float64) {
		promauto.NewCounterFunc(prometheus.CounterOpts{Name: name, Help: help, ConstLabels: labels},
			func() float64 { return value(pool.Stat()) })
	}
	gauge("db_pool_max_conns", "The most connections the pool may open.",
		func(s *pgxpool.Stat) float64 { return float64(s.MaxConns()) })
	gauge("db_pool_acquired_conns", "Connections in use.",
		func(s *pgxpool.Stat) float64 { return float64(s.AcquiredConns()) })
	counter("db_pool_acquires_total", "Connections handed out.",
		func(s *pgxpool.Stat) float64 { return float64(s.AcquireCount()) })
	counter("db_pool_waits_total", "Connections handed out after a wait, because all were in use.",
		func(s *pgxpool.Stat) float64 { return float64(s.EmptyAcquireCount()) })
	counter("db_pool_wait_seconds_total", "Time spent waiting for a connection.",
		func(s *pgxpool.Stat) float64 { return s.EmptyAcquireWaitTime().Seconds() })
}

// RegisterQuery is a gauge that runs sql on every scrape.
func RegisterQuery(opts prometheus.GaugeOpts, pool *pgxpool.Pool, sql string) {
	promauto.NewGaugeFunc(opts, func() float64 { return QueryNumber(pool, sql) })
}

// QueryNumber is NaN when sql fails, or takes over a second.
func QueryNumber(pool *pgxpool.Pool, sql string) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var v float64
	if err := pool.QueryRow(ctx, sql).Scan(&v); err != nil {
		return math.NaN()
	}
	return v
}
