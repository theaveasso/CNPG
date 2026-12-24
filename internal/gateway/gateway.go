package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
)

const authTimeout = 5 * time.Second

type Config struct {
	AuthURL  *url.URL
	Wallet   *walletclient.Client
	Verifier *authn.Verifier
	Logger   *slog.Logger
}

func New(cfg Config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthCheck)

	auth := timeout(authTimeout)(newProxy(cfg.AuthURL))
	mux.Handle("POST /v1/auth/register", auth)
	mux.Handle("POST /v1/auth/login", auth)
	mux.Handle("POST /v1/auth/refresh", auth)
	mux.Handle("POST /v1/auth/logout", auth)
	mux.Handle("GET /v1/auth/me", cfg.Verifier.Require(auth))

	private := func(fn httpx.HandlerFunc) http.Handler {
		return cfg.Verifier.Require(rpc(fn))
	}
	wallet := &walletHandler{client: cfg.Wallet}
	mux.Handle("POST /v1/wallets", private(wallet.createWallet))
	mux.Handle("GET /v1/wallets/{id}", private(wallet.getWallet))
	mux.Handle("GET /v1/wallets/{id}/balance", private(wallet.getBalance))
	mux.Handle("POST /v1/wallets/{id}/deposits", private(wallet.deposit))
	mux.Handle("GET /v1/wallets/{id}/entries", private(wallet.listEntries))
	mux.Handle("POST /v1/transfers", private(wallet.transfer))

	mux.HandleFunc("/", httpx.NotFound)

	return httpx.Chain(mux,
		httpx.RequestID,
		httpx.AccessLog(cfg.Logger),
		httpx.Recover(cfg.Logger),
	)
}

func healthCheck(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

func timeout(d time.Duration) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
