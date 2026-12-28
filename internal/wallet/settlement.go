package wallet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/audit"
)

const (
	maxSettlementAmount   = 1_000_000_000_000
	maxSettlementProblems = 20
)

var (
	settlementColumns = []string{"provider_ref", "reference", "amount", "currency", "paid_at"}

	ErrSettlementChanged = errors.New("the provider changed payments it had already sent")
)

// settlementSQL compares our deposits with the provider's payments, over every file imported.
// The books of a day are only expected to match once its file is in, and only up to the
// moment it was imported.
const settlementSQL = `
WITH ours AS (
	SELECT e.transaction_id::text AS reference, e.currency, e.amount, e.created_at,
		(e.created_at AT TIME ZONE 'UTC')::date AS day
	FROM entries e
	JOIN accounts a ON a.id = e.account_id
	WHERE a.kind = 'system' AND a.name = 'settlement' AND e.direction = 'debit'
), theirs AS (
	SELECT reference, currency, sum(amount)::bigint AS amount,
		min((paid_at AT TIME ZONE 'UTC')::date) AS day,
		string_agg(provider_ref, ' ' ORDER BY provider_ref) AS provider_refs,
		array_agg(provider_ref) AS payments
	FROM settlement_lines
	GROUP BY reference, currency, CASE WHEN reference = '' THEN provider_ref END
), covered AS (
	SELECT day, max(imported_at) AS until FROM settlement_files GROUP BY day
), pairs AS (
	SELECT reference, currency, ours.amount AS our_amount, theirs.amount AS their_amount,
		ours.created_at, ours.day AS our_day, theirs.day AS their_day, provider_refs, payments,
		count(ours.amount) OVER w AS our_count, count(theirs.amount) OVER w AS their_count
	FROM ours FULL JOIN theirs USING (reference, currency)
	WINDOW w AS (PARTITION BY reference)
), settlement AS (
	SELECT CASE
			WHEN our_amount = their_amount THEN 'matched'
			WHEN our_count = 0 THEN 'settlement_extra'
			WHEN their_count = 0 THEN 'settlement_missing'
			ELSE 'settlement_different'
		END AS result,
		CASE WHEN our_count = 0 THEN provider_refs ELSE reference END AS ref,
		currency, coalesce(our_amount, 0) AS expected, coalesce(their_amount, 0) AS actual,
		created_at, our_day, their_day, payments
	FROM pairs
	LEFT JOIN covered ON covered.day = our_day
	WHERE their_count > 0 OR created_at < covered.until
)`

type settlementLine struct {
	providerRef string
	reference   string
	amount      int64
	currency    string
	paidAt      time.Time
}

type settlementFile struct {
	name   string
	day    time.Time
	sha256 [sha256.Size]byte
	lines  []settlementLine
}

type Settlement struct {
	Day      time.Time
	Lines    int
	Repeated bool // this file was already imported, so nothing changed
	Matched  int64
	Reconciliation
}

// inFile is every result of the file's day, and of the payments in it: a second payment for an
// earlier day's deposit belongs to that day.
const inFile = `(our_day = $1 OR their_day = $1 OR payments && $2::text[])`

// ImportSettlement saves what the provider collected on one day, and compares that day and
// those payments with our deposits. day is only needed for a file with no payments. A file is
// saved whole or not at all, and the same one again changes nothing.
func (s *Store) ImportSettlement(ctx context.Context, r io.Reader, name string, day time.Time) (Settlement, error) {
	f, err := parseSettlement(r, name, day)
	if err != nil {
		return Settlement{}, fmt.Errorf("%s: %w", name, err)
	}
	out := Settlement{Day: f.day, Lines: len(f.lines)}
	payments := make([]string, len(f.lines))
	for i, l := range f.lines {
		payments[i] = l.providerRef
	}
	err = s.inPgxTx(ctx, func(tx pgx.Tx) error {
		if out.Repeated, err = saveSettlement(ctx, tx, f); err != nil {
			return err
		}
		out.Discrepancies, out.Found, err = findDiscrepancies(ctx, tx, settlementSQL+`
			SELECT result, ref, currency, expected, actual FROM settlement
			WHERE result <> 'matched' AND `+inFile, f.day, payments)
		if err != nil {
			return fmt.Errorf("compare: %w", err)
		}
		err = tx.QueryRow(ctx, settlementSQL+`
			SELECT count(*) FROM settlement WHERE result = 'matched' AND `+inFile, f.day, payments).Scan(&out.Matched)
		if err != nil || out.Repeated {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{
			Action: "settlement.imported", Target: "settlement:" + f.day.Format(time.DateOnly),
			Details: map[string]any{"file": f.name, "sha256": hex.EncodeToString(f.sha256[:]), "lines": len(f.lines), "problems": out.Found},
		})
	})
	if err != nil {
		return Settlement{}, fmt.Errorf("import settlement: %w", err)
	}
	return out, nil
}

