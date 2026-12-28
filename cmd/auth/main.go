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

	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/auth"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/debug"
	"github.com/theaveasso/cnpg/internal/platform/health"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"golang.org/x/sync/errgroup"
)

var version = "dev"

func main() {
	cmd := registerCommands()
	cli.Main(cli.Service{
		Name:        "auth",
		Version:     version,
		ProbeAddr:   probeAddr,
		DatabaseURL: databaseURL,
		Migrations:  db.Migrations("auth"),
		AuditLog:    true,
		Run: func() error {
			if cmd.given() {
				return cmd.run(os.Stdout)
			}
			return run()
		},
	})
}

func run() error {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := logging.New(os.Stdout, logging.Options{
		Service: "auth",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	stopTracing, err := telemetry.Setup(context.Background(), telemetry.Options{Service: "auth", Version: version, Env: cfg.Env})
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

	pool, err := postgres.Open(ctx, postgres.Options{
		URL:        cfg.DBURL,
		OwnerURL:   cfg.OwnerURL,
		MaxConns:   cfg.DBMaxConns,
		Migrations: db.Migrations("auth"),
		Migrate:    cfg.MigrateOnStart,
	})
	if err != nil {
		return err
	}
	defer pool.Close()
	postgres.RegisterMetrics("main", pool)
	logger.Info("connect to postgres", "max_conns", pool.Config().MaxConns)

	id, err := mtls.Load(cfg.TLSDir)
	if err != nil {
		return err
	}
	id.RegisterMetrics()
	signer, err := authn.LoadSigner(cfg.PrivateKeyFile, cfg.AccessTTL)
	if err != nil {
		return fmt.Errorf("load signing key: %w", err)
	}
	logger.Info("signing key loaded", "key_id", authn.KeyID(signer.PublicKey()))

	store := auth.NewStore(pool, cfg.Limits)
	svc, err := auth.NewService(store, signer, cfg.RefreshTTL)
	if err != nil {
		return fmt.Errorf("create auth service: %w", err)
	}

	probes := health.New(logger, health.Require("postgres", pool.Ping))
	api := http.NewServeMux()
	auth.NewHandler(svc, signer.Verifier()).Register(api)
	api.HandleFunc("/", httpx.NotFound)

	workCtx, stopWork := context.WithCancel(context.Background())
	var work sync.WaitGroup
	work.Go(func() { store.ForgetAttempts(workCtx) })
	defer func() {
		stopWork()
		work.Wait()
	}()

	g, gctx := errgroup.WithContext(probes.Drain(ctx, cfg.DrainDelay))
	g.Go(func() error {
		return httpx.Serve(gctx, telemetry.MetricsServer(cfg.HTTPAddr, probes.Register), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		logger.Info("auth service listening", "addr", cfg.InternalAddr, "metrics", cfg.HTTPAddr)
		return httpx.Serve(gctx, id.HTTPServer(cfg.InternalAddr, debug.Mount(httpx.Standard(api, logger)), logger), cfg.ShutdownTimeout)
	})
	return g.Wait()
}
