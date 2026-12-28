package natsx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func Connect(addr, name string, logger *slog.Logger) (*nats.Conn, error) {
	nc, err := nats.Connect(addr,
		nats.Name(name),
		nats.Timeout(2*time.Second),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		nats.ReconnectBufSize(-1),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				logger.Warn("nats disconnected", "err", err)
			}
		}),
		nats.ReconnectHandler(func(nc *nats.Conn) {
			logger.Info("nats reconnected", "url", nc.ConnectedUrlRedacted())
		}),
	)
	if _, bad := errors.AsType[*url.Error](err); bad {
		// The error would show it, with the password.
		return nil, errors.New("nats: the URL is not valid. In a password, characters like @, / and % must be escaped")
	}
	if err != nil {
		return nil, fmt.Errorf("nats: connect: %w", err)
	}
	return nc, nil
}

// StopConsuming handles the messages that have arrived already, and waits for that at most
// timeout. While NATS is down it only finishes the ones in progress: nobody can hear that the
// others are done, so NATS sends them again anyway.
func StopConsuming(nc *nats.Conn, timeout time.Duration, consumers ...jetstream.ConsumeContext) {
	closed := make([]<-chan struct{}, len(consumers))
	for i, cc := range consumers {
		closed[i] = cc.Closed()
		if nc.IsConnected() {
			cc.Drain()
		} else {
			cc.Stop()
		}
	}
	late := time.After(timeout)
	for _, done := range closed {
		select {
		case <-done:
		case <-late:
			slog.Warn("stopped before every message was handled, NATS will send them again", "waited", timeout)
			return
		}
	}
}

// Connected is a readiness check.
func Connected(nc *nats.Conn) func(context.Context) error {
	return func(context.Context) error {
		if !nc.IsConnected() {
			return fmt.Errorf("nats: %s", nc.Status())
		}
		return nil
	}
}

func EnsureStream(ctx context.Context, js jetstream.JetStream, cfg jetstream.StreamConfig) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := js.CreateOrUpdateStream(ctx, cfg); err != nil {
		return fmt.Errorf("nats: stream %s: %w", cfg.Name, err)
	}
	return nil
}

// HeaderCarrier lets OpenTelemetry read and write a message's headers.
type HeaderCarrier struct{ nats.Header }

func (c HeaderCarrier) Keys() []string {
	return slices.Collect(maps.Keys(c.Header))
}