func saveSettlement(ctx context.Context, tx pgx.Tx, f settlementFile) (repeated bool, err error) {
	// Imports take turns.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('settlement', 0))`); err != nil {
		return false, fmt.Errorf("lock: %w", err)
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO settlement_files (day, name, sha256, lines) VALUES ($1, $2, $3, $4)
		ON CONFLICT (day, sha256) DO NOTHING RETURNING id`, f.day, f.name, f.sha256[:], len(f.lines)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("save the file: %w", err)
	}

	n := len(f.lines)
	refs, references, currencies := make([]string, n), make([]string, n), make([]string, n)
	amounts, times := make([]int64, n), make([]time.Time, n)
	for i, l := range f.lines {
		refs[i], references[i], currencies[i], amounts[i], times[i] = l.providerRef, l.reference, l.currency, l.amount, l.paidAt
	}
	rows, _ := tx.Query(ctx, `
		SELECT provider_ref FROM settlement_lines l
		JOIN unnest($1::text[], $2::text[], $3::bigint[], $4::text[], $5::timestamptz[])
			AS n (provider_ref, reference, amount, currency, paid_at) USING (provider_ref)
		WHERE (l.reference, l.amount, l.currency, l.paid_at) IS DISTINCT FROM (n.reference, n.amount, n.currency, n.paid_at)
		ORDER BY provider_ref LIMIT $6`, refs, references, amounts, currencies, times, maxSettlementProblems)
	changed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("compare with earlier files: %w", err)
	}
	if len(changed) > 0 {
		return false, fmt.Errorf("%w: %s", ErrSettlementChanged, strings.Join(changed, ", "))
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO settlement_lines (provider_ref, file_id, reference, amount, currency, paid_at)
		SELECT n.provider_ref, $6, n.reference, n.amount, n.currency, n.paid_at
		FROM unnest($1::text[], $2::text[], $3::bigint[], $4::text[], $5::timestamptz[])
			AS n (provider_ref, reference, amount, currency, paid_at)
		ON CONFLICT (provider_ref) DO NOTHING`, refs, references, amounts, currencies, times, id)
	if err != nil {
		return false, fmt.Errorf("save the payments: %w", err)
	}
	return false, nil
}

// parseSettlement reads the whole file before anything is saved, and reports every bad line.
func parseSettlement(r io.Reader, name string, day time.Time) (settlementFile, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return settlementFile{}, err
	}
	f := settlementFile{name: name, day: day, sha256: sha256.Sum256(data)}
	in := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte("\ufeff"))))
	in.ReuseRecord = true
	header, err := in.Read()
	if err != nil {
		return settlementFile{}, fmt.Errorf("read the header: %w", err)
	}
	var column [5]int
	for i, want := range settlementColumns {
		if column[i] = slices.Index(header, want); column[i] < 0 {
			return settlementFile{}, fmt.Errorf("no column called %s: want %s", want, strings.Join(settlementColumns, ","))
		}
	}

	var problems []error
	seen := map[string]bool{}
	for len(problems) < maxSettlementProblems {
		rec, err := in.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return settlementFile{}, err
		}
		at, _ := in.FieldPos(0)
		var field [5]string
		for i, c := range column {
			field[i] = strings.TrimSpace(rec[c])
		}
		l, err := parseSettlementLine(field)
		paidOn := l.paidAt.UTC().Truncate(24 * time.Hour)
		switch {
		case err != nil:
		case seen[l.providerRef]:
			err = fmt.Errorf("%s is in the file twice", l.providerRef)
		case f.day.IsZero():
			f.day = paidOn
		case !paidOn.Equal(f.day):
			err = fmt.Errorf("paid on %s, but this file is for %s", paidOn.Format(time.DateOnly), f.day.Format(time.DateOnly))
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("line %d: %w", at, err))
			continue
		}
		seen[l.providerRef] = true
		f.lines = append(f.lines, l)
	}
	if len(problems) == 0 && f.day.IsZero() {
		problems = append(problems, errors.New("no payments in it: say which day it is for"))
	}
	return f, errors.Join(problems...)
}

func parseSettlementLine(field [5]string) (settlementLine, error) {
	l := settlementLine{providerRef: field[0], reference: field[1], currency: field[3]}
	if id, err := uuid.Parse(l.reference); err == nil {
		l.reference = id.String()
	}
	var err error
	if l.providerRef == "" {
		return l, errors.New("provider_ref is empty")
	}
	if l.amount, err = strconv.ParseInt(field[2], 10, 64); err != nil || l.amount <= 0 || l.amount > maxSettlementAmount {
		return l, fmt.Errorf("amount %q is not a whole, positive number of minor units", field[2])
	}
	if !currencyCode.MatchString(l.currency) {
		return l, fmt.Errorf("currency %q is not a three letter code", l.currency)
	}
	if l.paidAt, err = time.Parse(time.RFC3339, field[4]); err != nil {
		return l, fmt.Errorf("paid_at %q is not a time like 2026-01-02T15:04:05Z", field[4])
	}
	// As exact as Postgres keeps it, so the same payment in a later file is recognised.
	l.paidAt = l.paidAt.Truncate(time.Microsecond)
	return l, nil
}
