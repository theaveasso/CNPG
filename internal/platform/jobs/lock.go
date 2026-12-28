package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	checkInterval  = 5 * time.Second // how often a lock's connection is checked, and how long it has to answer
	closeTimeout   = 5 * time.Second
	recordTimeout  = 5 * time.Second
	connectTimeout = 5 * time.Second
)

var ErrLockLost = errors.New("lost the database connection that held the lock")

// session is one connection that can hold advisory locks. Postgres drops the locks when it
// ends, for any reason. It isn't from the pool, which would hand it to someone else, and it
// must not go through a proxy that shares connections, like PgBouncer in transaction mode.
type session struct {
	conn  *pgx.Conn
	check time.Duration
}

func openSession(ctx context.Context, pool *pgxpool.Pool, check time.Duration) (*session, error) {
	cfg := pool.Config().ConnConfig
	cfg.Tracer = nil
	cfg.ConnectTimeout = connectTimeout
	// If this computer disappears without closing the connection, Postgres gives up on it
	// after 25 seconds. By default it would keep the lock for two hours.
	cfg.RuntimeParams["tcp_keepalives_idle"] = "10"
	cfg.RuntimeParams["tcp_keepalives_interval"] = "5"
	cfg.RuntimeParams["tcp_keepalives_count"] = "3"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open a connection for locks: %w", err)
	}
	return &session{conn: conn, check: check}, nil
}

func (s *session) tryLock(ctx context.Context, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.check)
	defer cancel()
	var locked bool
	err := s.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, name).Scan(&locked)
	if err != nil {
		return false, fmt.Errorf("lock %q: %w", name, err)
	}
	return locked, nil
}

// guard runs fn and waits for it. If the connection is lost, fn's context is cancelled
// first, because someone else can have the lock now.
func (s *session) guard(ctx context.Context, fn func(ctx context.Context)) error {
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(work)
	}()

	ticker := time.NewTicker(s.check)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return nil
		case <-ticker.C:
		}
		if err := s.ping(ctx); err != nil && ctx.Err() == nil {
			cancel(ErrLockLost)
			<-done
			return fmt.Errorf("%w: %v", ErrLockLost, err)
		}
	}
}

func (s *session) ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.check)
	defer cancel()
	return s.conn.Ping(ctx)
}

func (s *session) close(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	s.conn.Close(ctx)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
