package mtls

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// peerName is the one name in the certificate at the other end, which our CA vouched for,
// or "" without one.
func peerName(cs *tls.ConnectionState) string {
	if cs == nil || len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0][0].DNSNames) != 1 {
		return ""
	}
	return cs.VerifiedChains[0][0].DNSNames[0]
}

type peerKey struct{}

func withPeer(ctx context.Context, name string) context.Context {
	ctx = context.WithValue(ctx, peerKey{}, name)
	return logging.With(ctx, slog.String("peer", name))
}

// PeerFrom is the name of the service that called, once Allow or GRPCServer let it through.
func PeerFrom(ctx context.Context) string {
	name, _ := ctx.Value(peerKey{}).(string)
	return name
}

// Allow only lets the named services through. Others get a 403, even with a certificate
// from our CA, and so does a request that didn't come over mTLS at all.
func Allow(names ...string) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name := peerName(r.TLS)
			if !slices.Contains(names, name) || name == "" {
				slog.WarnContext(r.Context(), "caller refused", "peer", name, "path", r.URL.Path)
				httpx.Error(w, r, fmt.Errorf("%w: %q may not call this", apperr.ErrForbidden, name))
				return
			}
			next.ServeHTTP(w, r.WithContext(withPeer(r.Context(), name)))
		})
	}
}

// Callers says who may call what. The keys are full method names, like
// /wallet.v1.WalletService/PlaceHold, or service names, for the methods that aren't listed.
// Nobody may call something that isn't here at all.
type Callers map[string][]string

func (c Callers) allows(method, name string) bool {
	names, ok := c[method]
	if !ok {
		service, _, _ := strings.Cut(strings.TrimPrefix(method, "/"), "/")
		names = c[service]
	}
	return name != "" && slices.Contains(names, name)
}

// check is Allow for one RPC.
func (c Callers) check(ctx context.Context, method string) (context.Context, error) {
	var name string
	if p, ok := peer.FromContext(ctx); ok {
		if t, ok := p.AuthInfo.(credentials.TLSInfo); ok {
			name = peerName(&t.State)
		}
	}
	if !c.allows(method, name) {
		slog.WarnContext(ctx, "caller refused", "peer", name, "method", method)
		return nil, fmt.Errorf("%w: %q may not call %s", apperr.ErrForbidden, name, method)
	}
	return withPeer(ctx, name), nil
}

// GRPCServer is what a gRPC server needs to speak mTLS, and only to callers.
func (id *Identity) GRPCServer(callers Callers) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.Creds(grpcCredentials{id: id}),
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			ctx, err := callers.check(ctx, info.FullMethod)
			if err != nil {
				return nil, err
			}
			return handler(ctx, req)
		}),
		// Only reflection is a stream today.
		grpc.ChainStreamInterceptor(func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			if _, err := callers.check(stream.Context(), info.FullMethod); err != nil {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			return handler(srv, stream)
		}),
	}
}
