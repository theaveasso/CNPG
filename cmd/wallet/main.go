package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/outbox"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/redis"
	"github.com/theaveasso/cnpg/internal/wallet"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

var logger *slog.Logger
var pool *pgxpool.Pool
var cfg Config

var version = "dev"

func main() {
	var err error
	cfg, err = loadConfig(config.New(os.LookupEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "wallet:", err)
		os.Exit(2)
	}

	logger = logging.New(os.Stdout, logging.Options{
		Service: "wallet",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	pool, err = postgres.NewPool(context.Background(), cfg.DBUrl, int32(cfg.DBMaxConns))
	if err != nil {
		logger.Error("connect to postgres", "error", err)
		os.Exit(1)
	}
	logger.Info("connect to postgres", "max_conns", pool.Config().MaxConns)

	rdb, err := redis.NewClient(cfg.RedisUrl)
	if err != nil {
		logger.Error("connect to redis", "error", err)
		os.Exit(1)
	}
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		logger.Warn("redish unreachable using postgres only", "err", err)
	} else {
		logger.Info("connect to redis")
	}

	nc, err := natsx.Connect(cfg.NatsUrl, "wallet", logger)
	if err != nil {
		logger.Error("connect to nats", "error", err)
		os.Exit(1)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		logger.Error("jetstream new", "error", err)
		os.Exit(1)
	}
	if err := natsx.EnsureStream(context.Background(), js, walletevents.StreamConfig()); err != nil {
		logger.Error("connect to nats", "err", err)
		os.Exit(1)
	}
	logger.Info("connect to nats", "stream", walletevents.Stream)

	pubKey, err := authn.LoadPublicKey(cfg.PublicKeyFile)
	if err != nil {
		logger.Error("load auth public key", "err", err)
		os.Exit(1)
	}
	verifier := authn.NewVerifier(pubKey)

	svc := wallet.NewService(wallet.NewStore(pool))
	keys := idempotency.NewStore(pool, rdb)

	grpcSrv := grpcx.NewServer(logger, verifier.UnaryInterceptor(healthpb.Health_ServiceDesc.ServiceName))
	walletv1.RegisterWalletServiceServer(grpcSrv, wallet.NewGRPCServer(svc, keys))
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(grpcSrv, healthSrv)
	if cfg.Env == "dev" {
		reflection.Register(grpcSrv)
	}

	api := http.NewServeMux()
	wallet.NewHandler(svc, keys).Register(api)

	mux := http.NewServeMux()
	mux.Handle("/v1/", verifier.Require(api))
	mux.HandleFunc("GET /healthz", healthCheck)
	mux.HandleFunc("GET /readyz", readyCheck)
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

	go keys.Cleanup(ctx, time.Hour)

	relayCtx, stopRelay := context.WithCancel(context.Background())
	defer stopRelay()
	var relay sync.WaitGroup
	relay.Go(func() {
		outbox.NewRelay(pool, js, logger).Run(relayCtx)
	})

	go func() {
		logger.Info("wallet service listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		logger.Error("grpc listen", "err", err)
		os.Exit(1)
	}
	go func() {
		logger.Info("wallet grpc listening", "addr", cfg.GRPCAddr)
		if err := grpcSrv.Serve(lis); err != nil {
			logger.Error("grpc server failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	logger.Info("shutdown gracefully")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	healthSrv.Shutdown()
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("shutdown failed", "err", err)
		}
	})
	wg.Go(func() {
		grpcx.Shutdown(shutdownCtx, grpcSrv)
	})

	wg.Wait()
	logger.Info("server stopped")

	stopRelay()
	relay.Wait()
	logger.Info("outbox relay stopped")

	nc.Close()
	pool.Close()
	rdb.Close()
	logger.Info("database pool and redis closed")
}

func healthCheck(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

func readyCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		logger.Warn("wallet: not ready: database unreachable", "err", err)
		httpx.WriteJSON(w, r, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ready"})
}
