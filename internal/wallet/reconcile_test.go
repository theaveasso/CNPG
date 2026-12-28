package wallet

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func newEmptyDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	admin := newTestPool(t)
	name := "test_" + uuid.NewString()
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create database: %v", err)
	}
	cfg := admin.Config().ConnConfig
	url := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Password, cfg.Host, cfg.Port, name)
	pool, err := postgres.Open(t.Context(), postgres.Options{URL: url, MaxConns: 8, Migrations: db.Migrations("wallet"), Migrate: true})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func found(r Reconciliation) []string {
	var out []string
	for _, d := range r.Discrepancies {
		out = append(out, fmt.Sprintf("%s %s %s %d %d", d.Check, d.Ref, d.Currency, d.Expected, d.Actual))
	}
	slices.Sort(out)
	return out
}

func TestReconcileFindsTampering(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
	deposit, err := alice.Deposit(t.Context(), dollars, usd(5_000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Convert(t.Context(), newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000})); err != nil {
		t.Fatal(err)
	}
	hold, err := alice.PlaceHold(t.Context(), uuid.NewString(), dollars, usd(700), 0)
	if err != nil {
		t.Fatal(err)
	}
	bob, bobs := newTestWallet(t, NewService(store), 0)
	paid := uuid.NewString()
	if _, err := alice.PlaceHold(t.Context(), paid, dollars, usd(300), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.CaptureHold(t.Context(), paid, bobs); err != nil {
		t.Fatal(err)
	}
	refund := uuid.NewString()
	if _, err := bob.PlaceRefundHold(t.Context(), refund, bobs, usd(200), 0, paid); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.CaptureHold(t.Context(), refund, dollars); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SnapshotBalances(t.Context()); err != nil {
		t.Fatal(err)
	}
	system := func(name, currency string) string {
		acc, err := store.GetSettlementAccount(t.Context(), name, currency)
		if err != nil {
			t.Fatal(err)
		}
		return acc.ID.String()
	}

	tests := []struct {
		name   string
		tamper string
		args   []any
		want   []string
	}{
		{"nothing", `SELECT 1`, nil, nil},
		{
			"a changed deposit", `UPDATE entries SET amount = amount + 1000 WHERE transaction_id = $1 AND direction = 'credit'`,
			[]any{deposit.ID},
			[]string{"stored_balance " + dollars + " USD 45150 44150", "trial_balance all entries USD 0 -1000", "unbalanced_transaction " + deposit.ID.String() + " USD 0 -1000"},
		},
		{
			"two mistakes that cancel out", `UPDATE entries SET amount = amount + CASE direction WHEN 'credit' THEN 1000 ELSE 0 END
				+ CASE WHEN transaction_id <> $1 AND direction = 'debit' THEN 1000 ELSE 0 END
				WHERE (transaction_id = $1 AND direction = 'credit')
					OR (transaction_id = $2 AND direction = 'debit')`,
			[]any{deposit.ID, hold.HoldTxID},
			[]string{"unbalanced_transaction " + deposit.ID.String() + " USD 0 -1000", "unbalanced_transaction " + hold.HoldTxID.String() + " USD 0 1000"},
		},
		{
			"a stored balance that is off", `UPDATE balance_snapshots SET balance = balance + 5 WHERE account_id = $1`, []any{bobs},
			[]string{"stored_balance " + bobs + " USD 100 105"},
		},
		{
			"a hold that disappeared", `DELETE FROM holds WHERE id = $1`, []any{hold.ID},
			[]string{"holds_account " + system(HoldsAccount, "USD") + " USD 0 700"},
		},
		{
			"a refund bigger than the transfer", `UPDATE holds SET amount = 301 WHERE id = $1`, []any{refund},
			[]string{"refunds_too_big " + paid + " USD 300 301"},
		},
		{
			"a conversion at another price", `UPDATE fx_quotes SET buy_amount = buy_amount - 1, fee = fee + 1 WHERE transaction_id IS NOT NULL`, nil,
			[]string{
				"fx_fees " + system(FXFeesAccount, "USD") + " USD 51 50",
				"fx_position " + system(FXAccount, "KHR") + " KHR -39899999 -39900000",
			},
		},
		{
			"a wallet below zero", `WITH tx AS (INSERT INTO transactions (description) VALUES ('oops') RETURNING id)
				INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
				SELECT tx.id, x.account::uuid, x.direction::entry_direction, 39900001, 'KHR'
				FROM tx, (VALUES ($1::text, 'debit'), ($2::text, 'credit')) AS x (account, direction)`,
			[]any{riel, system(SettlementAccount, "KHR")},
			[]string{"overdrawn_wallet " + riel + " KHR 0 -1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), `SET LOCAL session_replication_role = replica`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), tt.tamper, tt.args...); err != nil {
				t.Fatal(err)
			}
			slices.Sort(tt.want)

			r, err := store.WithTx(tx).Reconcile(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := found(r); !slices.Equal(got, tt.want) || r.Found != int64(len(tt.want)) {
				t.Errorf("found %d: %q, want %q", r.Found, got, tt.want)
			}
		})
	}
}

func TestReconcileListsAtMostAHundred(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	alice, dollars := newTestWallet(t, NewService(NewStore(pool)), 0)
	for range maxListed + 5 {
		if _, err := alice.Deposit(t.Context(), dollars, usd(1)); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE entries SET amount = 2 WHERE direction = 'credit'`); err != nil {
		t.Fatal(err)
	}
	r, err := NewStore(pool).WithTx(tx).Reconcile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if r.Found != maxListed+6 || len(r.Discrepancies) != maxListed+1 {
		t.Errorf("found %d and listed %d, want %d and %d", r.Found, len(r.Discrepancies), maxListed+6, maxListed+1)
	}
}

func TestReconcileJobIsRecorded(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	if n := lastFound(pool); !math.IsNaN(n) {
		t.Errorf("before the first run the metric is %v, want NaN", n)
	}
	runner := jobs.NewRunner(pool, slog.New(slog.DiscardHandler),
		jobs.Job{Name: ReconcileJob, Every: time.Hour, Timeout: time.Minute, Run: store.RunReconciliation})
	reconcile := func(want float64) {
		t.Helper()
		if _, err := runner.RunNow(t.Context(), ReconcileJob); err != nil {
			t.Fatal(err)
		}
		if n := lastFound(pool); n != want {
			t.Errorf("the metric is %v, want %v", n, want)
		}
	}
	reconcile(0)
	importFile(t, store, "2020-01-01", "pay_1,unknown,500,USD,2020-01-01T10:00:00Z")
	reconcile(1)

	var check string
	err := pool.QueryRow(t.Context(), `SELECT summary->'discrepancies'->0->>'check' FROM job_runs ORDER BY id DESC LIMIT 1`).Scan(&check)
	if err != nil || check != "settlement_extra" {
		t.Errorf("recorded %q, %v; want settlement_extra", check, err)
	}
}

func TestMigratingDownKeepsTheBooks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		refund  bool
		convert bool
		stopsAt int
		want    string
	}{
		{"only payments", false, false, 7, ""},
		{"a refund", true, false, 12, "there are refunds"},
		{"a conversion", false, true, 8, "some quotes were used"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pool := newEmptyDatabase(t)
			svc := NewService(NewStore(pool)).WithFX(fxTest)
			alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
			bob, bobs := newTestWallet(t, svc, 0)
			paid := uuid.NewString()
			if _, err := alice.PlaceHold(t.Context(), paid, dollars, usd(300), 0); err != nil {
				t.Fatal(err)
			}
			if _, err := alice.CaptureHold(t.Context(), paid, bobs); err != nil {
				t.Fatal(err)
			}
			refund := func(amount int64) error {
				_, err := bob.PlaceRefundHold(t.Context(), uuid.NewString(), bobs, usd(amount), 0, paid)
				return err
			}
			if tt.refund {
				if err := refund(200); err != nil {
					t.Fatal(err)
				}
			}
			quote := newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000})
			if tt.convert {
				if _, err := alice.Convert(t.Context(), quote); err != nil {
					t.Fatal(err)
				}
			}

			err := migrated(t, pool, func(m *migrate.Migrate) error { return m.Migrate(7) })
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("down: err = %v, want %q", err, tt.want)
			}
			err = migrated(t, pool, func(m *migrate.Migrate) error { return errors.Join(m.Force(tt.stopsAt), m.Up()) })
			if err != nil {
				t.Fatalf("up again: %v", err)
			}
			pool.Reset()
			checkBooks(t, pool)
			if tt.refund {
				if err := refund(200); !errors.Is(err, ErrRefundTooBig) {
					t.Errorf("200 more of 300: err = %v, want ErrRefundTooBig", err)
				}
			}
		})
	}
}

func migrated(t *testing.T, pool *pgxpool.Pool, do func(m *migrate.Migrate) error) error {
	t.Helper()
	src, err := iofs.New(db.Migrations("wallet"), ".")
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, strings.Replace(pool.Config().ConnString(), "postgres://", "pgx5://", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	return do(m)
}
