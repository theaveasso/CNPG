// Package cli gives every service the same flags: -migrate and -healthcheck.
// Each needs only its own setting, so a migration job gets no keys or other secrets.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/health"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

type Service struct {
	Name        string
	Version     string
	ProbeAddr   func(*config.Env) string // where /readyz answers
	DatabaseURL func(*config.Env) string // nil without a database
	Migrations  fs.FS
	Run         func() error
}

func Main(s Service) {
	healthcheck := flag.Bool("healthcheck", false, "exit 0 if the running service is ready")
	migrate := new(bool)
	if s.DatabaseURL != nil {
		migrate = flag.Bool("migrate", false, "apply the database migrations, and exit")
	}
	flag.Parse()

	run := s.Run
	switch {
	case *healthcheck:
		run = s.healthcheck
	case *migrate:
		run = s.migrate
	}
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", s.Name, err)
		os.Exit(1)
	}
}

func (s Service) healthcheck() error {
	env := config.New(os.LookupEnv)
	addr := s.ProbeAddr(env)
	if err := env.Err(); err != nil {
		return err
	}
	return health.Probe(addr)
}

func (s Service) migrate() error {
	env := config.New(os.LookupEnv)
	url := s.DatabaseURL(env)
	format := "text"
	if env.String("APP_ENV", "dev") == "prod" {
		format = "json"
	}
	format = env.OneOf("LOG_FORMAT", format, "text", "json")
	if err := env.Err(); err != nil {
		return err
	}
	logger := logging.New(os.Stdout, logging.Options{Service: s.Name, Version: s.Version, Format: format})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	version, err := postgres.Migrate(ctx, url, s.Migrations)
	if err != nil {
		return err
	}
	logger.Info("database migrated", "schema_version", version)
	return nil
}
