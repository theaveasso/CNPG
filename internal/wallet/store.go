package wallet

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

type Store struct {
	pool    *pgxpool.Pool
	reports *pgxpool.Pool
	q       *walletdb.Queries
	tx      pgx.Tx
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, reports: pool, q: walletdb.New(pool)}
}

// ReportsOn gives statements, trial balances and reconciliations a pool of their own, so
// however many run at once, payments never wait behind them for a connection.
func (s *Store) ReportsOn(pool *pgxpool.Pool) *Store {
	c := *s
	c.reports = pool
	return &c
}

func (s *Store) WithTx(tx pgx.Tx) *Store {
	return &Store{pool: s.pool, reports: s.reports, q: s.q.WithTx(tx), tx: tx}
}
