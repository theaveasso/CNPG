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
	"github.com/prometheus/client_golang/prometheus/promhttp"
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
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/wallet"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wallet:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := logging.New(os.Stdout, logging.Options{
		Service: "wallet",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	stopTracing, err := telemetry.Setup(context.Background(), telemetry.Options{Service: "wallet", Version: version, Env: cfg.Env})
	if err != nil {
		return err
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := stopTracing(flushCtx); err != nil {
			logger.Error("flush traces", "err", err)
		}
	}()

	pgpool, err := postgres.NewPool(context.Background(), cfg.DBUrl, int32(cfg.DBMaxConns))
	if err != nil {
		return fmt.Errorf("connect to postgres %w", err)
	}
	defer pgpool.Close()
	outbox.RegisterMetrics(pgpool)

	rdb, err := redis.NewClient(cfg.RedisUrl)
	if err != nil {
		return fmt.Errorf("connect to redis %w", err)
	}
	defer rdb.Close()
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		logger.Warn("redis unreachable using postgres only", "err", err)
	} else {
		logger.Info("connect to redis")
	}

	nc, err := natsx.Connect(cfg.NatsUrl, "wallet", logger)
	if err != nil {
		return fmt.Errorf("connect to nats %w", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream new %w", err)
	}
	if err := natsx.EnsureStream(context.Background(), js, walletevents.StreamConfig()); err != nil {
		return fmt.Errorf("connect to nats %w", err)
	}
	logger.Info("connect to nats", "stream", walletevents.Stream)

	pubKey, err := authn.LoadPublicKey(cfg.PublicKeyFile)
	if err != nil {
		return fmt.Errorf("load auth public key %w", err)
	}
	transferKey, err := authn.LoadPublicKey(cfg.TransferKeyFile)
	if err != nil {
		return fmt.Errorf("load transfer public key %w", err)
	}
	verifier := authn.NewVerifier(pubKey).TrustService(transferKey,
		walletv1.WalletService_PlaceHold_FullMethodName,
		walletv1.WalletService_CaptureHold_FullMethodName,
		walletv1.WalletService_ReleaseHold_FullMethodName,
	)

	walletStore := wallet.NewStore(pgpool)
	walletSvc := wallet.NewService(walletStore)
	keys := idempotency.NewStore(pgpool, rdb)

	api := http.NewServeMux()
	wallet.NewHandler(walletSvc, keys).Register(api)
	mux := http.NewServeMux()
	mux.Handle("/v1/", verifier.Require(httpx.Routes(api)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pgpool.Ping(ctx); err != nil {
			httpx.WriteJSON(w, r, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ready"})
	})
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("/", httpx.NotFound)

	workCtx, stopWork := context.WithCancel(context.Background())
	var work sync.WaitGroup
	work.Go(func() { outbox.NewRelay(pgpool, js, logger).Run(workCtx) })
	work.Go(func() { walletStore.ExpireHolds(workCtx) })
	defer func() {
		stopWork()
		work.Wait()
	}()

	httpSrv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpx.Chain(
			httpx.Routes(mux),
			httpx.Observe(),
			httpx.RequestID,
			httpx.AccessLog(logger),
			httpx.Recover(logger),
		),
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	grpcSrv := grpcx.NewServer(
		logger,
		verifier.UnaryInterceptor(healthpb.Health_ServiceDesc.ServiceName),
	)
	walletv1.RegisterWalletServiceServer(grpcSrv, wallet.NewGRPCServer(walletSvc, keys))
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(grpcSrv, healthSrv)
	if cfg.Env == "dev" {
		reflection.Register(grpcSrv)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go keys.Cleanup(ctx, time.Hour)

	g, gctx := errgroup.WithContext(ctx)
	context.AfterFunc(gctx, healthSrv.Shutdown)
	g.Go(func() error {
		logger.Info("wallet http listening", "addr", cfg.HTTPAddr)
		return httpx.Serve(gctx, httpSrv, cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		logger.Info("wallet grpc listening", "addr", cfg.GRPCAddr)
		return grpcx.Serve(gctx, grpcSrv, cfg.GRPCAddr, cfg.ShutdownTimeout)
	})

	return g.Wait()
}
