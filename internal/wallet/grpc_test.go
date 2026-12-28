package wallet

import (
	"context"
	"crypto/ed25519"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type holdAPI struct {
	*walletclient.Client
	signer *authn.Signer
}

func newHoldAPI(t *testing.T, svc *Service, trust ...func(*authn.Verifier) *authn.Verifier) holdAPI {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer := authn.NewSigner(key, time.Minute)
	verifier := authn.NewVerifier(signer.PublicKey())
	for _, fn := range trust {
		verifier = fn(verifier)
	}
	srv := grpcx.NewServer(slog.New(slog.DiscardHandler), nil, verifier.UnaryInterceptor())
	walletv1.RegisterWalletServiceServer(srv, NewGRPCServer(svc, nil))
	lis := bufconn.Listen(1 << 20)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	client, err := walletclient.New("passthrough:///wallet", insecure.NewCredentials(), 10*time.Second,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	t.Cleanup(func() { client.Close() })
	return holdAPI{Client: client, signer: signer}
}

func (a holdAPI) as(t *testing.T, w Account) context.Context {
	t.Helper()
	token, err := a.signer.Sign(*w.OwnerID, time.Now())
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return authn.WithToken(holdContext(t), token)
}

func dollars(amount int64) *walletv1.Money {
	return &walletv1.Money{AmountMinor: amount, Currency: "USD"}
}

func TestHoldAPI(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	api := newHoldAPI(t, NewService(store))
	alice, from := newHoldWallet(t, store, 1000)
	bob, to := newHoldWallet(t, store, 0)
	ctx := api.as(t, from)
	captured, released := uuid.NewString(), uuid.NewString()

	for _, id := range []string{captured, released} {
		resp, err := api.PlaceHold(ctx, &walletv1.PlaceHoldRequest{HoldId: id, WalletId: from.ID.String(), Amount: dollars(300)})
		if err != nil {
			t.Fatalf("place hold: %v", err)
		}
		h := resp.GetHold()
		if h.GetId() != id || h.GetAmount().GetAmountMinor() != 300 || h.GetStatus() != walletv1.HoldStatus_HOLD_STATUS_HELD {
			t.Errorf("hold = %v, want %s held with 300", h, id)
		}
	}
	wantBalance(t, alice, from.ID.String(), 400)

	c, err := api.CaptureHold(ctx, &walletv1.CaptureHoldRequest{HoldId: captured, ToWalletId: to.ID.String()})
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if got := c.GetHold().GetStatus(); got != walletv1.HoldStatus_HOLD_STATUS_CAPTURED {
		t.Errorf("status = %s, want captured", got)
	}
	r, err := api.ReleaseHold(ctx, &walletv1.ReleaseHoldRequest{HoldId: released})
	if err != nil {
		t.Fatalf("release: %v", err)
	}
	if got := r.GetHold().GetStatus(); got != walletv1.HoldStatus_HOLD_STATUS_RELEASED {
		t.Errorf("status = %s, want released", got)
	}
	wantBalance(t, alice, from.ID.String(), 700)
	wantBalance(t, bob, to.ID.String(), 300)
}

func TestHoldAPIRefuses(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	svc := NewService(store)
	api := newHoldAPI(t, svc)
	alice, from := newHoldWallet(t, store, 1000)
	_, to := newHoldWallet(t, store, 0)
	riel, err := svc.CreateWallet(t.Context(), uuid.NewString(), "KHR")
	if err != nil {
		t.Fatalf("create KHR wallet: %v", err)
	}
	asAlice, asBob := api.as(t, from), api.as(t, to)
	id := uuid.NewString()
	if _, err := api.PlaceHold(asAlice, &walletv1.PlaceHoldRequest{HoldId: id, WalletId: from.ID.String(), Amount: dollars(300)}); err != nil {
		t.Fatalf("place hold: %v", err)
	}

	place := func(ctx context.Context, holdID string, amount *walletv1.Money) func() error {
		return func() error {
			_, err := api.PlaceHold(ctx, &walletv1.PlaceHoldRequest{HoldId: holdID, WalletId: from.ID.String(), Amount: amount})
			return err
		}
	}
	capture := func(ctx context.Context, holdID, toID string) func() error {
		return func() error {
			_, err := api.CaptureHold(ctx, &walletv1.CaptureHoldRequest{HoldId: holdID, ToWalletId: toID})
			return err
		}
	}
	release := func(ctx context.Context, holdID string) func() error {
		return func() error {
			_, err := api.ReleaseHold(ctx, &walletv1.ReleaseHoldRequest{HoldId: holdID})
			return err
		}
	}

	tests := []struct {
		name string
		call func() error
		want codes.Code
	}{
		{"no token", release(holdContext(t), id), codes.Unauthenticated},
		{"hold on someone else's wallet", place(asBob, uuid.NewString(), dollars(100)), codes.InvalidArgument},
		{"capture someone else's hold", capture(asBob, id, to.ID.String()), codes.NotFound},
		{"release someone else's hold", release(asBob, id), codes.NotFound},
		{"unknown hold", release(asAlice, uuid.NewString()), codes.NotFound},
		{"hold id is not a uuid", place(asAlice, "one", dollars(100)), codes.InvalidArgument},
		{"zero", place(asAlice, uuid.NewString(), dollars(0)), codes.InvalidArgument},
		{"hold in another currency", place(asAlice, uuid.NewString(), &walletv1.Money{AmountMinor: 100, Currency: "KHR"}), codes.InvalidArgument},
		{"too much", place(asAlice, uuid.NewString(), dollars(701)), codes.FailedPrecondition},
		{"same id for another amount", place(asAlice, id, dollars(200)), codes.AlreadyExists},
		{"capture to the same wallet", capture(asAlice, id, from.ID.String()), codes.InvalidArgument},
		{"capture to another currency", capture(asAlice, id, riel.ID.String()), codes.InvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); status.Code(err) != tt.want {
				t.Errorf("err = %v, want %s", err, tt.want)
			}
		})
	}
	wantBalance(t, alice, from.ID.String(), 700)
}

func TestDescribeWallet(t *testing.T) {
	t.Parallel()
	store := NewStore(newTestPool(t))
	_, bob := newHoldWallet(t, store, 0)
	_, alice := newHoldWallet(t, store, 0)
	_, serviceKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	service := authn.NewSigner(serviceKey, time.Minute)
	users := newHoldAPI(t, NewService(store), func(v *authn.Verifier) *authn.Verifier {
		return v.TrustService(authn.NewVerifier(service.PublicKey()), walletv1.WalletService_DescribeWallet_FullMethodName)
	})
	forAlice := holdAPI{Client: users.Client, signer: service}.as(t, alice)

	tests := []struct {
		name string
		ctx  context.Context
		id   string
		want codes.Code
	}{
		{"service, for alice", forAlice, bob.ID.String(), codes.OK},
		{"alice herself", users.as(t, alice), bob.ID.String(), codes.PermissionDenied},
		{"her own wallet", users.as(t, alice), alice.ID.String(), codes.PermissionDenied},
		{"unknown wallet", forAlice, uuid.NewString(), codes.InvalidArgument},
		{"not a uuid", forAlice, "one", codes.InvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := users.DescribeWallet(tt.ctx, &walletv1.DescribeWalletRequest{WalletId: tt.id})
			if status.Code(err) != tt.want {
				t.Fatalf("err = %v, want %s", err, tt.want)
			}
			if err == nil && resp.GetWallet().GetOwnerId() != bob.OwnerID.String() {
				t.Errorf("owner = %s, want %s", resp.GetWallet().GetOwnerId(), bob.OwnerID)
			}
		})
	}
}
