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
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"github.com/theaveasso/cnpg/internal/transfer/transferclient"
	"github.com/theaveasso/cnpg/internal/wallet"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func testPool(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), url, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func serveRPC(t *testing.T, verifier *authn.Verifier, register func(*grpc.Server)) grpc.DialOption {
	t.Helper()
	srv := grpcx.NewServer(slog.New(slog.DiscardHandler), nil, verifier.UnaryInterceptor())
	register(srv)
	lis := bufconn.Listen(1 << 20)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) })
}

type services struct {
	http.Handler
	signer  *authn.Signer
	wallets *wallet.Service
}

func newServices(t *testing.T) services {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	walletPool, transferPool := testPool(t, walletURL), testPool(t, transferURL)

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
	walletVerifier := verifier.TrustService(authn.NewVerifier(service.PublicKey()),
		walletv1.WalletService_PlaceHold_FullMethodName,
		walletv1.WalletService_CaptureHold_FullMethodName,
		walletv1.WalletService_ReleaseHold_FullMethodName,
		walletv1.WalletService_DescribeWallet_FullMethodName,
	)
	walletDial := serveRPC(t, walletVerifier, func(s *grpc.Server) {
		walletv1.RegisterWalletServiceServer(s, wallet.NewGRPCServer(wallets, nil))
	})
	walletClient, err := walletclient.New("passthrough:///wallet", insecure.NewCredentials(), 5*time.Second, walletDial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { walletClient.Close() })
	transferDial := serveRPC(t, verifier, func(s *grpc.Server) {
		transferv1.RegisterTransferServiceServer(s, transfer.NewGRPCServer(transfer.NewService(transferPool, walletClient, service, transfer.Options{
			Redis: newTestRedis(t, redisURL), Limits: risk.DefaultLimits(), Rates: risk.DefaultRates(), ReviewTimeout: time.Hour,
		})))
	})
	transferClient, err := transferclient.New("passthrough:///transfer", insecure.NewCredentials(), 10*time.Second, transferDial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transferClient.Close() })

	h := New(Config{
		Auth:      Upstream{&url.URL{Scheme: "http", Host: "auth.invalid"}, http.DefaultTransport},
		Wallet:    walletClient,
		Transfer:  transferClient,
		Verifier:  verifier,
		Redis:     newTestRedis(t, redisURL),
		IPLimit:   100,
		UserLimit: 100,
		Logger:    slog.New(slog.DiscardHandler),
	})
	return services{Handler: h, signer: signer, wallets: wallets}
}

func (s services) open(t *testing.T, balance int64) (user uuid.UUID, id string) {
	t.Helper()
	user = uuid.New()
	acc, err := s.wallets.CreateWallet(t.Context(), user.String(), "USD")
	if err != nil {
		t.Fatalf("create wallet: %v", err)
	}
	if balance > 0 {
		if _, err := s.wallets.Deposit(t.Context(), acc.ID.String(), wallet.Money{Amount: balance, Currency: "USD"}); err != nil {
			t.Fatalf("deposit: %v", err)
		}
	}
	return user, acc.ID.String()
}

func (s services) call(t *testing.T, user uuid.UUID, method, path, key, body string) (int, map[string]any) {
	t.Helper()
	token, err := s.signer.Sign(user, time.Now())
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, r)
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", rr.Body, err)
	}
	return rr.Code, got
}

