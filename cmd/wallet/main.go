package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/db"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/fx"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/debug"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"github.com/theaveasso/cnpg/internal/platform/health"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/jobs"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/outbox"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/redis"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/wallet"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
	"golang.org/x/sync/errgroup"
	grpchealth "google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
)

var version = "dev"

func main() {
	cmd := registerCommands()
	cli.Main(cli.Service{
		Name:        "wallet",
		Version:     version,
		ProbeAddr:   probeAddr,
		DatabaseURL: databaseURL,
		Migrations:  db.Migrations("wallet"),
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
		Service: "wallet",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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

	pgpool, err := postgres.Open(ctx, postgres.Options{
		URL:        cfg.DBUrl,
		OwnerURL:   cfg.OwnerURL,
		MaxConns:   cfg.DBMaxConns,
		Migrations: db.Migrations("wallet"),
		Migrate:    cfg.MigrateOnStart,
	})
	if err != nil {
		return err
	}
	defer pgpool.Close()
	postgres.RegisterMetrics("main", pgpool)
	reports, err := postgres.NewPool(ctx, cfg.DBUrl, int32(cfg.DBReportConns))
	if err != nil {
		return err
	}
	defer reports.Close()
	postgres.RegisterMetrics("reports", reports)
	outbox.RegisterMetrics(pgpool)
	wallet.RegisterMetrics(pgpool)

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

	id, err := mtls.Load(cfg.TLSDir)
	if err != nil {
		return err
	}
	id.RegisterMetrics()
	users, err := authn.LoadVerifier(cfg.PublicKeyFile)
	if err != nil {
		return fmt.Errorf("load auth public key %w", err)
	}
	transferTokens, err := authn.LoadVerifier(cfg.TransferKeyFile)
	if err != nil {
		return fmt.Errorf("load transfer public key %w", err)
	}
	verifier := users.TrustService(transferTokens,
		walletv1.WalletService_PlaceHold_FullMethodName,
		walletv1.WalletService_CaptureHold_FullMethodName,
		walletv1.WalletService_ReleaseHold_FullMethodName,
		walletv1.WalletService_DescribeWallet_FullMethodName,
	)

	walletStore := wallet.NewStore(pgpool).ReportsOn(reports)
	providers, err := fxProviders(cfg)
	if err != nil {
		return err
	}
	if len(providers) == 0 {
		logger.Warn("no exchange rates: set WALLET_FX_RATES_URL to allow conversions")
	}
	walletSvc := wallet.NewService(walletStore).WithFX(wallet.FX{
		Rates:    fx.Rates{Providers: providers, MaxAge: cfg.FXMaxRateAge},
		Charges:  fx.Charges{SpreadBps: int64(cfg.FXSpreadBps), FeeBps: int64(cfg.FXFeeBps)},
		QuoteTTL: cfg.FXQuoteTTL,
	})
	keys := idempotency.NewStore(pgpool, rdb)

	// Without Redis or NATS, money still moves: replies come from Postgres, and events wait in the outbox.
	probes := health.New(logger,
		health.Require("postgres", pgpool.Ping),
		health.Optional("redis", func(ctx context.Context) error { return rdb.Ping(ctx).Err() }),
		health.Optional("nats", natsx.Connected(nc)),
	)

	api := http.NewServeMux()
	wallet.NewHandler(walletSvc, keys).Register(api)
	mux := http.NewServeMux()
	mux.Handle("/v1/", mtls.Allow("gateway")(clientip.FromGateway(verifier.Require(httpx.Routes(api)))))
	mux.HandleFunc("/", httpx.NotFound)

	workCtx, stopWork := context.WithCancel(context.Background())
	var work sync.WaitGroup
	work.Go(func() { outbox.NewRelay(pgpool, js, logger).Run(workCtx) })
	work.Go(func() { walletStore.ExpireHolds(workCtx) })

	// Every copy of the service waits to lead, and only the leader runs the jobs. They stop
	// as soon as we are asked to, so another copy can take over.
	runner := jobs.NewRunner(pgpool, logger, walletJobs(pgpool, walletStore, cfg.Jobs)...)
	runner.RegisterMetrics()
	jobsCtx, stopJobs := context.WithCancel(ctx)
	work.Go(func() { jobs.NewElector(pgpool, "wallet", logger).Run(jobsCtx, runner.Run) })
	defer func() {
		stopJobs()
		stopWork()
		work.Wait()
	}()

	grpcSrv := grpcx.NewServer(
		logger,
		id.GRPCServer(mtls.Callers{
			walletv1.WalletService_ServiceDesc.ServiceName:        {"gateway"},
			walletv1.WalletService_PlaceHold_FullMethodName:       {"transfer"},
			walletv1.WalletService_CaptureHold_FullMethodName:     {"transfer"},
			walletv1.WalletService_ReleaseHold_FullMethodName:     {"transfer"},
			walletv1.WalletService_DescribeWallet_FullMethodName:  {"transfer"},
			healthpb.Health_ServiceDesc.ServiceName:               {"gateway", "transfer", "ops"},
			reflectionpb.ServerReflection_ServiceDesc.ServiceName: {"ops"},
		}),
		verifier.UnaryInterceptor(healthpb.Health_ServiceDesc.ServiceName),
	)
	walletv1.RegisterWalletServiceServer(grpcSrv, wallet.NewGRPCServer(walletSvc, keys))
	healthSrv := grpchealth.NewServer()
	healthpb.RegisterHealthServer(grpcSrv, healthSrv)
	if cfg.Env == "dev" {
		reflection.Register(grpcSrv)
	}

	context.AfterFunc(ctx, healthSrv.Shutdown)
	g, gctx := errgroup.WithContext(probes.Drain(ctx, cfg.DrainDelay))
	g.Go(func() error {
		return httpx.Serve(gctx, telemetry.MetricsServer(cfg.HTTPAddr, probes.Register), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		logger.Info("wallet http listening", "addr", cfg.InternalAddr, "metrics", cfg.HTTPAddr)
		return httpx.Serve(gctx, id.HTTPServer(cfg.InternalAddr, debug.Mount(httpx.Standard(mux, logger)), logger), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		logger.Info("wallet grpc listening", "addr", cfg.GRPCAddr)
		return grpcx.Serve(gctx, grpcSrv, cfg.GRPCAddr, cfg.ShutdownTimeout)
	})

	return g.Wait()
}

func fxProviders(cfg Config) ([]fx.Provider, error) {
	var providers []fx.Provider
	for _, u := range []*url.URL{cfg.FXRatesURL, cfg.FXFallbackURL} {
		if u != nil {
			providers = append(providers, fx.NewHTTP(u))
		}
	}
	if len(providers) > 0 || cfg.Env != "dev" {
		return providers, nil
	}
	offline, err := fx.Offline()
	return []fx.Provider{offline}, err
}
