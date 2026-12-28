package wallet

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func TestStatementAddsUp(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	alice, dollars := newTestWallet(t, NewService(NewStore(pool)), 0)
	depositOn(t, pool, alice, dollars, 10_000, "2026-02-28T23:59:59.999999Z")
	depositOn(t, pool, alice, dollars, 500, "2026-03-31T23:59:59.999999Z")
	depositOn(t, pool, alice, dollars, 300, "2026-03-01T00:00:00Z")
	depositOn(t, pool, alice, dollars, 7, "2026-04-01T00:00:00Z")

	lines := readStatement(t, alice, dollars, "2026-03-01", "2026-03-31")
	want := []StatementLine{
		{At: at("2026-03-01T00:00:00Z"), Description: "opening balance", Balance: 10_000},
		{At: at("2026-03-01T00:00:00Z"), Description: "deposit", Amount: 300, Balance: 10_300},
		{At: at("2026-03-31T23:59:59.999999Z"), Description: "deposit", Amount: 500, Balance: 10_800},
		{At: at("2026-04-01T00:00:00Z"), Description: "closing balance", Balance: 10_800},
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d: %+v", len(lines), len(want), lines)
	}
	for i, l := range lines {
		w := want[i]
		if !l.At.Equal(w.At) || l.Description != w.Description || l.Amount != w.Amount || l.Balance != w.Balance {
			t.Errorf("line %d = %+v, want %+v", i, l, w)
		}
	}
	next := readStatement(t, alice, dollars, "2026-04-01", "2026-04-01")
	if next[0].Balance != 10_800 || next[len(next)-1].Balance != 10_807 {
		t.Errorf("the next statement goes from %d to %d, want 10800 to 10807", next[0].Balance, next[len(next)-1].Balance)
	}
}

func TestStatementOverManyPages(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	alice, w := newHoldWallet(t, store, 1_000)
	const n = 2*statementPage + 1
	_, err := pool.Exec(t.Context(), `
		WITH tx AS (INSERT INTO transactions (description, created_at)
			SELECT 'deposit', '2026-03-01T12:00:00Z'::timestamptz FROM generate_series(1, $2::int) RETURNING id, created_at)
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency, created_at)
		SELECT tx.id, x.account, x.direction::entry_direction, 3, 'USD', tx.created_at
		FROM tx, (VALUES ($1::uuid, 'credit'), ((SELECT id FROM accounts WHERE name = 'settlement' AND currency = 'USD'), 'debit')) AS x (account, direction)`,
		w.ID, n)
	if err != nil {
		t.Fatal(err)
	}
	lines := readStatement(t, alice, w.ID.String(), "2026-03-01", "2026-03-01")
	if len(lines) != n+2 || lines[n+1].Balance != 3*n {
		t.Errorf("%d lines up to %d, want %d up to %d", len(lines), lines[len(lines)-1].Balance, n+2, 3*n)
	}
	seen := map[uuid.UUID]bool{}
	for _, l := range lines[1 : n+1] {
		if seen[l.TransactionID] {
			t.Fatalf("transaction %s is there twice", l.TransactionID)
		}
		seen[l.TransactionID] = true
	}

	stopped := 0
	it, err := alice.Statement(t.Context(), w.ID.String(), "2026-03-01", "2026-03-01")
	if err != nil {
		t.Fatal(err)
	}
	for range it {
		if stopped++; stopped == 3 {
			break
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	it, err = alice.Statement(ctx, w.ID.String(), "2026-03-01", "2026-03-01")
	if err != nil {
		t.Fatal(err)
	}
	var last error
	for _, err := range it {
		cancel()
		last = err
	}
	if !errors.Is(last, context.Canceled) {
		t.Errorf("cancelled halfway: the last error is %v, want context.Canceled", last)
	}
	for deadline := time.Now().Add(5 * time.Second); pool.Stat().AcquiredConns() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d connections still in use", pool.Stat().AcquiredConns())
		}
	}
}

