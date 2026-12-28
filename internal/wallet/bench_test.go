package wallet

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/money"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

// Two years of history: 525,600 deposits, one in five to a busy shop and the rest to 1,000
// customers, and 100,000 transfers between customers. The triggers would check every row on
// its own, so they are off while it loads. The reconciliation checks it all anyway.
const historySQL = `
BEGIN;
SET LOCAL session_replication_role = replica;

INSERT INTO accounts (id, kind, owner_id, name, currency, normal_balance)
SELECT CASE n WHEN 0 THEN '00000000-0000-0000-0000-000000000001'::uuid ELSE gen_random_uuid() END,
	'wallet', CASE n WHEN 0 THEN '00000000-0000-0000-0000-000000000002'::uuid ELSE gen_random_uuid() END,
	'USD wallet', 'USD', 'credit'
FROM generate_series(0, 1000) AS n;

CREATE TEMP TABLE customers ON COMMIT DROP AS
SELECT id, row_number() OVER () - 1 AS n FROM accounts
WHERE kind = 'wallet' AND id <> '00000000-0000-0000-0000-000000000001';
CREATE UNIQUE INDEX ON customers (n);
ANALYZE customers;

CREATE TEMP TABLE moves ON COMMIT DROP AS
SELECT gen_random_uuid() AS tx, 'deposit' AS description, now() - i * interval '2 minutes' AS at, (100 + i % 9900)::bigint AS amount,
	(SELECT id FROM accounts WHERE name = 'settlement' AND currency = 'USD') AS debit,
	CASE WHEN i % 5 = 0 THEN '00000000-0000-0000-0000-000000000001' ELSE c.id END AS credit
FROM generate_series(1, 525600) AS i JOIN customers c ON c.n = (i - i / 5) % 1000;

CREATE TEMP TABLE sent ON COMMIT DROP AS
SELECT gen_random_uuid() AS id, gen_random_uuid() AS hold_tx, gen_random_uuid() AS settle_tx,
	now() - i * interval '1 minute' AS at, (1 + i % 50)::bigint AS amount, a.id AS payer, b.id AS payee
FROM generate_series(1, 100000) AS i JOIN customers a ON a.n = i % 1000 JOIN customers b ON b.n = (i + 7) % 1000;

INSERT INTO moves
SELECT hold_tx, 'hold', at, amount, payer, h.id FROM sent, accounts h WHERE h.name = 'holds' AND h.currency = 'USD'
UNION ALL
SELECT settle_tx, 'hold captured', at + interval '50 milliseconds', amount, h.id, payee FROM sent, accounts h WHERE h.name = 'holds' AND h.currency = 'USD';

INSERT INTO transactions (id, description, created_at) SELECT tx, description, at FROM moves ORDER BY at;
INSERT INTO entries (transaction_id, account_id, direction, amount, currency, created_at)
SELECT tx, e.account, e.direction::entry_direction, amount, 'USD', at
FROM moves, LATERAL (VALUES (debit, 'debit'), (credit, 'credit')) AS e (account, direction)
ORDER BY at;
INSERT INTO holds (id, wallet_id, amount, currency, status, hold_tx_id, settled_to, settle_tx_id, created_at, settled_at)
SELECT id, payer, amount, 'USD', 'captured', hold_tx, payee, settle_tx, at, at + interval '50 milliseconds' FROM sent;
COMMIT;
VACUUM ANALYZE`

var (
	shop      = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	shopOwner = uuid.MustParse("00000000-0000-0000-0000-000000000002")
)

func newHistory(b *testing.B) *pgxpool.Pool {
	b.Helper()
	if testing.Short() {
		b.Skip("needs Docker")
	}
	pool, err := postgres.NewPool(b.Context(), postgresURL, 10)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(pool.Close)
	var loaded bool
	if err := pool.QueryRow(b.Context(), `SELECT EXISTS (SELECT FROM accounts WHERE id = $1)`, shop).Scan(&loaded); err != nil {
		b.Fatal(err)
	}
	if !loaded {
		conn, err := pool.Acquire(b.Context())
		if err != nil {
			b.Fatal(err)
		}
		defer conn.Release()
		for sql := range strings.SplitSeq(historySQL, ";\n") {
			if _, err := conn.Exec(b.Context(), sql); err != nil {
				b.Fatalf("%.60s: %v", sql, err)
			}
		}
	}
	return pool
}

