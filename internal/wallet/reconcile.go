package wallet

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	ReconcileJob = "reconcile"

	maxListed = 100
)

// A Discrepancy is something in the books that shouldn't be, in minor units.
type Discrepancy struct {
	Check    string `json:"check"`
	Ref      string `json:"ref"` // the transaction, account or payment that is off
	Currency string `json:"currency"`
	Expected int64  `json:"expected"`
	Actual   int64  `json:"actual"`
}

type Reconciliation struct {
	Found         int64         `json:"found"`
	Discrepancies []Discrepancy `json:"discrepancies"` // at most 100 from each check
}

const signed = `sum(CASE direction WHEN 'debit' THEN amount ELSE -amount END)`

// A check returns one row for each thing that breaks a rule of the ledger, with the columns
// of Discrepancy.
var checks = []string{
	`SELECT 'trial_balance', 'all entries', currency, 0::bigint, ` + signed + `::bigint
	FROM entries GROUP BY currency HAVING ` + signed + ` <> 0`,

	`SELECT 'unbalanced_transaction', transaction_id::text, currency, 0::bigint, ` + signed + `::bigint
	FROM entries GROUP BY transaction_id, currency HAVING ` + signed + ` <> 0`,

	`SELECT 'stored_balance', s.account_id::text, a.currency, coalesce(e.balance, 0)::bigint, s.balance
	FROM balance_snapshots s
	JOIN accounts a ON a.id = s.account_id
	LEFT JOIN LATERAL (
		SELECT sum(CASE WHEN direction = a.normal_balance THEN amount ELSE -amount END) AS balance
		FROM entries WHERE account_id = s.account_id AND id <= s.last_entry_id
	) AS e ON true
	WHERE s.balance <> coalesce(e.balance, 0)`,

	`SELECT 'overdrawn_wallet', b.account_id::text, b.currency, 0::bigint, b.balance
	FROM account_balances b JOIN accounts a ON a.id = b.account_id
	WHERE a.kind = 'wallet' AND b.balance < 0`,

	`SELECT 'refunds_too_big', paid.id::text, paid.currency, paid.amount, sum(refund.amount)::bigint
	FROM holds refund JOIN holds paid ON paid.id = refund.refund_of
	WHERE refund.status <> 'released'
	GROUP BY paid.id HAVING sum(refund.amount) > paid.amount`,

	systemAccount(HoldsAccount, "holds_account", `
		SELECT currency, amount FROM holds WHERE status = 'held'`),

	systemAccount(FXAccount, "fx_position", `
		SELECT sell_currency, sell_amount FROM fx_quotes WHERE transaction_id IS NOT NULL
		UNION ALL
		SELECT buy_currency, -buy_amount FROM fx_quotes WHERE transaction_id IS NOT NULL`),

	systemAccount(FXFeesAccount, "fx_fees", `
		SELECT sell_currency, fee FROM fx_quotes WHERE transaction_id IS NOT NULL`),

	// A payment made just before midnight can be in the next day's file, so a missing one
	// has two days to turn up.
	settlementSQL + `
	SELECT result, ref, currency, expected, actual FROM settlement
	WHERE result NOT IN ('matched', 'settlement_missing')
		OR (result = 'settlement_missing' AND created_at < now() - interval '2 days')`,
}

// systemAccount checks one of our accounts against the sum of the rows that explain it.
func systemAccount(name, check, rows string) string {
	return `SELECT '` + check + `', b.account_id::text, b.currency, coalesce(r.amount, 0)::bigint, b.balance
	FROM account_balances b
	JOIN accounts a ON a.id = b.account_id
	LEFT JOIN (
		SELECT currency, sum(amount) AS amount FROM (` + rows + `) AS x (currency, amount) GROUP BY currency
	) AS r ON r.currency = b.currency
	WHERE a.kind = 'system' AND a.name = '` + name + `' AND b.balance <> coalesce(r.amount, 0)`
}

// snapshot sees the database at one moment, so a payment that commits between two queries
// can't look like a discrepancy.
var snapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func (s *Store) inSnapshot(ctx context.Context, fn func(tx pgx.Tx) error) error {
	if s.tx != nil {
		return fn(s.tx)
	}
	return pgx.BeginTxFunc(ctx, s.reports, snapshot, fn)
}

// Reconcile runs every check. It changes nothing: a person decides how to put things right.
func (s *Store) Reconcile(ctx context.Context) (Reconciliation, error) {
	r := Reconciliation{Discrepancies: []Discrepancy{}}
	err := s.inSnapshot(ctx, func(tx pgx.Tx) error {
		for _, check := range checks {
			found, total, err := findDiscrepancies(ctx, tx, check)
			if err != nil {
				return err
			}
			r.Found += total
			r.Discrepancies = append(r.Discrepancies, found...)
		}
		return nil
	})
	if err != nil {
		return Reconciliation{}, fmt.Errorf("reconcile: %w", err)
	}
	return r, nil
}

func findDiscrepancies(ctx context.Context, tx pgx.Tx, query string, args ...any) (found []Discrepancy, total int64, err error) {
	rows, _ := tx.Query(ctx, `SELECT *, count(*) OVER () FROM (`+query+`) AS f (kind, ref, currency, expected, actual)
		ORDER BY kind, ref, currency LIMIT `+fmt.Sprint(maxListed), args...)
	found, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Discrepancy, error) {
		var d Discrepancy
		return d, row.Scan(&d.Check, &d.Ref, &d.Currency, &d.Expected, &d.Actual, &total)
	})
	return found, total, err
}

// RunReconciliation is Reconcile as a job. The findings go to the job's history and the logs.
func (s *Store) RunReconciliation(ctx context.Context) (any, error) {
	r, err := s.Reconcile(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range r.Discrepancies {
		slog.ErrorContext(ctx, "the books are off", "check", d.Check, "ref", d.Ref,
			"currency", d.Currency, "expected", d.Expected, "actual", d.Actual)
	}
	return r, nil
}

// RegisterMetrics reads the last reconciliation from the database, so every copy of the
// service says the same, whichever one ran it.
func RegisterMetrics(pool *pgxpool.Pool) {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "reconciliation_discrepancies",
		Help: "How many things the last reconciliation found wrong. Anything but 0 needs a person.",
	}, func() float64 { return lastFound(pool) })
}

func lastFound(pool *pgxpool.Pool) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var n float64
	err := pool.QueryRow(ctx, `SELECT (summary->>'found')::float8 FROM job_runs
		WHERE job = $1 AND status = 'succeeded' ORDER BY started_at DESC LIMIT 1`, ReconcileJob).Scan(&n)
	if err != nil {
		return math.NaN()
	}
	return n
}
