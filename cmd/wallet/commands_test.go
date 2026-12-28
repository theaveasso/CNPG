package main

import (
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/wallet"
)

func count(t *testing.T, pool *pgxpool.Pool, query string) (n int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestRetentionJob(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), postgresURL, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	svc := wallet.NewService(wallet.NewStore(pool))
	user := uuid.NewString()
	dollars, err := svc.CreateWallet(t.Context(), user, "USD")
	if err != nil {
		t.Fatal(err)
	}
	riel, err := svc.CreateWallet(t.Context(), user, "KHR")
	if err != nil {
		t.Fatal(err)
	}
	deposit, err := svc.Deposit(t.Context(), dollars.ID.String(), wallet.Money{Amount: 500, Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}

	for _, sql := range []string{
		`TRUNCATE outbox, idempotency_keys, job_runs, fx_quotes`,
		`INSERT INTO outbox (event_id, subject, payload, created_at, published_at)
		SELECT gen_random_uuid(), 'old', '{}', now() - interval '8 days', now() - interval '8 days' FROM generate_series(1, 2500)`,
		`INSERT INTO outbox (event_id, subject, payload, created_at, published_at)
		VALUES (gen_random_uuid(), 'recent', '{}', now() - interval '6 days', now() - interval '6 days'),
			(gen_random_uuid(), 'stuck', '{}', now() - interval '30 days', NULL)`,
		`INSERT INTO idempotency_keys (scope, key, fingerprint, expires_at)
		SELECT 'old', i::text, ''::bytea, now() - interval '1 second' FROM generate_series(1, 1000) i
		UNION ALL SELECT 'valid', '1', ''::bytea, now() + interval '1 hour'`,
		`INSERT INTO fx_quotes (id, owner_id, from_wallet_id, to_wallet_id, sell_currency, sell_amount, buy_currency, buy_amount,
			fee, spread, base_currency, mid_price, price, rate_source, rate_as_of, created_at, expires_at, transaction_id)
		SELECT gen_random_uuid(), '` + user + `', '` + dollars.ID.String() + `', '` + riel.ID.String() + `', 'USD', 1, 'KHR', 1, 0, 0, 'USD', 1, 1,
			'test', now(), now() - interval '3 days', now() - age::interval, tx::uuid
		FROM (VALUES ('2 days', NULL), ('1 hour', NULL), ('2 days', '` + deposit.ID.String() + `')) AS q (age, tx)`,
		`INSERT INTO job_runs (job, status, started_at, finished_at)
		VALUES ('old', 'failed', now() - interval '91 days', now() - interval '91 days'), ('recent', 'failed', now(), now())`,
	} {
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	ledger := `SELECT (SELECT count(*) FROM transactions) + (SELECT count(*) FROM entries) + (SELECT count(*) FROM accounts)`
	before := count(t, pool, ledger)

	all := walletJobs(pool, wallet.NewStore(pool), jobsConfig{ReconcileEvery: 24 * time.Hour, BalancesEvery: time.Minute, OutboxRetention: 7 * 24 * time.Hour})
	runner := jobs.NewRunner(pool, slog.New(slog.DiscardHandler), all...)
	for i, want := range []map[string]int64{
		{"outbox": 2500, "idempotency_keys": 1000, "fx_quotes": 1, "job_runs": 1},
		{"outbox": 0, "idempotency_keys": 0, "fx_quotes": 0, "job_runs": 0},
	} {
		summary, err := runner.RunNow(t.Context(), retentionJob)
		if err != nil {
			t.Fatal(err)
		}
		if got := summary.(map[string]int64); !maps.Equal(got, want) {
			t.Errorf("run %d deleted %v, want %v", i+1, got, want)
		}
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM outbox WHERE subject IN ('recent', 'stuck')`:       2,
		`SELECT count(*) FROM idempotency_keys`:                                  1,
		`SELECT count(*) FROM fx_quotes WHERE transaction_id IS NOT NULL`:        1,
		`SELECT count(*) FROM fx_quotes WHERE transaction_id IS NULL`:            1,
		`SELECT count(*) FROM job_runs WHERE job = 'recent'`:                     1,
		`SELECT count(*) FROM job_runs WHERE job = 'retention' AND slot IS NULL`: 2,
		ledger: before,
	} {
		if got := count(t, pool, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
}

func TestPrintReconciliation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		r    wallet.Reconciliation
		want string
	}{
		{"nothing", wallet.Reconciliation{}, "No problems found.\n"},
		{"more than it lists", wallet.Reconciliation{Found: 3, Discrepancies: []wallet.Discrepancy{
			{Check: "settlement_extra", Ref: "pay_1", Currency: "USD", Actual: 700},
			{Check: "overdrawn_wallet", Ref: "w1", Currency: "KHR", Actual: -5},
		}}, `Problems found: 3

CHECK             EXPECTED  ACTUAL     REF
settlement_extra  0.00 USD  7.00 USD   pay_1
overdrawn_wallet  0.00 KHR  -0.05 KHR  w1

and 1 more
`},
	}
	for _, tt := range tests {
		var out strings.Builder
		if err := printReconciliation(&out, tt.r); err != nil || out.String() != tt.want {
			t.Errorf("%s: got\n%s\n%v, want\n%s", tt.name, out.String(), err, tt.want)
		}
	}
}
