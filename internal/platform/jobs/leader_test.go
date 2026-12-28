package jobs

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/jobs/jobsdb"
)

func newTestElector(pool *pgxpool.Pool, name string) *Elector {
	e := NewElector(pool, name, slog.New(slog.DiscardHandler))
	e.check = 50 * time.Millisecond
	return e
}

func killHolder(t *testing.T, pool *pgxpool.Pool, lock string) {
	t.Helper()
	var killed int
	err := pool.QueryRow(t.Context(), `SELECT count(pg_terminate_backend(pid)) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
			AND (classid::bigint << 32 | objid::bigint) = hashtextextended($1, 0)`, lock).Scan(&killed)
	if err != nil || killed != 1 {
		t.Fatalf("killed %d connections holding %s, %v; want 1", killed, lock, err)
	}
}

func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("waited 10 seconds for %s", what)
		panic("unreachable")
	}
}

func TestOneLeader(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	name := uuid.NewString()
	leaders := make(chan string, 10)
	var wg sync.WaitGroup
	defer wg.Wait()
	elect := func(ctx context.Context, who string) {
		wg.Go(func() {
			newTestElector(pool, name).Run(ctx, func(ctx context.Context) {
				leaders <- who
				<-ctx.Done()
			})
		})
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	first, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	elect(first, "first")
	if got := receive(t, leaders, "a leader"); got != "first" {
		t.Fatalf("%s leads, want first", got)
	}
	elect(ctx, "second")
	select {
	case got := <-leaders:
		t.Fatalf("%s leads too", got)
	case <-time.After(500 * time.Millisecond):
	}
	stopFirst()
	if got := receive(t, leaders, "a new leader"); got != "second" {
		t.Fatalf("%s leads, want second", got)
	}
}

func TestLostConnectionStopsJob(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	tests := []struct {
		name string
		lock func(elector string, j Job) string
	}{
		{"the leader's", func(elector string, _ Job) string { return "leader:" + elector }},
		{"the job's", func(_ string, j Job) string { return "job:" + j.Name }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			started, stopped := make(chan struct{}, 10), make(chan error, 10)
			first := true
			j := newTestJob(func(ctx context.Context) (any, error) {
				started <- struct{}{}
				if first {
					first = false
					<-ctx.Done()
				}
				stopped <- ctx.Err()
				return nil, ctx.Err()
			})
			elector := uuid.NewString()
			ctx, stop := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			defer wg.Wait()
			defer stop()
			wg.Go(func() { newTestElector(pool, elector).Run(ctx, newTestRunner(pool, j).Run) })

			receive(t, started, "the job to start")
			killHolder(t, pool, tt.lock(elector, j))
			if err := receive(t, stopped, "the job to stop"); err == nil {
				t.Error("the job was not cancelled")
			}
			receive(t, started, "the job to run again")
			if err := receive(t, stopped, "the second run"); err != nil {
				t.Errorf("second run: %v", err)
			}
			for range 100 {
				if h := history(t, pool, j.Name); len(h) == 2 && h[1].Status != jobsdb.JobStatusRunning {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			wantStatuses(t, pool, j.Name, jobsdb.JobStatusStopped, jobsdb.JobStatusSucceeded)
		})
	}
}

func TestLockIsDroppedSoonAfterAComputerDisappears(t *testing.T) {
	t.Parallel()
	s, err := openSession(t.Context(), newTestPool(t), checkInterval)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close(context.Background())
	for setting, want := range map[string]string{"tcp_keepalives_idle": "10", "tcp_keepalives_interval": "5", "tcp_keepalives_count": "3"} {
		var got string
		if err := s.conn.QueryRow(t.Context(), "SHOW "+setting).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %s", setting, got, err, want)
		}
	}
}
