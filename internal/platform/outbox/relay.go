package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/outbox/outboxdb"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	batchSize    = 100
	pollInterval = 500 * time.Millisecond
)

var tracer = otel.Tracer("github.com/theaveasso/cnpg/internal/platform/outbox")

type Relay struct {
	pool   *pgxpool.Pool
	q      *outboxdb.Queries
	js     jetstream.JetStream
	logger *slog.Logger
}

func NewRelay(pool *pgxpool.Pool, js jetstream.JetStream, logger *slog.Logger) *Relay {
	return &Relay{pool: pool, q: outboxdb.New(pool), js: js, logger: logger}
}

func (r *Relay) Run(ctx context.Context) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		n, err := r.PublishBatch(ctx)
		if err != nil && ctx.Err() == nil {
			r.logger.Warn("outbox relay: will retry", "err", err)
		}
		if n == batchSize {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Relay) PublishBatch(ctx context.Context) (int, error) {
	var published int
	var pubErr error
	err := r.inTx(ctx, func(q *outboxdb.Queries) error {
		rows, err := q.LockUnpublished(ctx, batchSize)
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}

		var seqs []int64
		seqs, pubErr = r.publish(ctx, rows)
		if len(seqs) == 0 {
			return nil
		}
		if err := q.MarkPublished(ctx, seqs); err != nil {
			return fmt.Errorf("mark published: %w", err)
		}
		published = len(seqs)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("outbox: %w", err)
	}
	return published, pubErr
}

func (r *Relay) publish(ctx context.Context, rows []outboxdb.LockUnpublishedRow) ([]int64, error) {
	var seqs []int64
	for _, row := range rows {
		if err := r.publishOne(ctx, row); err != nil {
			return seqs, fmt.Errorf("outbox: publish %s: %w", row.EventID, err)
		}
		seqs = append(seqs, row.Seq)
	}
	return seqs, nil
}

// publishOne continues the trace the event was saved in, and passes it on in the message headers.
func (r *Relay) publishOne(ctx context.Context, row outboxdb.LockUnpublishedRow) error {
	ctx, span := tracer.Start(telemetry.Extract(ctx, row.TraceContext), "publish "+row.Subject, trace.WithSpanKind(trace.SpanKindProducer))
	defer span.End()

	msg := &nats.Msg{Subject: row.Subject, Data: row.Payload, Header: nats.Header{}}
	telemetry.Inject(ctx, natsx.HeaderCarrier{Header: msg.Header})
	_, err := r.js.PublishMsg(ctx, msg, jetstream.WithMsgID(row.EventID.String()))
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

func (r *Relay) inTx(ctx context.Context, fn func(q *outboxdb.Queries) error) error {
	return postgres.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		return fn(r.q.WithTx(tx))
	})
}
