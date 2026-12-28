package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/testkit"
	"github.com/theaveasso/cnpg/internal/wallet"
)

var walletURL, transferURL string

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		walletURL = k.Postgres("wallet")
		transferURL = k.Postgres("transfer")
	})
}

func newPool(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), url, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestCheck(t *testing.T) {
	wallets, transfers := newPool(t, walletURL), newPool(t, transferURL)
	svc := wallet.NewService(wallet.NewStore(wallets))
	usd := func(n int64) wallet.Money { return wallet.Money{Amount: n, Currency: "USD"} }
	exec := func(pool *pgxpool.Pool, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	newWallet := func() string {
		t.Helper()
		acc, err := svc.CreateWallet(t.Context(), uuid.NewString(), "USD")
		if err != nil {
			t.Fatal(err)
		}
		return acc.ID.String()
	}
	alice, bob := newWallet(), newWallet()
	if _, err := svc.Deposit(t.Context(), alice, usd(1000)); err != nil {
		t.Fatal(err)
	}
	transfer := func(status, failure string, amount int64) string {
		t.Helper()
		id := uuid.NewString()
		exec(transfers, `INSERT INTO transfers (id, owner_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, status, failure_code)
			VALUES ($1::text::uuid, gen_random_uuid(), $1::text, $2, $3, $4, 'USD', $5::text::transfer_status, $6)`, id, alice, bob, amount, status, failure)
		return id
	}
	hold := func(id string, amount int64) {
		t.Helper()
		if _, err := svc.PlaceHold(t.Context(), id, alice, usd(amount), 0); err != nil {
			t.Fatal(err)
		}
	}
	capture := func(id, to string) {
		t.Helper()
		if _, err := svc.CaptureHold(t.Context(), id, to); err != nil {
			t.Fatal(err)
		}
	}
	paid := transfer("completed", "", 10)
	hold(paid, 10)
	capture(paid, bob)
	refused := transfer("failed", "risk_declined", 10)
	given := transfer("failed", "review_rejected", 10)
	hold(given, 10)
	if _, err := svc.ReleaseHold(t.Context(), given); err != nil {
		t.Fatal(err)
	}
	const (
		review = `UPDATE transfers SET status = 'in_review', failure_code = '', review_expires_at = now() + interval '1 hour' WHERE id = $1`
		fail   = `UPDATE transfers SET status = 'failed', failure_code = 'x', review_expires_at = NULL WHERE id = $1`
	)
	waiting := transfer("failed", "x", 10)
	hold(waiting, 10)
	exec(transfers, review, waiting)
	exec(wallets, `UPDATE outbox SET published_at = now()`)

	tests := []struct {
		name string
		do   func() (undo func(), ref string)
		want string
	}{
		{"nothing", func() (func(), string) { return func() {}, "" }, ""},
		{"a stuck transfer", func() (func(), string) {
			id := transfer("pending", "", 5)
			return func() { exec(transfers, `DELETE FROM transfers WHERE id = $1`, id) }, id
		}, "stuck transfer: "},
		{"an event that stays", func() (func(), string) {
			id := uuid.NewString()
			exec(transfers, `INSERT INTO outbox (event_id, subject, payload) VALUES ($1, 'x', '{}')`, id)
			return func() { exec(transfers, `DELETE FROM outbox`) }, id
		}, "event that transfer didn't publish: "},
		{"completed for nothing", func() (func(), string) {
			exec(transfers, `UPDATE transfers SET status = 'completed', failure_code = '' WHERE id = $1`, refused)
			return func() {
				exec(transfers, `UPDATE transfers SET status = 'failed', failure_code = 'x' WHERE id = $1`, refused)
			}, refused
		}, "completed transfer that moved no money: "},
		{"another amount", func() (func(), string) {
			exec(transfers, `UPDATE transfers SET amount = 11 WHERE id = $1`, paid)
			return func() { exec(transfers, `UPDATE transfers SET amount = 10 WHERE id = $1`, paid) }, paid
		}, "completed transfer that moved other money: "},
		{"failed, and the money is gone", func() (func(), string) {
			exec(transfers, `UPDATE transfers SET status = 'failed', failure_code = 'x' WHERE id = $1`, paid)
			return func() {
				exec(transfers, `UPDATE transfers SET status = 'completed', failure_code = '' WHERE id = $1`, paid)
			}, paid
		}, "failed transfer with a hold that is captured: "},
		{"in review, with nothing on hold", func() (func(), string) {
			exec(transfers, review, refused)
			return func() { exec(transfers, fail, refused) }, refused
		}, "transfer in review with no money on hold: "},
		{"in review, and the money went back", func() (func(), string) {
			exec(transfers, review, given)
			return func() { exec(transfers, fail, given) }, given
		}, "transfer in review with a hold that is released: "},
		{"a stored balance that is off", func() (func(), string) {
			if _, err := wallet.NewStore(wallets).SnapshotBalances(t.Context()); err != nil {
				t.Fatal(err)
			}
			exec(wallets, `UPDATE balance_snapshots SET balance = balance + 1 WHERE account_id = $1`, bob)
			return func() { exec(wallets, `TRUNCATE balance_snapshots`) }, bob
		}, "stored_balance: "},
		{"money held for nobody", func() (func(), string) {
			id := uuid.NewString()
			hold(id, 7)
			exec(wallets, `UPDATE outbox SET published_at = now()`)
			return func() {
				transfer := `INSERT INTO transfers (id, owner_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, status, failure_code)
					VALUES ($1::text::uuid, gen_random_uuid(), $1::text, $2, $3, 7, 'USD', 'failed', 'x')`
				exec(transfers, transfer, id, alice, bob)
				if _, err := svc.ReleaseHold(context.Background(), id); err != nil {
					t.Fatal(err)
				}
			}, id
		}, "hold without a transfer: "},
	}
	for _, tt := range tests {
		undo, ref := tt.do()
		var out strings.Builder
		err := check(t.Context(), &out, wallets, transfers, 0, time.Time{})
		undo()
		if tt.want == "" {
			if err != nil || !strings.Contains(out.String(), "4 transfers match") {
				t.Errorf("%s: %v\n%s", tt.name, err, &out)
			}
			continue
		}
		if err == nil || err.Error() != "problems found: 1" || !strings.Contains(out.String(), tt.want+ref) {
			t.Errorf("%s: err = %v and it printed\n%swant %s%s", tt.name, err, &out, tt.want, ref)
		}
	}

	old := uuid.NewString()
	hold(old, 7)
	exec(wallets, `UPDATE holds SET created_at = now() - interval '1 hour' WHERE id = $1`, old)
	exec(wallets, `UPDATE outbox SET published_at = now()`)
	exec(transfers, `UPDATE transfers SET created_at = now() - interval '1 hour' WHERE id = $1`, paid)
	var recent strings.Builder
	if err := check(t.Context(), &recent, wallets, transfers, 0, time.Now().Add(-time.Minute)); err != nil {
		t.Errorf("only the recent ones: %v\n%s", err, &recent)
	}

	slow := transfer("pending", "", 5)
	time.AfterFunc(300*time.Millisecond, func() {
		transfers.Exec(context.Background(), `UPDATE transfers SET status = 'failed', failure_code = 'x' WHERE id = $1`, slow)
	})
	var out strings.Builder
	if err := check(t.Context(), &out, wallets, transfers, 10*time.Second, time.Now().Add(-time.Minute)); err != nil {
		t.Errorf("a transfer that ends in time: %v\n%s", err, &out)
	}
}
