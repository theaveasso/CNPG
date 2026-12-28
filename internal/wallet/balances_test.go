package wallet

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type accountTotal struct {
	stored int64
	full   int64
}

func totals(t *testing.T, pool *pgxpool.Pool) map[uuid.UUID]accountTotal {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT b.account_id, b.balance, coalesce(sum(CASE WHEN e.direction = a.normal_balance THEN e.amount ELSE -e.amount END), 0)::bigint
		FROM account_balances b
		JOIN accounts a ON a.id = b.account_id
		LEFT JOIN entries e ON e.account_id = a.id
		GROUP BY b.account_id, b.balance`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[uuid.UUID]accountTotal{}
	for rows.Next() {
		var id uuid.UUID
		var total accountTotal
		if err := rows.Scan(&id, &total.stored, &total.full); err != nil {
			t.Fatal(err)
		}
		out[id] = total
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantFullSums(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for id, total := range totals(t, pool) {
		if total.stored != total.full {
			t.Errorf("account %s has a balance of %d, and its entries add up to %d", id, total.stored, total.full)
		}
	}
}

func TestSnapshotsKeepBalances(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
	bob, bobs := newTestWallet(t, NewService(store), 0)

	steps := []struct {
		name string
		do   func() error
	}{
		{"nothing new", func() error { return nil }},
		{"a deposit", func() error {
			_, err := bob.Deposit(t.Context(), bobs, usd(300))
			return err
		}},
		{"an open hold", func() error {
			_, err := alice.PlaceHold(t.Context(), uuid.NewString(), dollars, usd(700), 0)
			return err
		}},
		{"a conversion", func() error {
			_, err := alice.Convert(t.Context(), newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000}))
			return err
		}},
		{"one snapshot lost", func() error {
			_, err := pool.Exec(t.Context(), `DELETE FROM balance_snapshots WHERE account_id = $1`, dollars)
			return err
		}},
		{"a deposit after it", func() error {
			_, err := alice.Deposit(t.Context(), dollars, usd(1))
			return err
		}},
		{"every snapshot lost", func() error {
			_, err := pool.Exec(t.Context(), `TRUNCATE balance_snapshots`)
			return err
		}},
	}
	for _, step := range steps {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		wantFullSums(t, pool)
		if _, err := store.SnapshotBalances(t.Context()); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		wantFullSums(t, pool)
		checkBooks(t, pool)
	}
	wantBalance(t, alice, dollars, 50_000-700-10_050+1)
	wantBalance(t, bob, bobs, 300)

	again, err := store.SnapshotBalances(t.Context())
	if err != nil || again.Accounts != 0 {
		t.Errorf("with no new entries it wrote %d snapshots, %v; want 0", again.Accounts, err)
	}
}

func TestSnapshotWaitsForOpenTransactions(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	alice, w := newHoldWallet(t, store, 0)
	bob, bobs := newTestWallet(t, NewService(store), 0)

	slow, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Rollback(context.Background())
	if _, err := alice.WithTx(slow).Deposit(t.Context(), w.ID.String(), usd(500)); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.Deposit(t.Context(), bobs, usd(70)); err != nil {
		t.Fatal(err)
	}

	stopped, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := store.SnapshotBalances(stopped); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("with an older transaction open: err = %v, want context.DeadlineExceeded", err)
	}
	wantBalance(t, bob, bobs, 70)

	done := make(chan error, 1)
	go func() {
		_, err := store.SnapshotBalances(t.Context())
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := bob.Deposit(t.Context(), bobs, usd(5)); err != nil {
		t.Fatal(err)
	}
	if err := slow.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantBalance(t, alice, w.ID.String(), 500)
	wantBalance(t, bob, bobs, 75)
	wantFullSums(t, pool)
	checkBooks(t, pool)
}
