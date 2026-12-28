package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/debug"
	"github.com/theaveasso/cnpg/internal/platform/health"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
	"github.com/theaveasso/cnpg/internal/webhook"
	"golang.org/x/sync/errgroup"
)

var version = "dev"

func main() {
	cli.Main(cli.Service{
		Name:        "webhook",
		Version:     version,
		ProbeAddr:   probeAddr,
		DatabaseURL: databaseURL,
		Migrations:  db.Migrations("webhook"),
		Run:         run,
	})
}

func run() error {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := logging.New(os.Stdout, logging.Options{
		Service: "webhook",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())
	if cfg.AllowPrivate {
		logger.Warn("webhooks may go to private addresses: for local development only")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	stopTracing, err := telemetry.Setup(context.Background(), telemetry.Options{Service: "webhook", Version: version, Env: cfg.Env})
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
	sealer, err := webhook.LoadSealer(cfg.SecretKeyFile)
	if err != nil {
		return fmt.Errorf("%w (make keys creates it)", err)
	}

	pool, err := postgres.Open(ctx, postgres.Options{
		URL:        cfg.DBUrl,
		OwnerURL:   cfg.OwnerURL,
		MaxConns:   cfg.DBMaxConns,
		Migrations: db.Migrations("webhook"),
		Migrate:    cfg.MigrateOnStart,
	})
	if err != nil {
		return err
	}
	defer pool.Close()
	postgres.RegisterMetrics("main", pool)
	webhook.RegisterMetrics(pool)

	guard := webhook.Guard{AllowPrivate: cfg.AllowPrivate}
	worker := webhook.NewWorker(pool, webhook.NewClient(guard, cfg.Timeout), sealer, logger, cfg.Worker)
	svc := webhook.NewService(pool, sealer, worker.Wake, webhook.Options{
		Guard: guard, MaxEndpoints: cfg.MaxEndpoints, SecretOverlap: cfg.SecretOverlap,
	})
	if err := svc.CheckKey(ctx); err != nil {
		return err
	}

	nc, err := natsx.Connect(cfg.NatsUrl, "webhook", logger)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}
	for _, stream := range []jetstream.StreamConfig{transferevents.StreamConfig(), walletevents.StreamConfig()} {
		if err := natsx.EnsureStream(ctx, js, stream); err != nil {
			return err
		}
	}
	fanOut := webhook.NewFanOut(pool, worker.Wake, logger)
	var consumers []jetstream.ConsumeContext
	defer func() { natsx.StopConsuming(nc, cfg.ShutdownTimeout, consumers...) }()
	for stream, subjects := range webhook.Subjects {
		cc, err := fanOut.Consume(ctx, js, stream, subjects...)
		if err != nil {
			return err
		}
		consumers = append(consumers, cc)
		natsx.RegisterMetrics(js, stream, webhook.Consumer)
	}

	probes := health.New(logger,
		health.Require("postgres", pool.Ping),
		health.Require("nats", natsx.Connected(nc)),
	)
	api := http.NewServeMux()
	webhook.NewHandler(svc).Register(api)
	api.HandleFunc("/", httpx.NotFound)
	mux := http.NewServeMux()
	mux.Handle("/v1/", mtls.Allow("gateway")(clientip.FromGateway(verifier.Require(httpx.Routes(api)))))
	mux.HandleFunc("/", httpx.NotFound)

	logger.Info("webhook service listening", "addr", cfg.InternalAddr, "metrics", cfg.HTTPAddr)
	g, gctx := errgroup.WithContext(probes.Drain(ctx, cfg.DrainDelay))
	g.Go(func() error {
		return httpx.Serve(gctx, telemetry.MetricsServer(cfg.HTTPAddr, probes.Register), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		return httpx.Serve(gctx, id.HTTPServer(cfg.InternalAddr, debug.Mount(httpx.Standard(mux, logger)), logger), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		worker.Run(gctx)
		return nil
	})
	g.Go(func() error {
		worker.Prune(gctx)
		return nil
	})
	return g.Wait()
}
