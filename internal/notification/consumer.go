package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/platform/events"
)

const (
	handleTimeout     = 10 * time.Second
	maxRetryDelay     = 30 * time.Second
	maxUnknownRetries = 20
)

func (s *Service) Consume(ctx context.Context, js jetstream.JetStream, stream string) (jetstream.ConsumeContext, error) {
	consumer, err := js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:       "notification",
		Description:   "emails users about their money",
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxDeliver:    -1,
	})
	if err != nil {
		return nil, fmt.Errorf("%s consumer: %w", stream, err)
	}
	cc, err := consumer.Consume(func(msg jetstream.Msg) { s.receive(ctx, msg) })
	if err != nil {
		return nil, fmt.Errorf("consume %s: %w", stream, err)
	}
	return cc, nil
}

func (s *Service) receive(ctx context.Context, msg jetstream.Msg) {
	ctx, cancel := context.WithTimeout(ctx, handleTimeout)
	defer cancel()

	var e events.Event
	err := json.Unmarshal(msg.Data(), &e)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrBadEvent, err)
	} else {
		err = s.Handle(ctx, e)
	}
	if err == nil {
		msg.Ack()
		return
	}

	var delivered uint64 = 1
	if meta, metaErr := msg.Metadata(); metaErr == nil {
		delivered = meta.NumDelivered
	}
	log := slog.With("subject", msg.Subject(), "event_id", e.ID, "delivery", delivered, "err", err)
	if errors.Is(err, ErrBadEvent) || (errors.Is(err, ErrUnknown) && delivered >= maxUnknownRetries) {
		log.ErrorContext(ctx, "event given up")
		msg.Term()
		return
	}
	log.InfoContext(ctx, "event not handled, will retry")
	msg.NakWithDelay(min(time.Duration(delivered)*2*time.Second, maxRetryDelay))
}
