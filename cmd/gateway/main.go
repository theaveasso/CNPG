package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/theaveasso/cnpg/internal/gateway"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/redis"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferclient"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"golang.org/x/sync/errgroup"
)

var version = "dev"

func main() {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(2)
	}

	logger := logging.New(os.Stdout, logging.Options{
		Service: "gateway",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	stopTracing, err := telemetry.Setup(context.Background(), telemetry.Options{Service: "gateway", Version: version, Env: cfg.Env})
	if err != nil {
		logger.Error("telemetry", "err", err)
		os.Exit(1)
	}

	pub, err := authn.LoadPublicKey(cfg.PublicKeyFile)
	if err != nil {
		logger.Error("read auth public key", "err", err)
		os.Exit(1)
	}

	rdb, err := redis.NewClient(cfg.RedisURL)
	if err != nil {
		logger.Error("connect to redis", "error", err)
		os.Exit(1)
	}

	wallet, err := walletclient.New(cfg.WalletAddr, 5*time.Second)
	if err != nil {
		logger.Error("wallet client", "err", err)
		os.Exit(1)
	}

	transfer, err := transferclient.New(cfg.TransferAddr, 10*time.Second)
	if err != nil {
		logger.Error("transfer client", "err", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: gateway.New(gateway.Config{
			AuthURL:   cfg.AuthURL,
			Wallet:    wallet,
			Transfer:  transfer,
			Verifier:  authn.NewVerifier(pub),
			Redis:     rdb,
			IPLimit:   cfg.IPLimit,
			UserLimit: cfg.UserLimit,
			Origins:   cfg.Origins,
			Logger:    logger,
		}),
		ReadHeaderTimeout: 5 * time.Second,  // slowloris: headers sent a byte at a time
		ReadTimeout:       10 * time.Second, // the whole request, body included
		WriteTimeout:      15 * time.Second, // longer than any upstream timeout
		IdleTimeout:       60 * time.Second, // keep-alive connections between requests
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return httpx.Serve(gctx, telemetry.MetricsServer(cfg.MetricsAddr), cfg.ShutdownTimeout)
	})
	g.Go(func() error { return httpx.Serve(gctx, srv, cfg.ShutdownTimeout) })
	err = g.Wait()

	transfer.Close()
	wallet.Close()
	rdb.Close()

	flushCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := stopTracing(flushCtx); err != nil {
		logger.Error("flush traces", "err", err)
	}

	if err != nil {
		logger.Error("server failed", "err", err)
		os.Exit(1)
	}
	logger.Info("transfer, wallet and redis clients closed")
}
