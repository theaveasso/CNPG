package outbox

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"go.opentelemetry.io/otel/trace"
)

type fakeJetStream struct {
	jetstream.JetStream
	failOn    string
	published []string
	headers   map[string]nats.Header
}

func (f *fakeJetStream) PublishMsg(_ context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if msg.Subject == f.failOn {
		return nil, errors.New("nats is down")
	}
	f.published = append(f.published, msg.Subject)
	if f.headers == nil {
		f.headers = map[string]nats.Header{}
	}
	f.headers[msg.Subject] = msg.Header
	return &jetstream.PubAck{}, nil
}

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WALLET_TEST_DATABASE_URL is not set")
	}
	pool, err := postgres.NewPool(t.Context(), dsn, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func addEvents(t *testing.T, pool *pgxpool.Pool, n int) []string {
	t.Helper()
	var subjects []string
	for range n {
		subject := "test." + uuid.NewString()
		_, err := pool.Exec(t.Context(), `INSERT INTO outbox (event_id, subject, payload) VALUES ($1, $2, '{}')`, uuid.New(), subject)
		if err != nil {
			t.Fatalf("insert event: %v", err)
		}
		subjects = append(subjects, subject)
	}
	return subjects
}

func isPublished(t *testing.T, pool *pgxpool.Pool, subject string) bool {
	t.Helper()
	var published bool
	err := pool.QueryRow(t.Context(), `SELECT published_at IS NOT NULL FROM outbox WHERE subject = $1`, subject).Scan(&published)
	if err != nil {
		t.Fatalf("read event: %v", err)
	}
	return published
}

func drain(t *testing.T, r *Relay) error {
	t.Helper()
	for {
		n, err := r.PublishBatch(t.Context())
		if err != nil || n == 0 {
			return err
		}
	}
}

func TestRelayPublishesInOrderOnce(t *testing.T) {
	pool := newTestPool(t)
	js := &fakeJetStream{}
	relay := NewRelay(pool, js, slog.New(slog.DiscardHandler))
	want := addEvents(t, pool, 3)

	for range 2 {
		if err := drain(t, relay); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	var got []string
	for _, s := range js.published {
		if slices.Contains(want, s) {
			got = append(got, s)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("published %v, want %v", got, want)
	}
}

func TestRelayKeepsFailedEvents(t *testing.T) {
	pool := newTestPool(t)
	js := &fakeJetStream{}
	relay := NewRelay(pool, js, slog.New(slog.DiscardHandler))
	subjects := addEvents(t, pool, 3)
	js.failOn = subjects[1]

	if err := drain(t, relay); err == nil {
		t.Fatal("publish succeeded, want an error")
	}
	for i, want := range []bool{true, false, false} {
		if got := isPublished(t, pool, subjects[i]); got != want {
			t.Errorf("event %d published = %v, want %v", i, got, want)
		}
	}

	js.failOn = ""
	if err := drain(t, relay); err != nil {
		t.Fatalf("publish after nats is back: %v", err)
	}
	for i, s := range subjects {
		if !isPublished(t, pool, s) {
			t.Errorf("event %d is still unpublished", i)
		}
	}
}

func TestRelayContinuesTrace(t *testing.T) {
	pool := newTestPool(t)
	js := &fakeJetStream{}
	if _, err := telemetry.Setup(t.Context(), telemetry.Options{}); err != nil {
		t.Fatalf("telemetry: %v", err)
	}
	written := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1, 2, 3},
		SpanID:     trace.SpanID{4, 5, 6},
		TraceFlags: trace.FlagsSampled,
	})
	subject := addEvents(t, pool, 1)[0]
	_, err := pool.Exec(t.Context(), `UPDATE outbox SET trace_context = $1 WHERE subject = $2`,
		telemetry.Carry(trace.ContextWithSpanContext(t.Context(), written)), subject)
	if err != nil {
		t.Fatalf("save trace: %v", err)
	}

	if err := drain(t, NewRelay(pool, js, slog.New(slog.DiscardHandler))); err != nil {
		t.Fatalf("publish: %v", err)
	}
	ctx := telemetry.Extract(t.Context(), natsx.HeaderCarrier{Header: js.headers[subject]})
	if got := trace.SpanContextFromContext(ctx).TraceID(); got != written.TraceID() {
		t.Errorf("trace ID = %s, want %s", got, written.TraceID())
	}
}
