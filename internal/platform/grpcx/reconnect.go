package grpcx

import (
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
)

const maxReconnectDelay = 2 * time.Second

// Reconnect tries a service that is down at least every few seconds. By itself gRPC waits
// longer each time, up to two minutes, and refuses every call that long after it is back.
func Reconnect() grpc.DialOption {
	return grpc.WithConnectParams(grpc.ConnectParams{
		Backoff:           backoff.Config{BaseDelay: 100 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2, MaxDelay: maxReconnectDelay},
		MinConnectTimeout: 5 * time.Second,
	})
}
