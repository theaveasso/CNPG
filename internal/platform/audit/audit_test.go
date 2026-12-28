package audit

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/audit/auditdb"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func newLog(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	admin, err := pgx.Connect(t.Context(), postgresURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	name := "log_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name+" TEMPLATE template0"); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.NewPool(t.Context(), strings.Replace(postgresURL, "/auth?", "/"+name+"?", 1), 10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	exec(t, pool, `CREATE TABLE audit_log (
		seq bigint PRIMARY KEY, at timestamptz, actor text, action text, target text, details json,
		client text, request_id text, trace_id text, prev_hash bytea, hash bytea)`)
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func mustRecord(t *testing.T, ctx context.Context, pool *pgxpool.Pool, e Event) {
	t.Helper()
	if err := postgres.InTxRetry(ctx, pool, func(tx pgx.Tx) error { return Record(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}
}

func fill(t *testing.T, pool *pgxpool.Pool, n int) Head {
	t.Helper()
	for range n {
		mustRecord(t, t.Context(), pool, Event{Action: "money.moved", Target: "somewhere", Details: map[string]any{"amount": 5, "note": "<ok> é"}})
	}
	head, err := Verify(t.Context(), pool, Head{})
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func TestRecord(t *testing.T) {
	t.Parallel()
	pool := newLog(t)
	if head, err := Verify(t.Context(), pool, Head{}); err != nil || head.Seq != 0 {
		t.Fatalf("an empty log: %v, %v", head, err)
	}

	id := uuid.New()
	ctx, _ := httpx.WithRequestID(t.Context(), "req-1")
	ctx = clientip.With(ctx, netip.MustParseAddr("203.0.113.9"))
	mustRecord(t, ctx, pool, Event{Actor: User(id), Action: "login", Target: User(id)})
	mustRecord(t, AsOperator(t.Context()), pool, Event{Action: "role.granted", Details: map[string]any{"role": "reviewer"}})
	mustRecord(t, t.Context(), pool, Event{Action: "login.failed"})

	var got string
	if err := pool.QueryRow(t.Context(), `SELECT string_agg(concat_ws('|', seq, split_part(actor, ':', 1), action, details, client, request_id), ' ' ORDER BY seq) FROM audit_log`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	want := `1|user|login|{}|203.0.113.9|req-1 2|operator|role.granted|{"role":"reviewer"}|| 3|anonymous|login.failed|{}||`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if head, err := Verify(t.Context(), pool, Head{}); err != nil || head.Seq != 3 {
		t.Errorf("verify: %v, %v; want 3 records", head, err)
	}
}

func TestVerifyFindsTheFirstBadRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		sql     string
		seq     int64
		problem string
	}{
		{"changed text", `UPDATE audit_log SET actor = 'user:bob' WHERE seq = 3`, 3, "changed"},
		{"changed details", `UPDATE audit_log SET details = '{"amount":6}' WHERE seq = 3`, 3, "changed"},
		{"changed spaces in details", `UPDATE audit_log SET details = '{ "amount":5,"note":"\u003cok\u003e é"}' WHERE seq = 3`, 3, "changed"},
		{"changed time", `UPDATE audit_log SET at = at + interval '1 microsecond' WHERE seq = 2`, 2, "changed"},
		{"moved text to another column", `UPDATE audit_log SET action = 'money.', target = 'movedsomewhere' WHERE seq = 3`, 3, "changed"},
		{"removed the first", `DELETE FROM audit_log WHERE seq = 1`, 1, "missing"},
		{"removed one", `DELETE FROM audit_log WHERE seq = 3`, 3, "missing"},
		{"removed one and closed the gap", `DELETE FROM audit_log WHERE seq = 3; UPDATE audit_log SET seq = seq - 1 WHERE seq > 3`, 3, "changed"},
		{"removed the end", `DELETE FROM audit_log WHERE seq > 4`, 5, "missing"},
		{"two changes", `UPDATE audit_log SET actor = 'x' WHERE seq IN (2, 5)`, 2, "changed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pool := newLog(t)
			head := fill(t, pool, 5)
			exec(t, pool, tt.sql)
			_, err := Verify(t.Context(), pool, head)
			broken, ok := errors.AsType[*BrokenError](err)
			if !ok || broken.Seq != tt.seq || !strings.Contains(broken.Problem, tt.problem) {
				t.Errorf("err = %v, want record %d %s", err, tt.seq, tt.problem)
			}
		})
	}
}

func TestVerifyFindsARewrittenLog(t *testing.T) {
	t.Parallel()
	pool := newLog(t)
	before := fill(t, pool, 3)
	exec(t, pool, `TRUNCATE audit_log`)
	after := fill(t, pool, 5)
	if _, err := Verify(t.Context(), pool, after); err != nil {
		t.Errorf("the new chain alone: %v", err)
	}
	_, err := Verify(t.Context(), pool, before)
	if broken, ok := errors.AsType[*BrokenError](err); !ok || broken.Seq != 3 {
		t.Errorf("against the head from before: err = %v, want record 3 to be wrong", err)
	}

	exec(t, pool, `UPDATE audit_log SET prev_hash = decode('00', 'hex') WHERE seq = 2`)
	if _, err := Verify(t.Context(), pool, Head{}); err == nil {
		t.Error("a record with another hash before it: no error")
	}
}

func TestVerifyFindsARecordWithANewHash(t *testing.T) {
	t.Parallel()
	pool := newLog(t)
	fill(t, pool, 5)
	page, err := auditdb.New(pool).ListAfter(t.Context(), auditdb.ListAfterParams{After: 2, PageSize: 1})
	if err != nil || len(page) != 1 {
		t.Fatalf("record 3: %v, %v", page, err)
	}
	forged := page[0]
	forged.Actor = "user:bob"
	sum, err := hash(forged)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE audit_log SET actor = $1, hash = $2 WHERE seq = 3`, forged.Actor, sum); err != nil {
		t.Fatal(err)
	}
	_, err = Verify(t.Context(), pool, Head{})
	if broken, ok := errors.AsType[*BrokenError](err); !ok || broken.Seq != 4 || !strings.Contains(broken.Problem, "doesn't follow") {
		t.Errorf("err = %v, want record 4 not to follow record 3", err)
	}
}

func TestRecordConcurrently(t *testing.T) {
	t.Parallel()
	pool := newLog(t)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			err := postgres.InTxRetry(t.Context(), pool, func(tx pgx.Tx) error {
				if err := Record(t.Context(), tx, Event{Action: "race"}); err != nil {
					return err
				}
				if i%4 == 0 {
					return errors.New("rolled back")
				}
				return nil
			})
			if (err != nil) != (i%4 == 0) {
				t.Errorf("record: %v", err)
			}
		})
	}
	wg.Wait()
	if head, err := Verify(t.Context(), pool, Head{}); err != nil || head.Seq != 30 {
		t.Errorf("%d records, %v; want 30 in one chain", head.Seq, err)
	}
}

func TestVerifyReadsEveryPage(t *testing.T) {
	t.Parallel()
	pool := newLog(t)
	err := postgres.InTxRetry(t.Context(), pool, func(tx pgx.Tx) error {
		for range pageSize + 1 {
			if err := Record(t.Context(), tx, Event{Action: "page"}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if head, err := Verify(t.Context(), pool, Head{}); err != nil || head.Seq != pageSize+1 {
		t.Errorf("%d records, %v; want %d", head.Seq, err, pageSize+1)
	}
	exec(t, pool, `UPDATE audit_log SET actor = 'x' WHERE seq = $1`, pageSize+1)
	if _, err := Verify(t.Context(), pool, Head{}); err == nil {
		t.Error("a change on the second page: no error")
	}
}

func TestAppendOnly(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), postgresURL, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	mustRecord(t, t.Context(), pool, Event{Action: "once"})
	for _, sql := range []string{`UPDATE audit_log SET actor = 'x'`, `DELETE FROM audit_log`, `TRUNCATE audit_log`} {
		if _, err := pool.Exec(t.Context(), sql); err == nil || !strings.Contains(err.Error(), "append only") {
			t.Errorf("%s: err = %v, want it refused, even for the owner", sql, err)
		}
	}
}

func TestParseHead(t *testing.T) {
	t.Parallel()
	head := Head{Seq: 12, Hash: make([]byte, 32)}
	if got, err := ParseHead(head.String()); err != nil || got.String() != head.String() {
		t.Errorf("got %v, %v; want %v", got, err, head)
	}
	for _, s := range []string{"", "12", "12:", "12:zz", "x:" + head.String()[3:], "0:" + head.String()[3:]} {
		if _, err := ParseHead(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
}
