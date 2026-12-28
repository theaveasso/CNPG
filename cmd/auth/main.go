package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/auth"
	"github.com/theaveasso/cnpg/internal/auth/authevents"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/outbox"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

var version = "dev"

func main() {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "auth:", err)
		os.Exit(2)
	}
	logger := logging.New(os.Stdout, logging.Options{
		Service: "auth",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	pool, err := postgres.NewPool(context.Background(), cfg.DBURL, int32(cfg.DBMaxConns))
	if err != nil {
		logger.Error("connect to postgres", "err", err)
		os.Exit(1)
	}
	logger.Info("connect to postgres", "max_conns", pool.Config().MaxConns)

	nc, err := natsx.Connect(cfg.NatsURL, "auth", logger)
	if err != nil {
		logger.Error("connect to nats", "err", err)
		os.Exit(1)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		logger.Error("jetstream", "err", err)
		os.Exit(1)
	}
	if err := natsx.EnsureStream(context.Background(), js, authevents.StreamConfig()); err != nil {
		logger.Error("create event stream", "err", err)
		os.Exit(1)
	}

	key, err := authn.LoadPrivateKey(cfg.PrivateKeyFile)
	if err != nil {
		logger.Error("load signing key", "err", err)
		os.Exit(1)
	}
	signer := authn.NewSigner(key, cfg.AccessTTL)
	logger.Info("signing key loaded", "key_id", authn.KeyID(signer.PublicKey()))

	svc, err := auth.NewService(auth.NewStore(pool), signer, cfg.RefreshTTL)
	if err != nil {
		logger.Error("create auth service", "err", err)
		os.Exit(1)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			httpx.WriteJSON(w, r, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ready"})
	})
	auth.NewHandler(svc, authn.NewVerifier(signer.PublicKey())).Register(mux)
	mux.HandleFunc("/", httpx.NotFound)

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpx.Chain(mux,
			httpx.RequestID,
			httpx.AccessLog(logger),
			httpx.Recover(logger),
		),
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	relayCtx, stopRelay := context.WithCancel(context.Background())
	var relay sync.WaitGroup
	relay.Go(func() { outbox.NewRelay(pool, js, logger).Run(relayCtx) })

	logger.Info("auth service listening", "addr", srv.Addr)
	err = httpx.Serve(ctx, srv, cfg.ShutdownTimeout)

	stopRelay()
	relay.Wait()
	nc.Close()
	pool.Close()
	if err != nil {
		logger.Error("server failed", "err", err)
		os.Exit(1)
	}
	logger.Info("postgres pool closed")
}
