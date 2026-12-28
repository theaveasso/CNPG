package telemetry

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// Carry returns the trace in ctx as a map, to save in a database row.
func Carry(ctx context.Context) propagation.MapCarrier {
	c := propagation.MapCarrier{}
	Inject(ctx, c)
	return c
}

func Inject(ctx context.Context, c propagation.TextMapCarrier) {
	otel.GetTextMapPropagator().Inject(ctx, c)
}

// Extract returns ctx continuing the trace saved in c.
func Extract(ctx context.Context, c propagation.TextMapCarrier) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, c)
}
