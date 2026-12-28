package wallet

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/fx"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
)

const statementPage = 500

// A StatementLine is one entry and the balance after it. The first and last lines of a
// statement are the opening and closing balance, with no TransactionID.
type StatementLine struct {
	At            time.Time
	Description   string
	Amount        int64 // money in is positive, money out is negative
	Balance       int64
	Currency      string
	TransactionID uuid.UUID
}

// Statement is a wallet's lines from one day to another, both included, in UTC.
func (s *Service) Statement(ctx context.Context, id, from, to string) (iter.Seq2[StatementLine, error], error) {
	var v apperr.ValidationError
	uid := checkUUID("id", id, &v)
	first, last := checkDay("from", from, &v), checkDay("to", to, &v)
	if v.Err() == nil && (last.Before(first) || !last.Before(first.AddDate(1, 0, 0))) {
		v.Add("to", "must be on or after from, and less than a year later")
	}
	if err := v.Err(); err != nil {
		return nil, err
	}
	w, err := s.wallet(ctx, uid)
	if err != nil {
		return nil, err
	}
	return s.store.Statement(ctx, w, first, last.AddDate(0, 0, 1)), nil
}

func checkDay(field, day string, v *apperr.ValidationError) time.Time {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		v.Add(field, "must be a day, like 2026-01-31")
	}
	return t
}

// Statement reads one page of entries at a time, all from the same snapshot, so a long one
// uses little memory and still adds up.
func (s *Store) Statement(ctx context.Context, acc Account, since, until time.Time) iter.Seq2[StatementLine, error] {
	return func(yield func(StatementLine, error) bool) {
		errStopped := errors.New("the reader stopped")
		send := func(l StatementLine) error {
			l.Currency = acc.Currency
			if !yield(l, nil) {
				return errStopped
			}
			return nil
		}
		err := s.inSnapshot(ctx, func(tx pgx.Tx) error {
			q := s.q.WithTx(tx)
			opening, err := q.BalanceBefore(ctx, walletdb.BalanceBeforeParams{AccountID: acc.ID, Before: since})
			if err != nil {
				return fmt.Errorf("opening balance: %w", err)
			}
			closing, err := q.BalanceBefore(ctx, walletdb.BalanceBeforeParams{AccountID: acc.ID, Before: until})
			if err != nil {
				return fmt.Errorf("closing balance: %w", err)
			}
			if err := send(StatementLine{At: since, Description: "opening balance", Balance: opening}); err != nil {
				return err
			}

			balance := opening
			page := walletdb.ListEntriesBetweenParams{AccountID: acc.ID, Until: until, AfterTime: since, PageSize: statementPage}
			for {
				entries, err := q.ListEntriesBetween(ctx, page)
				if err != nil {
					return fmt.Errorf("list entries: %w", err)
				}
				for _, e := range entries {
					amount := e.Amount
					if e.Direction != acc.NormalBalance {
						amount = -amount
					}
					balance += amount
					if err := send(StatementLine{At: e.CreatedAt, Description: e.Description, Amount: amount, Balance: balance, TransactionID: e.TransactionID}); err != nil {
						return err
					}
					page.AfterTime, page.AfterID = e.CreatedAt, e.ID
				}
				if len(entries) < statementPage {
					break
				}
			}
			if balance != closing {
				return fmt.Errorf("the lines add up to %d, but the closing balance is %d", balance, closing)
			}
			return send(StatementLine{At: until, Description: "closing balance", Balance: closing})
		})
		if err != nil && !errors.Is(err, errStopped) {
			yield(StatementLine{}, fmt.Errorf("statement of %s: %w", acc.ID, err))
		}
	}
}

var statementColumns = []string{"date", "description", "amount", "balance", "currency", "transaction_id"}

func (l StatementLine) record() ([]string, error) {
	balance, err := fx.Decimal(l.Balance, l.Currency)
	if err != nil {
		return nil, err
	}
	rec := []string{l.At.UTC().Format(time.RFC3339), cell(l.Description), "", balance, l.Currency, ""}
	if l.TransactionID != uuid.Nil {
		rec[2], _ = fx.Decimal(l.Amount, l.Currency)
		rec[5] = l.TransactionID.String()
	}
	return rec, nil
}

// cell stops a spreadsheet from running text as a formula: with a ' in front, it is only text.
// The wide signs work as formulas in some languages.
func cell(s string) string {
	start := strings.TrimLeftFunc(s, unicode.IsSpace)
	if start != "" && strings.ContainsRune("=+-@＝＋－＠", []rune(start)[0]) {
		return "'" + s
	}
	if s != "" && strings.ContainsRune("\t\r\n", rune(s[0])) {
		return "'" + s
	}
	return s
}

// WriteTrialBalance writes every ledger account's debits and credits up to the end of a day,
// as CSV. The total of each currency has a balance of zero.
func (s *Store) WriteTrialBalance(ctx context.Context, w io.Writer, day time.Time) error {
	var lines []walletdb.TrialBalanceRow
	err := s.inSnapshot(ctx, func(tx pgx.Tx) (err error) {
		lines, err = s.q.WithTx(tx).TrialBalance(ctx, day.AddDate(0, 0, 1))
		return err
	})
	if err != nil {
		return fmt.Errorf("trial balance: %w", err)
	}
	records := [][]string{{"currency", "account", "debits", "credits", "balance"}}
	for _, l := range lines {
		rec := []string{l.Currency, cell(l.Account)}
		for _, amount := range []int64{l.Debits, l.Credits, l.Debits - l.Credits} {
			d, err := fx.Decimal(amount, l.Currency)
			if err != nil {
				return fmt.Errorf("trial balance: %w", err)
			}
			rec = append(rec, d)
		}
		records = append(records, rec)
	}
	return csv.NewWriter(w).WriteAll(records)
}
