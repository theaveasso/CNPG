package wallet

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

type Store struct {
	pool *pgxpool.Pool
	q    *walletdb.Queries
	tx   pgx.Tx
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: walletdb.New(pool)}
}

func (s *Store) WithTx(tx pgx.Tx) *Store {
	return &Store{pool: s.pool, q: s.q.WithTx(tx), tx: tx}
}
