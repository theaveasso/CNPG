package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/db"
	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/debug"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/health"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/outbox"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/redis"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"golang.org/x/sync/errgroup"
	grpchealth "google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
)

const (
	walletTimeout   = 3 * time.Second
	serviceTokenTTL = time.Minute
)

var version = "dev"

func main() {
	job := flag.String("run-job", "", "run a job now, only retention so far, and exit")
	cli.Main(cli.Service{
		Name:        "transfer",
		Version:     version,
		ProbeAddr:   probeAddr,
		DatabaseURL: databaseURL,
		Migrations:  db.Migrations("transfer"),
		AuditLog:    true,
		Run: func() error {
			if *job != "" {
				return runJob(os.Stdout, *job)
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
		Service: "transfer",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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

	pool, err := postgres.Open(ctx, postgres.Options{
		URL:        cfg.DBUrl,
		OwnerURL:   cfg.OwnerURL,
		MaxConns:   cfg.DBMaxConns,
		Migrations: db.Migrations("transfer"),
		Migrate:    cfg.MigrateOnStart,
	})
	if err != nil {
		return err
	}
	defer pool.Close()
	postgres.RegisterMetrics("main", pool)
	outbox.RegisterMetrics(pool)
	transfer.RegisterMetrics(pool)

	id, err := mtls.Load(cfg.TLSDir)
	if err != nil {
		return err
	}
	id.RegisterMetrics()

	verifier, err := authn.LoadVerifier(cfg.PublicKeyFile)
	if err != nil {
		return fmt.Errorf("load auth public key: %w", err)
	}
	signer, err := authn.LoadSigner(cfg.PrivateKeyFile, serviceTokenTTL)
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

	wallet, err := walletclient.New(cfg.WalletAddr, id.GRPCClient("wallet"), walletTimeout)
	if err != nil {
		return err
	}
	defer wallet.Close()

	rdb, err := redis.NewClient(cfg.RedisURL)
	if err != nil {
		return err
	}
	defer rdb.Close()

	svc := transfer.NewService(pool, wallet, signer, transfer.Options{
		Redis:         rdb,
		Limits:        cfg.Limits,
		Rates:         cfg.Rates,
		ReviewTimeout: cfg.ReviewTimeout,
	})

	workCtx, stopWork := context.WithCancel(context.Background())
	var work sync.WaitGroup
	work.Go(func() { svc.Recover(workCtx) })
	work.Go(func() { outbox.NewRelay(pool, js, logger).Run(workCtx) })

	// Only the leader runs the jobs, as in the wallet.
	runner := jobs.NewRunner(pool, logger, transferJobs(pool, cfg.OutboxRetention)...)
	runner.RegisterMetrics()
	jobsCtx, stopJobs := context.WithCancel(ctx)
	work.Go(func() { jobs.NewElector(pool, "transfer", logger).Run(jobsCtx, runner.Run) })
	defer func() {
		stopJobs()
		stopWork()
		work.Wait()
	}()

	srv := grpcx.NewServer(
		logger,
		id.GRPCServer(mtls.Callers{
			transferv1.TransferService_ServiceDesc.ServiceName:    {"gateway"},
			healthpb.Health_ServiceDesc.ServiceName:               {"gateway", "ops"},
			reflectionpb.ServerReflection_ServiceDesc.ServiceName: {"ops"},
		}),
		verifier.UnaryInterceptor(healthpb.Health_ServiceDesc.ServiceName),
	)
	transferv1.RegisterTransferServiceServer(srv, transfer.NewGRPCServer(svc))
	healthSrv := grpchealth.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	if cfg.Env == "dev" {
		reflection.Register(srv)
	}

	// Without NATS, transfers still run: their events wait in the outbox. Without Redis, Postgres counts.
	probes := health.New(logger,
		health.Require("postgres", pool.Ping),
		health.Optional("nats", natsx.Connected(nc)),
		health.Optional("redis", func(ctx context.Context) error { return rdb.Ping(ctx).Err() }),
	)
	context.AfterFunc(ctx, healthSrv.Shutdown)
	g, gctx := errgroup.WithContext(probes.Drain(ctx, cfg.DrainDelay))
	g.Go(func() error {
		return httpx.Serve(gctx, telemetry.MetricsServer(cfg.MetricsAddr, probes.Register), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		reviews := transfer.NewReviewHandler(svc, verifier, logger)
		return httpx.Serve(gctx, id.HTTPServer(cfg.InternalAddr, debug.Mount(reviews), logger), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		logger.Info("transfer grpc listening", "addr", cfg.GRPCAddr, "reviews", cfg.InternalAddr, "metrics", cfg.MetricsAddr)
		return grpcx.Serve(gctx, srv, cfg.GRPCAddr, cfg.ShutdownTimeout)
	})
	return g.Wait()
}
