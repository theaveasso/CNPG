package grpcx

import (
	"context"
	"fmt"
	"net"
	"time"

	"google.golang.org/grpc"
)

func Serve(ctx context.Context, srv *grpc.Server, addr string, timeout time.Duration) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("grpc: %w", err)
	}

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	Shutdown(shutdownCtx, srv)
	return nil
}
