package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/theaveasso/cnpg/internal/gateway"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/debug"
	"github.com/theaveasso/cnpg/internal/platform/health"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/redis"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferclient"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"golang.org/x/sync/errgroup"
)

var version = "dev"

func main() {
	cli.Main(cli.Service{Name: "gateway", Version: version, ProbeAddr: probeAddr, Run: run})
}

func run() error {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := logging.New(os.Stdout, logging.Options{
		Service: "gateway",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	stopTracing, err := telemetry.Setup(context.Background(), telemetry.Options{Service: "gateway", Version: version, Env: cfg.Env})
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

	id, err := mtls.Load(cfg.TLSDir)
	if err != nil {
		return err
	}
	id.RegisterMetrics()
	verifier, err := authn.LoadVerifier(cfg.PublicKeyFile)
	if err != nil {
		return fmt.Errorf("read auth public key: %w", err)
	}

	rdb, err := redis.NewClient(cfg.RedisURL)
	if err != nil {
		return err
	}
	defer rdb.Close()

	wallet, err := walletclient.New(cfg.WalletAddr, id.GRPCClient("wallet"), 5*time.Second)
	if err != nil {
		return err
	}
	defer wallet.Close()

	transfer, err := transferclient.New(cfg.TransferAddr, id.GRPCClient("transfer"), 10*time.Second)
	if err != nil {
		return err
	}
	defer transfer.Close()

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: gateway.New(gateway.Config{
			Auth:       upstream(id, "auth", cfg.AuthAddr),
			Webhooks:   upstream(id, "webhook", cfg.WebhookAddr),
			WalletHTTP: upstream(id, "wallet", cfg.WalletHTTPAddr),
			Wallet:     wallet,
			Transfer:   transfer,
			Verifier:   verifier,
			Redis:      rdb,
			IPLimit:    cfg.IPLimit,
			UserLimit:  cfg.UserLimit,
			Origins:    cfg.Origins,
			Proxies:    cfg.TrustedProxies,
			Logger:     logger,
		}),
		ReadHeaderTimeout: 5 * time.Second,  // slowloris: headers sent a byte at a time
		ReadTimeout:       10 * time.Second, // the whole request, body included
		WriteTimeout:      15 * time.Second, // longer than any upstream timeout
		IdleTimeout:       60 * time.Second, // keep-alive connections between requests
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// The services behind it aren't checked: one of them down would take every gateway with it.
	probes := health.New(logger, health.Optional("redis", func(ctx context.Context) error { return rdb.Ping(ctx).Err() }))
	g, gctx := errgroup.WithContext(probes.Drain(ctx, cfg.DrainDelay))
	g.Go(func() error {
		return httpx.Serve(gctx, telemetry.MetricsServer(cfg.MetricsAddr, probes.Register), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		profiler := debug.Mount(http.HandlerFunc(httpx.NotFound))
		return httpx.Serve(gctx, id.HTTPServer(cfg.InternalAddr, profiler, logger), cfg.ShutdownTimeout)
	})
	g.Go(func() error { return httpx.Serve(gctx, srv, cfg.ShutdownTimeout) })
	return g.Wait()
}

func upstream(id *mtls.Identity, service, addr string) gateway.Upstream {
	return gateway.Upstream{URL: &url.URL{Scheme: "https", Host: addr}, Transport: id.Transport(service)}
}
