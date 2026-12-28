package wallet

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const settlementHeader = "provider_ref,reference,amount,currency,paid_at\n"

func importFile(t *testing.T, store *Store, day string, lines ...string) Settlement {
	t.Helper()
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.ImportSettlement(t.Context(), strings.NewReader(settlementHeader+strings.Join(lines, "\n")), "test.csv", d)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	return s
}

func depositOn(t *testing.T, pool *pgxpool.Pool, svc *Service, wallet string, amount int64, at string) string {
	t.Helper()
	d, err := svc.Deposit(t.Context(), wallet, usd(amount))
	if err != nil {
		t.Fatalf("deposit: %v", err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, sql := range []string{
		`SET LOCAL session_replication_role = replica`,
		`UPDATE transactions SET created_at = '` + at + `' WHERE id = '` + d.ID.String() + `'`,
		`UPDATE entries SET created_at = '` + at + `' WHERE transaction_id = '` + d.ID.String() + `'`,
	} {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatalf("move the deposit to %s: %v", at, err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return d.ID.String()
}

func countRows(t *testing.T, pool *pgxpool.Pool, table string) (n int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestImportSettlement(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	alice, dollars := newTestWallet(t, NewService(store), 0)
	same := depositOn(t, pool, alice, dollars, 1_000, "2026-03-01T09:00:00Z")
	missing := depositOn(t, pool, alice, dollars, 2_000, "2026-03-01T10:00:00Z")
	different := depositOn(t, pool, alice, dollars, 3_000, "2026-03-01T11:00:00Z")
	twice := depositOn(t, pool, alice, dollars, 4_000, "2026-03-01T12:00:00Z")
	riel := depositOn(t, pool, alice, dollars, 5_000, "2026-03-01T13:00:00Z")
	depositOn(t, pool, alice, dollars, 6_000, "2026-03-02T00:00:00Z")

	file := []string{
		"pay_1," + strings.ToUpper(same) + ",1000,USD,2026-03-01T09:00:01Z",
		"pay_3," + different + ",2999,USD,2026-03-01T11:00:01Z",
		"pay_4," + twice + ",4000,USD,2026-03-01T12:00:01Z",
		"pay_5," + twice + ",4000,USD,2026-03-01T12:00:02Z",
		"pay_6," + riel + ",5000,KHR,2026-03-01T13:00:01Z",
		"pay_7,,700,USD,2026-03-01T14:00:00Z",
		"pay_8,INV-9,800,USD,2026-03-01T15:00:00Z",
	}
	want := []string{
		"settlement_different " + different + " USD 3000 2999",
		"settlement_different " + riel + " KHR 0 5000",
		"settlement_different " + riel + " USD 5000 0",
		"settlement_different " + twice + " USD 4000 8000",
		"settlement_extra pay_7 USD 0 700",
		"settlement_extra pay_8 USD 0 800",
		"settlement_missing " + missing + " USD 2000 0",
	}
	slices.Sort(want)
	for i := range 2 {
		s := importFile(t, store, "2026-03-01", file...)
		if got := found(s.Reconciliation); !slices.Equal(got, want) {
			t.Errorf("import %d found\n%s\nwant\n%s", i+1, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if s.Repeated != (i == 1) || s.Lines != 7 || s.Matched != 1 {
			t.Errorf("import %d: %+v, want 7 lines, 1 match, and repeated only the second time", i+1, s)
		}
	}
	if files, lines := countRows(t, pool, "settlement_files"), countRows(t, pool, "settlement_lines"); files != 1 || lines != 7 {
		t.Errorf("%d files and %d lines saved, want 1 and 7", files, lines)
	}
	var recorded string
	err := pool.QueryRow(t.Context(), `SELECT string_agg(concat_ws(' ', action, target, details->>'lines', details->>'problems'), ', ') FROM audit_log`).Scan(&recorded)
	if want := "settlement.imported settlement:2026-03-01 7 " + strconv.Itoa(len(want)); err != nil || recorded != want {
		t.Errorf("audit log: %q, %v; want one record, %q", recorded, err, want)
	}

	r, err := store.Reconcile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := found(r); !slices.Equal(got, want) {
		t.Errorf("the nightly check found %q, want the same", got)
	}

	late := importFile(t, store, "2026-03-02", "pay_2,"+missing+",2000,USD,2026-03-02T00:00:05Z")
	if late.Matched != 1 || late.Found != 1 {
		t.Errorf("next day: %+v, want the late payment matched and that day's own deposit missing", late)
	}
}

func TestImportSettlementPaidAgainLater(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	alice, dollars := newTestWallet(t, NewService(store), 0)
	twice := depositOn(t, pool, alice, dollars, 500, "2026-03-01T10:00:00Z")
	parts := depositOn(t, pool, alice, dollars, 700, "2026-03-01T11:00:00Z")

	first := importFile(t, store, "2026-03-01",
		"pay_1,"+twice+",500,USD,2026-03-01T10:00:01Z", "pay_2,"+parts+",300,USD,2026-03-01T11:00:01Z")
	if got, want := found(first.Reconciliation), "settlement_different "+parts+" USD 700 300"; first.Matched != 1 || !slices.Equal(got, []string{want}) {
		t.Errorf("first day: %d matched, found %q; want 1 and %q", first.Matched, got, want)
	}

	again := []string{"pay_3," + twice + ",500,USD,2026-03-02T10:00:01Z", "pay_4," + parts + ",400,USD,2026-03-02T11:00:01Z"}
	want := []string{"settlement_different " + twice + " USD 500 1000"}
	for i := range 2 {
		s := importFile(t, store, "2026-03-02", again...)
		if got := found(s.Reconciliation); s.Matched != 1 || s.Found != 1 || !slices.Equal(got, want) {
			t.Errorf("next day, import %d: %d matched, %d found %q; want 1 matched and %q", i+1, s.Matched, s.Found, got, want)
		}
	}
	var problems string
	err := pool.QueryRow(t.Context(), `SELECT details->>'problems' FROM audit_log WHERE target = 'settlement:2026-03-02'`).Scan(&problems)
	if err != nil || problems != "1" {
		t.Errorf("the audit log says %q problems, %v; want 1", problems, err)
	}
	if s := importFile(t, store, "2026-03-03"); s.Matched != 0 || s.Found != 0 {
		t.Errorf("a day that has nothing to do with it: %+v", s)
	}
}

func TestMissingPaymentHasTwoDays(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	alice, dollars := newTestWallet(t, NewService(store), 0)
	yesterday := time.Now().UTC().Add(-24 * time.Hour)
	depositOn(t, pool, alice, dollars, 500, yesterday.Format(time.RFC3339))

	if s := importFile(t, store, yesterday.Format(time.DateOnly)); s.Found != 1 {
		t.Errorf("import found %d, want the missing payment", s.Found)
	}
	if r, err := store.Reconcile(t.Context()); err != nil || r.Found != 0 {
		t.Errorf("nightly check found %d, %v; want it to wait", r.Found, err)
	}
	if _, err := alice.Deposit(t.Context(), dollars, usd(100)); err != nil {
		t.Fatal(err)
	}
	if s := importFile(t, store, yesterday.Format(time.DateOnly)); s.Found != 1 {
		t.Errorf("after a deposit on a day with no file: found %d, want 1", s.Found)
	}
}

func TestImportSettlementAtOnce(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	day, _ := time.Parse(time.DateOnly, "2026-03-01")
	file := settlementHeader + "pay_1,a,100,USD,2026-03-01T09:00:00Z\npay_2,b,200,USD,2026-03-01T09:00:00Z\n"
	repeated := make(chan bool, 10)
	for _, err := range inParallel(10, func(int) error {
		s, err := store.ImportSettlement(t.Context(), strings.NewReader(file), "test.csv", day)
		repeated <- s.Repeated
		return err
	}) {
		if err != nil {
			t.Errorf("import: %v", err)
		}
	}
	first := 0
	for range 10 {
		if !<-repeated {
			first++
		}
	}
	if lines := countRows(t, pool, "settlement_lines"); first != 1 || lines != 2 {
		t.Errorf("%d imports saved %d lines, want 1 and 2", first, lines)
	}
}

func TestImportSettlementOverlap(t *testing.T) {
	t.Parallel()
	pool := newEmptyDatabase(t)
	store := NewStore(pool)
	first, second := "pay_1,a,100,USD,2026-03-01T09:00:00.123456789Z", "pay_2,b,200,USD,2026-03-01T10:00:00Z"
	importFile(t, store, "2026-03-01", first)
	if s := importFile(t, store, "2026-03-01", second, first); s.Repeated || s.Found != 2 {
		t.Errorf("a longer file for the same day: %+v, want 2 extra payments", s)
	}
	_, err := store.ImportSettlement(t.Context(),
		strings.NewReader(settlementHeader+"pay_3,c,300,USD,2026-03-01T11:00:00Z\npay_2,b,201,USD,2026-03-01T10:00:00Z"), "test.csv", time.Time{})
	if !errors.Is(err, ErrSettlementChanged) || !strings.Contains(err.Error(), "pay_2") {
		t.Errorf("a changed payment: err = %v, want ErrSettlementChanged about pay_2", err)
	}
	if files, lines := countRows(t, pool, "settlement_files"), countRows(t, pool, "settlement_lines"); files != 2 || lines != 2 {
		t.Errorf("%d files and %d lines, want the refused file to leave nothing", files, lines)
	}
}

func TestParseSettlement(t *testing.T) {
	t.Parallel()
	const good = "pay_1,a,100,USD,2026-03-01T09:00:00Z\n"
	tests := []struct {
		name string
		file string
		want string
	}{
		{"good", settlementHeader + good, ""},
		{"saved by Excel", "\ufeff" + strings.ReplaceAll(settlementHeader+good, "\n", "\r\n"), ""},
		{"other columns and order", "currency,fee,paid_at,amount,reference,provider_ref\nUSD,3,2026-03-01T09:00:00Z,100,a,pay_1\n", ""},
		{"empty", "", "read the header"},
		{"no payments and no day", settlementHeader, "say which day"},
		{"no amount column", "provider_ref,reference,currency,paid_at\n", "no column called amount"},
		{"a line too short", settlementHeader + good + "pay_2,b\n", "line 3: wrong number of fields"},
		{"no reference of its own", settlementHeader + ",a,100,USD,2026-03-01T09:00:00Z\n", "line 2: provider_ref"},
		{"decimal amount", settlementHeader + "pay_1,a,1.00,USD,2026-03-01T09:00:00Z\n", `line 2: amount "1.00"`},
		{"refund", settlementHeader + "pay_1,a,-100,USD,2026-03-01T09:00:00Z\n", `line 2: amount "-100"`},
		{"huge amount", settlementHeader + "pay_1,a,9223372036854775807,USD,2026-03-01T09:00:00Z\n", "line 2: amount"},
		{"currency", settlementHeader + "pay_1,a,100,usd,2026-03-01T09:00:00Z\n", `line 2: currency "usd"`},
		{"time", settlementHeader + "pay_1,a,100,USD,yesterday\n", `line 2: paid_at "yesterday"`},
		{"twice", settlementHeader + good + good, "line 3: pay_1 is in the file twice"},
		{"two days", settlementHeader + good + "pay_2,b,100,USD,2026-03-02T00:00:00Z\n", "line 3: paid on 2026-03-02"},
		{"every bad line", settlementHeader + "pay_1,a,0,USD,2026-03-01T09:00:00Z\npay_2,a,0,USD,2026-03-01T09:00:00Z\n", "\nline 3: amount"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := parseSettlement(strings.NewReader(tt.file), "test.csv", time.Time{})
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("err = %v, want %q", err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			l := f.lines[0]
			if len(f.lines) != 1 || l.providerRef != "pay_1" || l.reference != "a" || l.amount != 100 || l.currency != "USD" ||
				f.day.Format(time.DateOnly) != "2026-03-01" {
				t.Errorf("parsed %+v", f)
			}
		})
	}
}
