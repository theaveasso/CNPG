package authn

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

func newSigner(t *testing.T) *Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return NewSigner(key, time.Minute)
}

func TestTrustService(t *testing.T) {
	t.Parallel()
	const hold, transfer = "/wallet.v1.WalletService/PlaceHold", "/wallet.v1.WalletService/Transfer"
	users, service, stranger := newSigner(t), newSigner(t), newSigner(t)
	verifier := NewVerifier(users.PublicKey()).TrustService(NewVerifier(service.PublicKey()), hold)
	user := uuid.New()

	tests := []struct {
		name   string
		signer *Signer
		method string
		age    time.Duration
		want   error
	}{
		{"user, trusted method", users, hold, 0, nil},
		{"user, other method", users, transfer, 0, nil},
		{"service, trusted method", service, hold, 0, nil},
		{"service, other method", service, transfer, 0, ErrInvalidToken},
		{"service, expired", service, hold, time.Hour, ErrInvalidToken},
		{"stranger", stranger, hold, 0, ErrInvalidToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			token, err := tt.signer.Sign(user, time.Now().Add(-tt.age))
			if err != nil {
				t.Fatalf("sign: %v", err)
			}
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+token))
			var got uuid.UUID
			var isService bool
			_, err = verifier.UnaryInterceptor()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: tt.method}, func(ctx context.Context, _ any) (any, error) {
				got, _ = UserID(ctx)
				isService = IsService(ctx)
				return nil, nil
			})
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if tt.want == nil && got != user {
				t.Errorf("user = %s, want %s", got, user)
			}
			if want := tt.want == nil && tt.signer == service; isService != want {
				t.Errorf("service = %v, want %v", isService, want)
			}
		})
	}
}

func TestServiceTokenRefusedOverHTTP(t *testing.T) {
	t.Parallel()
	users, service := newSigner(t), newSigner(t)
	verifier := NewVerifier(users.PublicKey()).TrustService(NewVerifier(service.PublicKey()), "/wallet.v1.WalletService/PlaceHold")
	token, err := service.Sign(uuid.New(), time.Now())
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	verifier.Require(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })).ServeHTTP(rr, r)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}