func BenchmarkBalances(b *testing.B) {
	pool := newHistory(b)
	store := NewStore(pool)
	owner := NewService(store).As(shopOwner)
	holds, err := store.GetSettlementAccount(b.Context(), HoldsAccount, "USD")
	if err != nil {
		b.Fatal(err)
	}
	balance := func(id uuid.UUID) func(*testing.B) {
		return func(b *testing.B) {
			for b.Loop() {
				if _, err := store.GetBalance(b.Context(), id); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
	forget := func(b *testing.B) {
		if _, err := pool.Exec(b.Context(), `TRUNCATE balance_snapshots`); err != nil {
			b.Fatal(err)
		}
	}
	for _, snapshots := range []bool{false, true} {
		forget(b)
		if snapshots {
			if _, err := store.SnapshotBalances(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
		name := fmt.Sprintf("snapshots=%t/", snapshots)
		b.Run(name+"busy_wallet", balance(shop))
		b.Run(name+"holds_account", balance(holds.ID))
		b.Run(name+"hold_and_release", func(b *testing.B) {
			for b.Loop() {
				id := uuid.NewString()
				if _, err := owner.PlaceHold(b.Context(), id, shop.String(), usd(1), 0); err != nil {
					b.Fatal(err)
				}
				if _, err := owner.ReleaseHold(b.Context(), id); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("first_snapshot", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			forget(b)
			b.StartTimer()
			if _, err := store.SnapshotBalances(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("next_snapshot", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			if _, err := owner.Deposit(b.Context(), shop.String(), usd(1)); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			if _, err := store.SnapshotBalances(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func readAll(ctx context.Context, svc *Service, from, to string) error {
	lines, err := svc.Statement(ctx, shop.String(), from, to)
	if err != nil {
		return err
	}
	for _, err := range lines {
		if err != nil {
			return err
		}
	}
	return nil
}

func daysAgo(n int) string {
	return time.Now().UTC().AddDate(0, 0, -n).Format(time.DateOnly)
}

func BenchmarkReports(b *testing.B) {
	store := NewStore(newHistory(b))
	if _, err := store.SnapshotBalances(b.Context()); err != nil {
		b.Fatal(err)
	}
	owner := NewService(store).As(shopOwner)
	statement := func(from, to int) func() error {
		return func() error { return readAll(b.Context(), owner, daysAgo(from), daysAgo(to)) }
	}
	for _, bm := range []struct {
		name string
		do   func() error
	}{
		{"statement_last_month", statement(30, 0)},
		{"statement_two_years_ago", statement(720, 690)},
		{"trial_balance", func() error { return store.WriteTrialBalance(b.Context(), io.Discard, time.Now().UTC()) }},
		{"reconcile", func() error {
			r, err := store.Reconcile(b.Context())
			if err == nil && r.Found > 0 {
				err = fmt.Errorf("found %d problems, first %+v", r.Found, r.Discrepancies[0])
			}
			return err
		}},
	} {
		b.Run(bm.name, func(b *testing.B) {
			for b.Loop() {
				if err := bm.do(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDeposits(b *testing.B) {
	owner := NewService(NewStore(newHistory(b))).As(shopOwner)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := owner.Deposit(b.Context(), shop.String(), usd(1)); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

// BenchmarkHoldsDuringReports places holds while as many statements as the API allows are
// being downloaded slowly, and the books are being checked.
func BenchmarkHoldsDuringReports(b *testing.B) {
	pool := newHistory(b)
	if _, err := NewStore(pool).SnapshotBalances(b.Context()); err != nil {
		b.Fatal(err)
	}
	for _, own := range []bool{false, true} {
		b.Run(fmt.Sprintf("own_pool=%t", own), func(b *testing.B) {
			payments, err := postgres.NewPool(b.Context(), postgresURL, 10)
			if err != nil {
				b.Fatal(err)
			}
			defer payments.Close()
			store := NewStore(payments)
			if own {
				reports, err := postgres.NewPool(b.Context(), postgresURL, maxStatements+1)
				if err != nil {
					b.Fatal(err)
				}
				defer reports.Close()
				store = store.ReportsOn(reports)
			}
			svc := NewService(store)
			ctx, stop := context.WithCancel(b.Context())
			var work sync.WaitGroup
			defer func() {
				stop()
				work.Wait()
			}()
			for range maxStatements {
				work.Go(func() {
					for ctx.Err() == nil {
						lines, err := svc.Statement(ctx, shop.String(), daysAgo(300), daysAgo(0))
						if err != nil {
							return
						}
						n := 0
						for range lines {
							if n++; n%statementPage == 0 {
								time.Sleep(20 * time.Millisecond)
							}
						}
					}
				})
			}
			work.Go(func() {
				for ctx.Err() == nil {
					store.Reconcile(ctx)
				}
			})

			var next atomic.Int64
			wallets := make([]string, 200)
			for i := range wallets {
				wallets[i] = newBenchWallet(b, svc)
			}
			var mu sync.Mutex
			var took []time.Duration
			b.SetParallelism(2)
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					start := time.Now()
					w := wallets[next.Add(1)%int64(len(wallets))]
					if _, err := svc.PlaceHold(b.Context(), uuid.NewString(), w, usd(1), 0); err != nil {
						b.Error(err)
						return
					}
					mu.Lock()
					took = append(took, time.Since(start))
					mu.Unlock()
				}
			})
			b.StopTimer()
			slices.Sort(took)
			b.ReportMetric(float64(took[len(took)*99/100].Microseconds())/1000, "p99-ms")
		})
	}
}

func newBenchWallet(b *testing.B, svc *Service) string {
	b.Helper()
	acc, err := svc.CreateWallet(b.Context(), uuid.NewString(), "USD")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := svc.Deposit(b.Context(), acc.ID.String(), usd(money.MaxAmount("USD"))); err != nil {
		b.Fatal(err)
	}
	return acc.ID.String()
}
