package gateway

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer"
	"github.com/theaveasso/cnpg/internal/transfer/transferclient"
	"github.com/theaveasso/cnpg/internal/wallet"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"
)

func testPool(t *testing.T, env string) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip(env + " is not set")
	}
	pool, err := postgres.NewPool(t.Context(), dsn, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func serveRPC(t *testing.T, verifier *authn.Verifier, register func(*grpc.Server)) grpc.DialOption {
	t.Helper()
	srv := grpcx.NewServer(slog.New(slog.DiscardHandler), verifier.UnaryInterceptor())
	register(srv)
	lis := bufconn.Listen(1 << 20)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) })
}

func TestTransferThroughServices(t *testing.T) {
	t.Parallel()
	redisURL := os.Getenv("GATEWAY_TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("GATEWAY_TEST_REDIS_URL is not set")
	}
	walletPool, transferPool := testPool(t, "WALLET_TEST_DATABASE_URL"), testPool(t, "TRANSFER_TEST_DATABASE_URL")

	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer := authn.NewSigner(key, time.Minute)
	verifier := authn.NewVerifier(signer.PublicKey())
	wallets := wallet.NewService(wallet.NewStore(walletPool))

	_, serviceKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	service := authn.NewSigner(serviceKey, time.Minute)
	walletVerifier := verifier.TrustService(service.PublicKey(),
		walletv1.WalletService_PlaceHold_FullMethodName,
		walletv1.WalletService_CaptureHold_FullMethodName,
		walletv1.WalletService_ReleaseHold_FullMethodName,
	)
	walletDial := serveRPC(t, walletVerifier, func(s *grpc.Server) {
		walletv1.RegisterWalletServiceServer(s, wallet.NewGRPCServer(wallets, nil))
	})
	walletClient, err := walletclient.New("passthrough:///wallet", 5*time.Second, walletDial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { walletClient.Close() })
	transferDial := serveRPC(t, verifier, func(s *grpc.Server) {
		transferv1.RegisterTransferServiceServer(s, transfer.NewGRPCServer(transfer.NewService(transferPool, walletClient, service)))
	})
	transferClient, err := transferclient.New("passthrough:///transfer", 10*time.Second, transferDial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transferClient.Close() })

	h := New(Config{
		AuthURL:   &url.URL{Scheme: "http", Host: "auth.invalid"},
		Wallet:    walletClient,
		Transfer:  transferClient,
		Verifier:  verifier,
		Redis:     newTestRedis(t, redisURL),
		IPLimit:   100,
		UserLimit: 100,
		Logger:    slog.New(slog.DiscardHandler),
	})

	open := func(balance int64) (user uuid.UUID, id string) {
		t.Helper()
		user = uuid.New()
		acc, err := wallets.CreateWallet(t.Context(), user.String(), "USD")
		if err != nil {
			t.Fatalf("create wallet: %v", err)
		}
		if balance > 0 {
			if _, err := wallets.Deposit(t.Context(), acc.ID.String(), wallet.Money{Amount: balance, Currency: "USD"}); err != nil {
				t.Fatalf("deposit: %v", err)
			}
		}
		return user, acc.ID.String()
	}
	alice, aliceID := open(1000)
	bob, bobID := open(0)

	tests := []struct {
		name   string
		user   uuid.UUID
		key    string
		to     string
		amount string
		status int
		want   string
		alice  int64
		bob    int64
	}{
		{"completed", alice, "k1", bobID, "300", 201, "completed", 700, 300},
		{"retry pays once", alice, "k1", bobID, "300", 201, "completed", 700, 300},
		{"key reused", alice, "k1", bobID, "200", 422, "idempotency_key_reused", 700, 300},
		{"no key", alice, "", bobID, "100", 422, "idempotency_key_required", 700, 300},
		{"too much", alice, "k2", bobID, "701", 422, "insufficient_funds", 700, 300},
		{"unknown receiver gives the money back", alice, "k3", uuid.NewString(), "100", 422, "invalid_wallet", 700, 300},
		{"someone else's wallet", bob, "k4", bobID, "100", 422, "invalid_wallet", 700, 300},
		{"same wallet", alice, "k5", aliceID, "100", 422, "invalid_input", 700, 300},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, err := signer.Sign(tt.user, time.Now())
			if err != nil {
				t.Fatalf("sign: %v", err)
			}
			body := `{"from":"` + aliceID + `","to":"` + tt.to + `","amount":` + tt.amount + `,"currency":"USD"}`
			r := httptest.NewRequest("POST", "/v1/transfers", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+token)
			if tt.key != "" {
				r.Header.Set("Idempotency-Key", tt.key)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, r)

			var got struct {
				Status string `json:"status"`
				Error  struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode %q: %v", rr.Body, err)
			}
			if rr.Code != tt.status || got.Status+got.Error.Code != tt.want {
				t.Errorf("got %d %s, want %d %q", rr.Code, rr.Body, tt.status, tt.want)
			}
			for id, want := range map[string]int64{aliceID: tt.alice, bobID: tt.bob} {
				b, err := wallets.Balance(t.Context(), id)
				if err != nil {
					t.Fatalf("balance: %v", err)
				}
				if b.Balance != want {
					t.Errorf("balance = %d, want %d", b.Balance, want)
				}
			}
		})
	}

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("POST", "/v1/transfers", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("no token: status = %d, want 401", rr.Code)
	}
}
