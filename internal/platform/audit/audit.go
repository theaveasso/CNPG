// Package audit records who did what, in the same transaction as what they did. Each record
// has a hash of itself and of the one before it, so nobody can change the past unnoticed.
package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/audit/auditdb"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"go.opentelemetry.io/otel/trace"
)

const pageSize = 1000

// An Event is something worth asking about later. Never put a password or a token in it.
type Event struct {
	Actor   string // User, or empty for whoever is signed in, or runs the command
	Action  string // like transfer.approved
	Target  string // what it was done to
	Details map[string]any
}

func User(id fmt.Stringer) string { return "user:" + id.String() }

type operatorKey struct{}

// AsOperator is for commands: whoever runs one is the actor.
func AsOperator(ctx context.Context) context.Context {
	name := "unknown"
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	return context.WithValue(ctx, operatorKey{}, "operator:"+name)
}

func actor(ctx context.Context) string {
	if name, ok := ctx.Value(operatorKey{}).(string); ok {
		return name
	}
	if id, ok := authn.UserID(ctx); ok {
		return User(id)
	}
	return "anonymous"
}

// Record adds e to the log. Call it last in tx: other records wait until tx ends.
func Record(ctx context.Context, tx pgx.Tx, e Event) error {
	if err := record(ctx, auditdb.New(tx), e); err != nil {
		return fmt.Errorf("audit %s: %w", e.Action, err)
	}
	return nil
}

func record(ctx context.Context, q *auditdb.Queries, e Event) error {
	if e.Actor == "" {
		e.Actor = actor(ctx)
	}
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	details, err := json.Marshal(e.Details)
	if err != nil {
		return err
	}
	r := auditdb.AuditLog{
		At:        time.Now().UTC().Truncate(time.Microsecond), // as precise as Postgres
		Actor:     e.Actor,
		Action:    e.Action,
		Target:    e.Target,
		Details:   details,
		RequestID: httpx.RequestIDFrom(ctx),
	}
	if addr := clientip.From(ctx); addr.IsValid() {
		r.Client = addr.String()
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.TraceID = sc.TraceID().String()
	}

	if err := q.Lock(ctx); err != nil {
		return err
	}
	head, err := q.Head(ctx)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	r.Seq, r.PrevHash = head.Seq+1, head.Hash
	if r.PrevHash == nil {
		r.PrevHash = []byte{}
	}
	if r.Hash, err = hash(r); err != nil {
		return err
	}
	return q.InsertRecord(ctx, auditdb.InsertRecordParams(r))
}

// hash covers every column but itself. As JSON, one text can't be split over two columns in
// another way and still look the same.
func hash(r auditdb.AuditLog) ([]byte, error) {
	r.Hash = nil
	r.At = r.At.UTC()
	data, err := json.Marshal([]any{
		r.Seq, r.At, r.Actor, r.Action, r.Target, string(r.Details), r.Client, r.RequestID, r.TraceID, r.PrevHash,
	})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}

// A Head is the last record of a log. Whoever can rewrite the whole log can also make a new
// chain, or leave out the end, so keep a Head somewhere else and give it to Verify next time.
type Head struct {
	Seq  int64
	Hash []byte
}

func (h Head) String() string { return fmt.Sprintf("%d:%x", h.Seq, h.Hash) }

func ParseHead(s string) (Head, error) {
	seq, sum, _ := strings.Cut(s, ":")
	n, seqErr := strconv.ParseInt(seq, 10, 64)
	b, hashErr := hex.DecodeString(sum)
	if seqErr != nil || hashErr != nil || n < 1 || len(b) != sha256.Size {
		return Head{}, fmt.Errorf("%q is not what an earlier check printed, like 12:9f86d0 and more", s)
	}
	return Head{Seq: n, Hash: b}, nil
}

// A BrokenError is the first record that is wrong.
type BrokenError struct {
	Seq     int64
	Problem string
}

func (e *BrokenError) Error() string {
	return fmt.Sprintf("the audit log is broken at record %d: %s", e.Seq, e.Problem)
}

// Verify reads the whole log and returns its head. known is the head of an earlier check, if
// there was one.
func Verify(ctx context.Context, pool *pgxpool.Pool, known Head) (Head, error) {
	q := auditdb.New(pool)
	var last Head
	for {
		page, err := q.ListAfter(ctx, auditdb.ListAfterParams{After: last.Seq, PageSize: pageSize})
		if err != nil {
			return last, fmt.Errorf("read the audit log: %w", err)
		}
		for _, r := range page {
			if err := check(r, last, known); err != nil {
				return last, err
			}
			last = Head{Seq: r.Seq, Hash: r.Hash}
		}
		if len(page) < pageSize {
			break
		}
	}
	if last.Seq < known.Seq {
		return last, &BrokenError{last.Seq + 1, fmt.Sprintf("it is missing, and there were %d records before", known.Seq)}
	}
	return last, nil
}

func check(r auditdb.AuditLog, last, known Head) error {
	want, err := hash(r)
	switch {
	case err != nil:
		return err
	case r.Seq != last.Seq+1:
		return &BrokenError{last.Seq + 1, "it is missing"}
	case !bytes.Equal(r.Hash, want):
		return &BrokenError{r.Seq, "it was changed"}
	case !bytes.Equal(r.PrevHash, last.Hash):
		return &BrokenError{r.Seq, "it doesn't follow the record before it, so one of the two was replaced"}
	case r.Seq == known.Seq && !bytes.Equal(r.Hash, known.Hash):
		return &BrokenError{r.Seq, "it isn't the record an earlier check saw, so the log was rewritten"}
	}
	return nil
}
