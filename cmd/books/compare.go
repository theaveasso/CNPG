package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	unfinishedSQL = `SELECT id::text FROM transfers WHERE status IN ('pending', 'held', 'releasing') ORDER BY created_at`
	unsentSQL     = `SELECT event_id::text FROM outbox WHERE published_at IS NULL ORDER BY seq`

	settlePoll = 500 * time.Millisecond
)

// settle waits for unfinished transfers and unsent events, and reports what is left of them.
func settle(ctx context.Context, wallets, transfers *pgxpool.Pool, wait time.Duration, found func(what, ref string)) error {
	deadline := time.Now().Add(wait)
	for {
		left := 0
		last := time.Now().After(deadline)
		for _, q := range []struct {
			what string
			pool *pgxpool.Pool
			sql  string
		}{
			{"stuck transfer", transfers, unfinishedSQL},
			{"event that transfer didn't publish", transfers, unsentSQL},
			{"event that wallet didn't publish", wallets, unsentSQL},
		} {
			rows, _ := q.pool.Query(ctx, q.sql)
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return fmt.Errorf("look for unfinished work: %w", err)
			}
			left += len(ids)
			if last {
				for _, id := range ids {
					found(q.what, id)
				}
			}
		}
		if left == 0 || last {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(settlePoll):
		}
	}
}

// printDurations is what people waited for, from the request to the end. The load test only
// sees that for transfers that answer.
func printDurations(ctx context.Context, w io.Writer, transfers *pgxpool.Pool, after time.Time) error {
	rows, err := transfers.Query(ctx, `
		SELECT status::text, count(*),
			(percentile_cont(ARRAY[0.5, 0.95, 0.99, 1]) WITHIN GROUP (ORDER BY 1000 * extract(epoch FROM updated_at - created_at)::float8))::float8[]
		FROM transfers
		WHERE created_at > $1 AND status IN ('completed', 'failed') AND review_expires_at IS NULL
		GROUP BY status ORDER BY status`, after)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int
		var ms []float64
		if err := rows.Scan(&status, &n, &ms); err != nil {
			return err
		}
		fmt.Fprintf(w, "%d transfers %s, from the request to the end: med %.0f ms, p95 %.0f ms, p99 %.0f ms, max %.0f ms.\n",
			n, status, ms[0], ms[1], ms[2], ms[3])
	}
	return rows.Err()
}

// move is a transfer, or the hold that has its ID.
type move struct {
	id       uuid.UUID
	status   string
	amount   int64
	currency string
	from     uuid.UUID
	to       *uuid.UUID
}

const (
	transfersSQL = `SELECT id, status::text, amount, currency, from_wallet_id, to_wallet_id FROM transfers WHERE created_at > $1 ORDER BY id`
	inReviewSQL  = `SELECT EXISTS (SELECT 1 FROM transfers WHERE id = $1 AND status = 'in_review')`
	holdsSQL     = `SELECT id, status::text, amount, currency, wallet_id, settled_to FROM holds WHERE created_at > $1 ORDER BY id`
)

// compare reads both databases in the order of the ID, a row at a time. They can't be read at
// one moment, so while transfers run it only trusts what can't change anymore: a transfer is
// saved before its hold, and a hold is settled before its transfer is finished.
func compare(ctx context.Context, wallets, transfers *pgxpool.Pool, after time.Time, found func(what, ref string)) (int, error) {
	_, err := merge(ctx, wallets, holdsSQL, transfers, transfersSQL, after, func(hold, transfer *move) {
		if transfer == nil {
			found("hold without a transfer", hold.id.String())
		}
	})
	if err != nil {
		return 0, err
	}
	type doubt struct {
		what string
		id   uuid.UUID
	}
	var reviews []doubt
	n, err := merge(ctx, transfers, transfersSQL, wallets, holdsSQL, after, func(transfer, hold *move) {
		what := mismatch(transfer, hold)
		switch {
		case what == "":
		case transfer.status == "in_review":
			reviews = append(reviews, doubt{what, transfer.id})
		default:
			found(what, transfer.id.String())
		}
	})
	if err != nil {
		return n, err
	}
	// A review can end between the two reads. Its transfer moves on before its hold does.
	for _, d := range reviews {
		var waiting bool
		if err := transfers.QueryRow(ctx, inReviewSQL, d.id).Scan(&waiting); err != nil {
			return n, err
		}
		if waiting {
			found(d.what, d.id.String())
		}
	}
	return n, nil
}

func mismatch(transfer, hold *move) string {
	switch transfer.status {
	case "completed":
		switch {
		case hold == nil:
			return "completed transfer that moved no money"
		case hold.status != "captured":
			return "completed transfer with a hold that is " + hold.status
		case hold.amount != transfer.amount || hold.currency != transfer.currency || hold.from != transfer.from || *hold.to != *transfer.to:
			return "completed transfer that moved other money"
		}
	case "failed":
		if hold != nil && hold.status != "released" {
			return "failed transfer with a hold that is " + hold.status
		}
	case "in_review":
		switch {
		case hold == nil:
			return "transfer in review with no money on hold"
		case hold.status != "held":
			return "transfer in review with a hold that is " + hold.status
		}
	}
	return ""
}

// merge calls fn with every row of a that is newer than after, and the row of b with the same ID or nil. The query on a
// starts first, so b is at least as new.
func merge(ctx context.Context, a *pgxpool.Pool, aSQL string, b *pgxpool.Pool, bSQL string, after time.Time, fn func(a, b *move)) (int, error) {
	left, err := open(ctx, a, aSQL, after)
	if err != nil {
		return 0, err
	}
	defer left.close()
	right, err := open(ctx, b, bSQL, time.Time{})
	if err != nil {
		return 0, err
	}
	defer right.close()

	n := 0
	other, err := right.next()
	if err != nil {
		return 0, err
	}
	for {
		row, err := left.next()
		if err != nil || row == nil {
			return n, err
		}
		for other != nil && bytes.Compare(other.id[:], row.id[:]) < 0 {
			if other, err = right.next(); err != nil {
				return n, err
			}
		}
		n++
		if other != nil && other.id == row.id {
			fn(row, other)
		} else {
			fn(row, nil)
		}
	}
}

type moves struct{ rows pgx.Rows }

func open(ctx context.Context, pool *pgxpool.Pool, sql string, after time.Time) (moves, error) {
	rows, err := pool.Query(ctx, sql, after)
	return moves{rows}, err
}

func (m moves) next() (*move, error) {
	if !m.rows.Next() {
		return nil, m.rows.Err()
	}
	var v move
	return &v, m.rows.Scan(&v.id, &v.status, &v.amount, &v.currency, &v.from, &v.to)
}

func (m moves) close() { m.rows.Close() }
