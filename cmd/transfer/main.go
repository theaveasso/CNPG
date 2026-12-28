package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/outbox"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

const (
	walletTimeout   = 3 * time.Second
	serviceTokenTTL = time.Minute
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "transfer:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := logging.New(os.Stdout, logging.Options{
		Service: "transfer",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	stopTracing, err := telemetry.Setup(context.Background(), telemetry.Options{Service: "transfer", Version: version, Env: cfg.Env})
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

	pool, err := postgres.NewPool(context.Background(), cfg.DBUrl, int32(cfg.DBMaxConns))
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer pool.Close()
	outbox.RegisterMetrics(pool)

	pubKey, err := authn.LoadPublicKey(cfg.PublicKeyFile)
	if err != nil {
		return fmt.Errorf("load auth public key: %w", err)
	}

	privKey, err := authn.LoadPrivateKey(cfg.PrivateKeyFile)
	if err != nil {
		return fmt.Errorf("load transfer private key: %w", err)
	}

	nc, err := natsx.Connect(cfg.NatsUrl, "transfer", logger)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}
	if err := natsx.EnsureStream(context.Background(), js, transferevents.StreamConfig()); err != nil {
		return err
	}

	wallet, err := walletclient.New(cfg.WalletAddr, walletTimeout)
	if err != nil {
		return err
	}
	defer wallet.Close()

	svc := transfer.NewService(pool, wallet, authn.NewSigner(privKey, serviceTokenTTL))

	workCtx, stopWork := context.WithCancel(context.Background())
	var work sync.WaitGroup
	work.Go(func() { svc.Recover(workCtx) })
	work.Go(func() { outbox.NewRelay(pool, js, logger).Run(workCtx) })
	defer func() {
		stopWork()
		work.Wait()
	}()

	srv := grpcx.NewServer(
		logger,
		authn.NewVerifier(pubKey).UnaryInterceptor(healthpb.Health_ServiceDesc.ServiceName),
	)
	transferv1.RegisterTransferServiceServer(srv, transfer.NewGRPCServer(svc))
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	if cfg.Env == "dev" {
		reflection.Register(srv)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	g, gctx := errgroup.WithContext(ctx)
	context.AfterFunc(gctx, healthSrv.Shutdown)
	g.Go(func() error {
		return httpx.Serve(gctx, telemetry.MetricsServer(cfg.MetricsAddr), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		logger.Info("transfer grpc listening", "addr", cfg.GRPCAddr, "metrics", cfg.MetricsAddr)
		return grpcx.Serve(gctx, srv, cfg.GRPCAddr, cfg.ShutdownTimeout)
	})
	return g.Wait()
}
