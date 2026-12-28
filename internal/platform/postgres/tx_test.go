package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func TestInTx(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), postgresURL, 4)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(t.Context(), `CREATE TABLE tx_runs (name text NOT NULL)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	type inTx func(context.Context, *pgxpool.Pool, func(pgx.Tx) error) error
	deadlock := &pgconn.PgError{Code: "40P01"}
	broken := errors.New("broken")

	tests := []struct {
		name  string
		run   inTx
		fail  error
		times int
		runs  int
		want  error
		rows  int
	}{
		{"InTx commits", postgres.InTx, nil, 0, 1, nil, 1},
		{"InTx never retries", postgres.InTx, deadlock, 1, 1, deadlock, 0},
		{"InTxRetry commits", postgres.InTxRetry, nil, 0, 1, nil, 1},
		{"InTxRetry retries a deadlock", postgres.InTxRetry, deadlock, 2, 3, nil, 1},
		{"InTxRetry gives up", postgres.InTxRetry, deadlock, postgres.MaxRetryAttempts, postgres.MaxRetryAttempts, deadlock, 0},
		{"InTxRetry returns other errors at once", postgres.InTxRetry, broken, 1, 1, broken, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			runs := 0
			err := tt.run(t.Context(), pool, func(tx pgx.Tx) error {
				runs++
				if _, err := tx.Exec(t.Context(), `INSERT INTO tx_runs VALUES ($1)`, tt.name); err != nil {
					return err
				}
				if runs <= tt.times {
					return tt.fail
				}
				return nil
			})
			if !errors.Is(err, tt.want) || runs != tt.runs {
				t.Errorf("got %v after %d runs, want %v after %d", err, runs, tt.want, tt.runs)
			}
			var rows int
			if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM tx_runs WHERE name = $1`, tt.name).Scan(&rows); err != nil {
				t.Fatalf("count rows: %v", err)
			}
			if rows != tt.rows {
				t.Errorf("%d rows saved, want %d", rows, tt.rows)
			}
		})
	}
}