func TestTransferThroughServices(t *testing.T) {
	t.Parallel()
	h := newServices(t)
	signer, wallets := h.signer, h.wallets
	alice, aliceID := h.open(t, 1000)
	bob, bobID := h.open(t, 0)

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

func TestTransferRoutes(t *testing.T) {
	t.Parallel()
	h := newServices(t)
	alice, aliceID := h.open(t, 500_000)
	bob, bobID := h.open(t, 0)
	send := func(key, amount string) (int, string) {
		t.Helper()
		status, got := h.call(t, alice, "POST", "/v1/transfers", key, `{"from":"`+aliceID+`","to":"`+bobID+`","amount":`+amount+`,"currency":"USD"}`)
		id, _ := got["id"].(string)
		return status, id
	}
	status, small := send("small", "300")
	if status != http.StatusCreated {
		t.Fatalf("small transfer: status = %d, want 201", status)
	}
	status, big := send("big", "150000")
	if status != http.StatusAccepted {
		t.Fatalf("big transfer: status = %d, want 202 while it is in review", status)
	}

	refunds := "/v1/transfers/" + small + "/refunds"
	tests := []struct {
		name   string
		user   uuid.UUID
		method string
		path   string
		key    string
		body   string
		status int
		want   string
	}{
		{"in review", alice, "GET", "/v1/transfers/" + big, "", "", 200, `"status":"in_review"`},
		{"receiver can't see it yet", bob, "GET", "/v1/transfers/" + big, "", "", 404, "not_found"},
		{"filter", alice, "GET", "/v1/transfers?status=in_review", "", "", 200, big},
		{"unknown status", alice, "GET", "/v1/transfers?status=lost", "", "", 422, "invalid_input"},
		{"unknown direction", alice, "GET", "/v1/transfers?direction=up", "", "", 422, "invalid_input"},
		{"received", bob, "GET", "/v1/transfers?direction=received", "", "", 200, small},
		{"sender can't refund", alice, "POST", refunds, "r0", `{}`, 403, "forbidden"},
		{"refund without a key", bob, "POST", refunds, "", `{}`, 422, "idempotency_key_required"},
		{"refund with a key that isn't text", bob, "POST", refunds, "\xff\xfe", `{}`, 422, "idempotency_key_required"},
		{"ID that isn't text", alice, "GET", "/v1/transfers/%ff", "", "", 400, "bad_request"},
		{"cursor that isn't text", alice, "GET", "/v1/transfers?cursor=%ff", "", "", 400, "bad_request"},
		{"deposit with a key that isn't text", alice, "POST", "/v1/wallets/" + aliceID + "/deposits", "\xff", `{"amount":1,"currency":"USD"}`, 422, "idempotency_key_required"},
		{"refund too big", bob, "POST", refunds, "r1", `{"amount":301}`, 422, "refund_too_big"},
		{"refund zero", bob, "POST", refunds, "r1", `{"amount":0}`, 422, "invalid_input"},
		{"refund part", bob, "POST", refunds, "r1", `{"amount":100}`, 201, `"refund_of":"` + small + `"`},
		{"refund part, again", bob, "POST", refunds, "r1", `{"amount":100}`, 201, `"amount":100`},
		{"refunded so far", alice, "GET", "/v1/transfers/" + small, "", "", 200, `"refunded":100`},
		{"refund the rest", bob, "POST", refunds, "r2", `{}`, 201, `"amount":200`},
		{"limits", alice, "GET", "/v1/limits", "", "", 200, `"transfers":{"left":8,"limit":10,"used":2,"window_seconds":600}`},
		{"amount limit", alice, "GET", "/v1/limits", "", "", 200, `"amount":{"currency":"USD","left":49700,"limit":200000,"used":150300,"window_seconds":86400}`},
		{"no review API here", alice, "POST", "/internal/transfers/" + big + "/approve", "", `{"note":"mine"}`, 404, "not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, got := h.call(t, tt.user, tt.method, tt.path, tt.key, tt.body)
			body, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if status != tt.status || !strings.Contains(string(body), tt.want) {
				t.Errorf("got %d %s, want %d with %s", status, body, tt.status, tt.want)
			}
		})
	}
	for id, want := range map[string]int64{aliceID: 350_000, bobID: 0} {
		b, err := h.wallets.Balance(t.Context(), id)
		if err != nil || b.Balance != want {
			t.Errorf("balance = %d, %v; want %d", b.Balance, err, want)
		}
	}
}
