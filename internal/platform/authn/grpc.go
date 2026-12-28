package authn

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const authMetadataKey = "authorization"

func (v *Verifier) UnaryInterceptor(public ...string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		service, _, _ := strings.Cut(strings.TrimPrefix(info.FullMethod, "/"), "/")
		if slices.Contains(public, service) {
			return handler(ctx, req)
		}

		values := metadata.ValueFromIncomingContext(ctx, authMetadataKey)
		if len(values) != 1 {
			return nil, ErrMissingToken
		}
		token, ok := bearerToken(values[0])
		if !ok {
			return nil, ErrMissingToken
		}
		id, err := v.Verify(token)
		if err != nil {
			slog.InfoContext(ctx, "access token refused", "err", err)
			return nil, ErrInvalidToken
		}
		return handler(withUserID(ctx, id), req)
	}
}

func WithToken(ctx context.Context, token string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer "+token)
}

func ForwardToken(ctx context.Context) context.Context {
	for _, v := range metadata.ValueFromIncomingContext(ctx, authMetadataKey) {
		ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, v)
	}
	return ctx
}
