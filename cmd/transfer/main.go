package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

const walletTimeout = 3 * time.Second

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

	pool, err := postgres.NewPool(context.Background(), cfg.DBUrl, int32(cfg.DBMaxConns))
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer pool.Close()

	pubKey, err := authn.LoadPublicKey(cfg.PublicKeyFile)
	if err != nil {
		return fmt.Errorf("load auth public key: %w", err)
	}

	wallet, err := walletclient.New(cfg.WalletAddr, walletTimeout)
	if err != nil {
		return err
	}
	defer wallet.Close()

	srv := grpcx.NewServer(
		logger,
		authn.NewVerifier(pubKey).UnaryInterceptor(healthpb.Health_ServiceDesc.ServiceName),
	)
	transferv1.RegisterTransferServiceServer(srv, transfer.NewGRPCServer(transfer.NewService(pool, wallet)))
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	if cfg.Env == "dev" {
		reflection.Register(srv)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, healthSrv.Shutdown)

	logger.Info("transfer grpc listening", "addr", cfg.GRPCAddr)
	return grpcx.Serve(ctx, srv, cfg.GRPCAddr, cfg.ShutdownTimeout)
}
