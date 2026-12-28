package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/webhook/webhookdb"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	Consumer = "webhook"

	ackWait    = 30 * time.Second
	fanOutWait = 5 * time.Second
)

// FanOut turns each event into one delivery for every endpoint that asked for it.
type FanOut struct {
	q      *webhookdb.Queries
	wake   func()
	logger *slog.Logger
}

func NewFanOut(db webhookdb.DBTX, wake func(), logger *slog.Logger) *FanOut {
	return &FanOut{q: webhookdb.New(db), wake: wake, logger: logger}
}

func (f *FanOut) Consume(ctx context.Context, js jetstream.JetStream, stream string, subjects ...string) (jetstream.ConsumeContext, error) {
	consumer, err := js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:        Consumer,
		Description:    "turns events into webhook deliveries",
		FilterSubjects: subjects,
		DeliverPolicy:  jetstream.DeliverNewPolicy,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        ackWait,
		MaxDeliver:     -1,
		MaxAckPending:  100,
	})
	if err != nil {
		return nil, fmt.Errorf("consumer on %s: %w", stream, err)
	}
	f.logger.Info("consuming", "stream", stream, "subjects", subjects)
	return consumer.Consume(f.handle)
}

func (f *FanOut) handle(msg jetstream.Msg) {
	ctx, cancel := context.WithTimeout(context.Background(), ackWait/2)
	defer cancel()
	ctx, span := tracer.Start(telemetry.Extract(ctx, natsx.HeaderCarrier{Header: msg.Headers()}),
		"process "+msg.Subject(), trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()

	n, err := f.fanOut(ctx, msg.Data())
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
	}
	switch {
	case errors.Is(err, errUndecodable):
		f.logger.ErrorContext(ctx, "dropping an event", "subject", msg.Subject(), "err", err)
		msg.Term()
	case err != nil:
		f.logger.WarnContext(ctx, "fan out failed, retrying", "in", fanOutWait, "err", err)
		msg.NakWithDelay(fanOutWait)
	default:
		if n > 0 {
			f.wake()
		}
		msg.Ack()
	}
}

func (f *FanOut) fanOut(ctx context.Context, data []byte) (int64, error) {
	n, wanted, err := noticeFor(data)
	if err != nil || !wanted {
		return 0, err
	}
	payload, err := json.Marshal(n.payload)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errUndecodable, err)
	}
	return f.q.FanOut(ctx, webhookdb.FanOutParams{
		OwnerID:      n.ownerID,
		EventID:      n.payload.ID,
		EventType:    n.payload.Type,
		Payload:      payload,
		TraceContext: telemetry.Carry(ctx),
	})
}
