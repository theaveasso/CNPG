package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/transfer/transferclient"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	authTimeout      = 5 * time.Second
	webhookTimeout   = 5 * time.Second
	statementTimeout = time.Minute
)

// Upstream is a service that speaks HTTP.
type Upstream struct {
	URL       *url.URL
	Transport http.RoundTripper
}

type Config struct {
	Auth       Upstream
	Webhooks   Upstream
	WalletHTTP Upstream               // for files
	Wallet     *walletclient.Client   // the wallet service, over gRPC
	Transfer   *transferclient.Client // the transfer service, over gRPC
	Verifier   *authn.Verifier
	Redis      *redis.Client    // the rate limiters' buckets
	IPLimit    int              // requests per minute from one IP address, to public routes
	UserLimit  int              // requests per minute from one user
	Origins    []string         // browser apps that may call us
	Proxies    clientip.Proxies // may say who the client is
	Logger     *slog.Logger
}

func New(cfg Config) http.Handler {

	byIP := NewLimiter(cfg.Redis, cfg.IPLimit, time.Minute).Middleware(clientNetwork)
	byUser := NewLimiter(cfg.Redis, cfg.UserLimit, time.Minute).Middleware(userID)

	mux := http.NewServeMux()

	auth := timeout(authTimeout)(newProxy(cfg.Auth))
	mux.Handle("POST /v1/auth/register", byIP(auth))
	mux.Handle("POST /v1/auth/login", byIP(auth))
	mux.Handle("POST /v1/auth/refresh", byIP(auth))
	mux.Handle("POST /v1/auth/logout", byIP(auth))
	mux.Handle("GET /v1/auth/me", cfg.Verifier.Require(byUser(auth)))

	webhooks := timeout(webhookTimeout)(newProxy(cfg.Webhooks))
	mux.Handle("/v1/webhooks/", cfg.Verifier.Require(byUser(webhooks)))

	private := func(fn httpx.HandlerFunc) http.Handler {
		return cfg.Verifier.Require(byUser(rpc(fn)))
	}
	wallet := &walletHandler{client: cfg.Wallet}
	mux.Handle("POST /v1/wallets", private(wallet.createWallet))
	mux.Handle("GET /v1/wallets/{id}", private(wallet.getWallet))
	mux.Handle("GET /v1/wallets/{id}/balance", private(wallet.getBalance))
	mux.Handle("POST /v1/wallets/{id}/deposits", private(wallet.deposit))
	mux.Handle("GET /v1/wallets/{id}/entries", private(wallet.listEntries))
	// A statement is a file of any length, so it is passed on as it comes.
	mux.Handle("GET /v1/wallets/{id}/statement.csv", cfg.Verifier.Require(byUser(download(statementTimeout)(newProxy(cfg.WalletHTTP)))))

	fx := &fxHandler{client: cfg.Wallet}
	mux.Handle("POST /v1/fx/quotes", private(fx.quote))
	mux.Handle("GET /v1/fx/quotes/{id}", private(fx.getQuote))
	mux.Handle("POST /v1/fx/conversions", private(fx.convert))

	transfer := &transferHandler{client: cfg.Transfer}
	mux.Handle("POST /v1/transfers", private(transfer.create))
	mux.Handle("GET /v1/transfers", private(transfer.list))
	mux.Handle("GET /v1/transfers/{id}", private(transfer.get))
	mux.Handle("POST /v1/transfers/{id}/refunds", private(transfer.refund))
	mux.Handle("GET /v1/limits", private(transfer.limits))

	mux.HandleFunc("/", httpx.NotFound)

	// The gateway faces the internet, so it never continues a trace a client sends.
	edge := otelhttp.WithPublicEndpointFn(func(*http.Request) bool { return true })
	return httpx.Chain(httpx.Routes(mux),
		httpx.Observe(edge),
		httpx.RequestID,
		cfg.Proxies.Middleware,
		httpx.AccessLog(cfg.Logger),
		httpx.Recover(cfg.Logger),
		secureHeaders,
		cors(cfg.Origins),
		limitBody(64<<10),
	)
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

// download gives one response more time than the server's own limits.
func download(d time.Duration) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return timeout(d)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d)); err != nil {
				httpx.Error(w, r, fmt.Errorf("allow a long download: %w", err))
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

// secureHeaders are for a browser that opens an answer as if it were a page: it must not guess
// what kind of file it is, run anything in it, or show it inside another site.
func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func limitBody(n int64) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, n)
			next.ServeHTTP(w, r)
		})
	}
}