func TestReportsHaveTheirOwnConnections(t *testing.T) {
	t.Parallel()
	reports := newEmptyDatabase(t)
	alice, dollars := newTestWallet(t, NewService(NewStore(reports)), 500)
	acc, err := alice.Wallet(t.Context(), dollars)
	if err != nil {
		t.Fatal(err)
	}
	payments, err := postgres.NewPool(t.Context(), reports.Config().ConnString(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(payments.Close)
	busy, err := payments.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Release()

	store := NewStore(payments).ReportsOn(reports)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	for name, report := range map[string]func(ctx context.Context) error{
		"statement": func(ctx context.Context) error {
			for _, err := range store.Statement(ctx, acc, today, today.AddDate(0, 0, 2)) {
				if err != nil {
					return err
				}
			}
			return nil
		},
		"trial balance": func(ctx context.Context) error { return store.WriteTrialBalance(ctx, io.Discard, today) },
		"reconcile": func(ctx context.Context) error {
			_, err := store.Reconcile(ctx)
			return err
		},
		"reconcile job": func(ctx context.Context) error {
			_, err := store.RunReconciliation(ctx)
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		if err := report(ctx); err != nil {
			t.Errorf("%s, while payments use every other connection: %v", name, err)
		}
		cancel()
	}
}

func TestStatementRefuses(t *testing.T) {
	t.Parallel()
	svc := NewService(NewStore(newTestPool(t)))
	alice, dollars := newTestWallet(t, svc, 100)
	bob, _ := newTestWallet(t, svc, 0)
	if _, err := bob.Statement(t.Context(), dollars, "2026-01-01", "2026-01-31"); !errors.Is(err, ErrWalletNotFound) {
		t.Errorf("someone else's wallet: err = %v, want ErrWalletNotFound", err)
	}
	for _, tt := range []struct{ name, from, to, field string }{
		{"no from", "", "2026-01-31", "from"},
		{"not a day", "2026-01-01", "31/01/2026", "to"},
		{"backwards", "2026-01-31", "2026-01-01", "to"},
		{"more than a year", "2026-01-01", "2027-01-01", "to"},
	} {
		_, err := alice.Statement(t.Context(), dollars, tt.from, tt.to)
		wantInvalid(t, err, tt.field)
	}
	if _, err := alice.Statement(t.Context(), dollars, "2026-01-01", "2026-12-31"); err != nil {
		t.Errorf("a whole year: %v", err)
	}
}

func TestStatementCells(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"deposit", "deposit"},
		{"rent = 500", "rent = 500"},
		{"", ""},
		{`=HYPERLINK("https://evil.example","Refund")`, `'=HYPERLINK("https://evil.example","Refund")`},
		{"+1 555 0100", "'+1 555 0100"},
		{"-2+3", "'-2+3"},
		{"@SUM(A1:A9)", "'@SUM(A1:A9)"},
		{"  =1+1", "'  =1+1"},
		{"\t=1+1", "'\t=1+1"},
		{"\r\n=1+1", "'\r\n=1+1"},
		{"\ttext", "'\ttext"},
		{"＝1+1", "'＝1+1"},
		{"\u00a0=1+1", "'\u00a0=1+1"},
	}
	for _, tt := range tests {
		if got := cell(tt.in); got != tt.want {
			t.Errorf("cell(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	rec, err := StatementLine{Description: "=1+1", Amount: -5, Balance: 995, Currency: "USD", TransactionID: uuid.New()}.record()
	if err != nil || rec[1] != "'=1+1" || rec[2] != "-0.05" || rec[3] != "9.95" {
		t.Errorf("record = %q, %v", rec, err)
	}
}

func TestTrialBalance(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	alice, dollars, riel := newTraveller(t, pool, fxTest, 50_000)
	if _, err := alice.Convert(t.Context(), newQuote(t, alice, QuoteRequest{From: dollars, To: riel, SellAmount: 10_000})); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := alice.store.WriteTrialBalance(t.Context(), &out, time.Now().UTC().Truncate(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	want := `currency,account,debits,credits,balance
KHR,customer wallets,0.00,399000.00,-399000.00
KHR,fx,399000.00,0.00,399000.00
KHR,total,399000.00,399000.00,0.00
USD,customer wallets,100.50,500.00,-399.50
USD,fx,0.00,100.00,-100.00
USD,fx_fees,0.00,0.50,-0.50
USD,settlement,500.00,0.00,500.00
USD,total,600.50,600.50,0.00
`
	if out.String() != want {
		t.Errorf("trial balance:\n%s\nwant:\n%s", out.String(), want)
	}
	if _, err := csv.NewReader(strings.NewReader(out.String())).ReadAll(); err != nil {
		t.Error(err)
	}
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func readStatement(t *testing.T, svc *Service, id, from, to string) []StatementLine {
	t.Helper()
	lines, err := svc.Statement(t.Context(), id, from, to)
	if err != nil {
		t.Fatalf("statement: %v", err)
	}
	var out []StatementLine
	for l, err := range lines {
		if err != nil {
			t.Fatalf("statement: %v", err)
		}
		out = append(out, l)
	}
	return out
}
