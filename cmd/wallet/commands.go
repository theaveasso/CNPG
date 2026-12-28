package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/fx"
	"github.com/theaveasso/cnpg/internal/platform/audit"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/outbox"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/wallet"
)

const retentionJob = "retention"

func walletJobs(pool *pgxpool.Pool, store *wallet.Store, cfg jobsConfig) []jobs.Job {
	return []jobs.Job{
		{
			Name:    wallet.ReconcileJob,
			Every:   cfg.ReconcileEvery,
			At:      cfg.ReconcileAt,
			Timeout: time.Hour,
			Run:     store.RunReconciliation,
		},
		{
			Name:    wallet.BalancesJob,
			Every:   cfg.BalancesEvery,
			Timeout: 10 * time.Minute,
			Run:     store.RunBalanceSnapshots,
		},
		{
			Name:    retentionJob,
			Every:   time.Hour,
			Timeout: 10 * time.Minute,
			Run: jobs.Retention(
				outbox.Published(pool, cfg.OutboxRetention),
				idempotency.NewStore(pool, nil).Expired(),
				store.OldQuotes(),
				jobs.OldRuns(pool),
			),
		},
	}
}

// commands do one thing on the wallet's database and exit. They need no other setting.
type commands struct {
	job          *string
	settlement   *string
	trialBalance *bool
	day          *string
}

func registerCommands() commands {
	return commands{
		job:          flag.String("run-job", "", "run a job now, reconcile, balances or retention, and exit"),
		settlement:   flag.String("import-settlement", "", "import a CSV `file` from the payment provider, compare it with our deposits, and exit"),
		trialBalance: flag.Bool("trial-balance", false, "print a trial balance as CSV, and exit"),
		day:          flag.String("day", "", "the UTC day for -trial-balance, today by default, or for an empty settlement file"),
	}
}

func (c commands) given() bool {
	return *c.job != "" || *c.settlement != "" || *c.trialBalance
}

func (c commands) run(w io.Writer) error {
	env := config.New(os.LookupEnv)
	url, cfg := databaseURL(env), loadJobs(env)
	if err := env.Err(); err != nil {
		return err
	}
	var day time.Time
	if *c.day != "" {
		var err error
		if day, err = time.Parse(time.DateOnly, *c.day); err != nil {
			return fmt.Errorf("-day must be a day, like 2026-01-31")
		}
	}
	// Logs go to stderr, so the output can be saved to a file.
	logger := logging.New(os.Stderr, logging.Options{Service: "wallet", Version: version, Format: "text"})
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := postgres.Open(ctx, postgres.Options{URL: url, MaxConns: 4, Migrations: db.Migrations("wallet")})
	if err != nil {
		return err
	}
	defer pool.Close()

	switch {
	case *c.job != "":
		summary, err := jobs.NewRunner(pool, logger, walletJobs(pool, wallet.NewStore(pool), cfg)...).RunNow(ctx, *c.job)
		return errors.Join(err, printSummary(w, summary))
	case *c.settlement != "":
		return importSettlement(ctx, w, wallet.NewStore(pool), *c.settlement, day)
	default:
		if day.IsZero() {
			day = time.Now().UTC().Truncate(24 * time.Hour)
		}
		return wallet.NewStore(pool).WriteTrialBalance(ctx, w, day)
	}
}

func importSettlement(ctx context.Context, w io.Writer, store *wallet.Store, path string, day time.Time) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s, err := store.ImportSettlement(audit.AsOperator(ctx), f, filepath.Base(path), day)
	if err != nil {
		return err
	}
	if s.Repeated {
		fmt.Fprintln(w, "This file was already imported. Nothing changed.")
	}
	fmt.Fprintf(w, "%s: %d payments in the file. On that day, %d match our deposits.\n", s.Day.Format(time.DateOnly), s.Lines, s.Matched)
	return printReconciliation(w, s.Reconciliation)
}

func printSummary(w io.Writer, summary any) error {
	switch s := summary.(type) {
	case wallet.Reconciliation:
		return printReconciliation(w, s)
	case wallet.BalanceSnapshots:
		fmt.Fprintf(w, "stored the balances of %d accounts\n", s.Accounts)
	case map[string]int64:
		for _, table := range slices.Sorted(maps.Keys(s)) {
			fmt.Fprintf(w, "deleted %d from %s\n", s[table], table)
		}
	}
	return nil
}

func printReconciliation(w io.Writer, r wallet.Reconciliation) error {
	if r.Found == 0 {
		_, err := fmt.Fprintln(w, "No problems found.")
		return err
	}
	fmt.Fprintf(w, "Problems found: %d\n\n", r.Found)
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "CHECK\tEXPECTED\tACTUAL\tREF")
	for _, d := range r.Discrepancies {
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", d.Check, fx.Format(d.Expected, d.Currency), fx.Format(d.Actual, d.Currency), d.Ref)
	}
	if err := t.Flush(); err != nil {
		return err
	}
	if more := r.Found - int64(len(r.Discrepancies)); more > 0 {
		fmt.Fprintf(w, "\nand %d more\n", more)
	}
	return nil
}
