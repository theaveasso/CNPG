package natsx

import (
	"context"
	"math"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// RegisterMetrics reports how far a consumer is behind its stream. Every copy of the service
// shares the consumer, so they all say the same.
func RegisterMetrics(js jetstream.JetStream, stream, consumer string) {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "nats_consumer_pending_events",
		Help:        "Events in the stream that the consumer hasn't finished with.",
		ConstLabels: prometheus.Labels{"stream": stream, "consumer": consumer},
	}, func() float64 { return pending(js, stream, consumer) })
}

func pending(js jetstream.JetStream, stream, consumer string) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c, err := js.Consumer(ctx, stream, consumer)
	if err != nil {
		return math.NaN()
	}
	info := c.CachedInfo()
	return float64(info.NumPending) + float64(info.NumAckPending)
}
