package grpcx

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	requestIDKey     = "x-request-id"
	maxConnectionAge = 10 * time.Minute
)

// NewServer runs the interceptors in opts first, and then the others.
func NewServer(logger *slog.Logger, opts []grpc.ServerOption, interceptors ...grpc.UnaryServerInterceptor) *grpc.Server {
	all := []grpc.ServerOption{
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		// Clients connect again now and then, so they find new copies of a service, and both
		// sides show the certificates they have now.
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionAge: maxConnectionAge, MaxConnectionAgeGrace: time.Minute}),
		grpc.ChainUnaryInterceptor(RequestID, Measure, Log(logger), Recover(logger), Errors),
	}
	all = append(all, opts...)
	return grpc.NewServer(append(all, grpc.ChainUnaryInterceptor(interceptors...))...)
}

func RequestID(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	var sent string
	if v := metadata.ValueFromIncomingContext(ctx, requestIDKey); len(v) > 0 {
		sent = v[0]
	}
	ctx, id := httpx.WithRequestID(ctx, sent)
	grpc.SetTrailer(ctx, metadata.Pairs(requestIDKey, id))
	return handler(ctx, req)
}

func Log(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		start := time.Now()
		resp, err = handler(ctx, req)
		code := status.Code(err)
		level := slog.LevelInfo
		if code == codes.Internal || code == codes.Unknown {
			level = slog.LevelError
		}
		logger.LogAttrs(ctx, level, "rpc",
			slog.String("method", info.FullMethod),
			slog.String("code", code.String()),
			slog.Duration("duration", time.Since(start)),
		)
		return resp, err
	}
}

func Recover(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if v := recover(); v != nil {
				logger.ErrorContext(ctx, "panic recovered",
					"method", info.FullMethod,
					"panic", v,
					"stack", string(debug.Stack()),
				)
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(ctx, req)
	}
}

func Errors(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	resp, err := handler(ctx, req)
	if err == nil {
		return resp, nil
	}
	s := ToStatus(err)
	if s.Code() == codes.Internal {
		slog.ErrorContext(ctx, "rpc failed", "err", err)
	}
	return nil, s.Err()
}

func PropagateRequestID(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if id := httpx.RequestIDFrom(ctx); id != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, requestIDKey, id)
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

func Deadline(timeout time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
