package authn

import (
	"context"
	"crypto/ed25519"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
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
		id, trusted, err := v.verifyRPC(token, info.FullMethod)
		if err != nil {
			slog.InfoContext(ctx, "access token refused", "err", err)
			return nil, ErrInvalidToken
		}
		if trusted {
			ctx = context.WithValue(ctx, serviceKey{}, true)
		}
		return handler(withUserID(ctx, id), req)
	}
}

type serviceKey struct{}

// IsService reports whether the caller is a trusted service, not the user it acts for.
func IsService(ctx context.Context) bool {
	service, _ := ctx.Value(serviceKey{}).(bool)
	return service
}

func WithToken(ctx context.Context, token string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer "+token)
}

func (v *Verifier) TrustService(key ed25519.PublicKey, methods ...string) *Verifier {
	trusting := *v
	trusting.services = append(slices.Clone(v.services), trustedService{verifier: NewVerifier(key), methods: methods})
	return &trusting
}

func (v *Verifier) verifyRPC(token, method string) (id uuid.UUID, service bool, err error) {
	id, err = v.Verify(token)
	if err == nil {
		return id, false, nil
	}
	for _, s := range v.services {
		if !slices.Contains(s.methods, method) {
			continue
		}
		if id, err := s.verifier.Verify(token); err == nil {
			return id, true, nil
		}
	}
	return uuid.Nil, false, err
}
