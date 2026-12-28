package gateway

import (
	"crypto/ed25519"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/fx"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/wallet"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestConvertThroughServices(t *testing.T) {
	t.Parallel()
	pool := testPool(t, walletURL)
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := authn.NewSigner(key, time.Minute)
	verifier := authn.NewVerifier(signer.PublicKey())
	wallets := wallet.NewService(wallet.NewStore(pool)).WithFX(wallet.FX{
		Rates:    fx.Rates{Providers: []fx.Provider{fx.Static{"USD/KHR": 40_000_000_000_000}}, MaxAge: time.Minute},
		Charges:  fx.Charges{SpreadBps: 25, FeeBps: 50},
		QuoteTTL: time.Minute,
	})
	client, err := walletclient.New("passthrough:///wallet", insecure.NewCredentials(), 5*time.Second, serveRPC(t, verifier, func(s *grpc.Server) {
		walletv1.RegisterWalletServiceServer(s, wallet.NewGRPCServer(wallets, idempotency.NewStore(pool, nil)))
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	h := New(Config{
		Auth:      Upstream{&url.URL{Scheme: "http", Host: "auth.invalid"}, http.DefaultTransport},
		Wallet:    client,
		Verifier:  verifier,
		Redis:     newTestRedis(t, redisURL),
		IPLimit:   100,
		UserLimit: 100,
		Logger:    slog.New(slog.DiscardHandler),
	})

	alice, bob := uuid.New(), uuid.New()
	open := func(user uuid.UUID, currency string) string {
		acc, err := wallets.CreateWallet(t.Context(), user.String(), currency)
		if err != nil {
			t.Fatal(err)
		}
		return acc.ID.String()
	}
	dollars, riel := open(alice, "USD"), open(alice, "KHR")
	if _, err := wallets.Deposit(t.Context(), dollars, wallet.Money{Amount: 50_000, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}

	type reply struct {
		code     int
		replayed string
		quote    quoteResponse
		body     string
		error    string
	}
	send := func(user uuid.UUID, method, path, key, body string) reply {
		t.Helper()
		token, err := signer.Sign(user, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", key)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		out := reply{code: rr.Code, replayed: rr.Header().Get("Idempotent-Replayed"), body: rr.Body.String()}
		var failed struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(rr.Body.Bytes(), &out.quote) != nil || json.Unmarshal(rr.Body.Bytes(), &failed) != nil {
			t.Fatalf("decode %s", rr.Body)
		}
		out.error = failed.Error.Code
		return out
	}

	quoted := send(alice, "POST", "/v1/fx/quotes", "", `{"from":"`+dollars+`","to":"`+riel+`","sell_amount":10000}`)
	q := quoted.quote
	if quoted.code != 201 || q.Status != "open" || q.Sell != (money{10_000, "USD"}) || q.Buy != (money{39_900_000, "KHR"}) ||
		q.Fee != (money{50, "USD"}) || q.Total != (money{10_050, "USD"}) || q.Spread != (money{100_000, "KHR"}) {
		t.Fatalf("quote: %d %s", quoted.code, quoted.body)
	}
	if q.Rate.Pair != "USD/KHR" || q.Rate.Mid != "4000" || q.Rate.Customer != "3990" || q.Rate.Source != "offline" {
		t.Errorf("rate = %+v, want USD/KHR at 4000, and 3990 for the customer", q.Rate)
	}

	take := `{"quote_id":"` + q.ID + `"}`
	tests := []struct {
		name     string
		user     uuid.UUID
		method   string
		path     string
		key      string
		body     string
		code     int
		want     string
		replayed string
	}{
		{"someone else's quote", bob, "POST", "/v1/fx/conversions", "b1", take, 404, "not_found", ""},
		{"no key", alice, "POST", "/v1/fx/conversions", "", take, 422, "idempotency_key_required", ""},
		{"convert", alice, "POST", "/v1/fx/conversions", "k1", take, 201, "used", ""},
		{"retry", alice, "POST", "/v1/fx/conversions", "k1", take, 201, "used", "true"},
		{"again with a new key", alice, "POST", "/v1/fx/conversions", "k2", take, 422, "quote_used", ""},
		{"read it", alice, "GET", "/v1/fx/quotes/" + q.ID, "", "", 200, "used", ""},
		{"read someone else's", bob, "GET", "/v1/fx/quotes/" + q.ID, "", "", 404, "not_found", ""},
		{"from someone else's wallet", bob, "POST", "/v1/fx/quotes", "", `{"from":"` + dollars + `","to":"` + riel + `","sell_amount":1}`, 422, "invalid_input", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := send(tt.user, tt.method, tt.path, tt.key, tt.body)
			if got.code != tt.code || got.quote.Status+got.error != tt.want || got.replayed != tt.replayed {
				t.Errorf("got %d %s (replayed %q), want %d %s", got.code, got.body, got.replayed, tt.code, tt.want)
			}
			if (tt.want == "used") != (got.quote.TransactionID != "") {
				t.Errorf("transaction = %q", got.quote.TransactionID)
			}
		})
	}
	history := send(alice, "GET", "/v1/wallets/"+riel+"/entries", "", "")
	if !strings.Contains(history.body, `"description":"converted 100.00 USD to 399000.00 KHR, fee 0.50 USD"`) {
		t.Errorf("history = %s, want it to describe the conversion", history.body)
	}
}
