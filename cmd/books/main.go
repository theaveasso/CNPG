// Command books checks the whole system after a load test, or whenever something looks wrong.
// It waits for the work in progress, and then checks that no transfer is stuck, that every
// transfer and the money it moved agree, and that the ledger's own books are right. It only reads.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/wallet"
)

const maxListed = 20

func main() {
	wait := flag.Duration("wait", time.Minute, "how long the work in progress gets to finish")
	since := flag.Duration("since", 0, "only compare the transfers and holds this new. The ledger is always checked whole")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Stdout, *wait, *since); err != nil {
		fmt.Fprintln(os.Stderr, "books:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w io.Writer, wait, since time.Duration) error {
	env := config.New(os.LookupEnv)
	walletURL, transferURL := env.Required("WALLET_DATABASE_URL"), env.Required("TRANSFER_DATABASE_URL")
	if err := env.Err(); err != nil {
		return err
	}
	wallets, err := postgres.NewPool(ctx, walletURL, 2)
	if err != nil {
		return fmt.Errorf("wallet: %w", err)
	}
	defer wallets.Close()
	transfers, err := postgres.NewPool(ctx, transferURL, 2)
	if err != nil {
		return fmt.Errorf("transfer: %w", err)
	}
	defer transfers.Close()
	after := time.Time{}
	if since > 0 {
		after = time.Now().Add(-since)
	}
	return check(ctx, w, wallets, transfers, wait, after)
}

func check(ctx context.Context, w io.Writer, wallets, transfers *pgxpool.Pool, wait time.Duration, after time.Time) error {
	problems := 0
	found := func(what, ref string) {
		if problems++; problems <= maxListed {
			fmt.Fprintf(w, "%s: %s\n", what, ref)
		}
	}

	if err := settle(ctx, wallets, transfers, wait, found); err != nil {
		return err
	}
	if err := printDurations(ctx, w, transfers, after); err != nil {
		return err
	}
	compared, err := compare(ctx, wallets, transfers, after, found)
	if err != nil {
		return fmt.Errorf("compare transfers with holds: %w", err)
	}
	r, err := wallet.NewStore(wallets).Reconcile(ctx)
	if err != nil {
		return err
	}
	for _, d := range r.Discrepancies {
		found(d.Check, fmt.Sprintf("%s: want %d, got %d %s", d.Ref, d.Expected, d.Actual, d.Currency))
	}
	problems += int(r.Found) - len(r.Discrepancies)

	if problems > 0 {
		return fmt.Errorf("problems found: %d", problems)
	}
	fmt.Fprintf(w, "The books balance, no transfer is stuck, and %d transfers match the money they moved.\n", compared)
	return nil
}
