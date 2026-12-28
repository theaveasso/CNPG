// Package cli gives every service the same flags: -migrate, -healthcheck and -verify-audit.
// Each needs only its own setting, so a migration job gets no keys or other secrets.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/theaveasso/cnpg/internal/platform/audit"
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
	AuditLog    bool // the database has one
	Run         func() error
}

func Main(s Service) {
	run, err := s.command(flag.CommandLine, os.Args[1:])
	if err == nil {
		err = run()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", s.Name, err)
		os.Exit(1)
	}
}

// command is what the flags ask for.
func (s Service) command(flags *flag.FlagSet, args []string) (func() error, error) {
	healthcheck := flags.Bool("healthcheck", false, "exit 0 if the running service is ready")
	migrate := new(bool)
	if s.DatabaseURL != nil {
		migrate = flags.Bool("migrate", false, "apply the database migrations, and exit")
	}
	verify, known := new(bool), new(string)
	if s.AuditLog {
		verify = flags.Bool("verify-audit", false, "check that nobody changed the audit log, and exit")
		known = flags.String("audit-head", "", "with -verify-audit: the `head` an earlier check printed")
	}
	if err := flags.Parse(args); err != nil {
		return nil, err
	}

	switch {
	case *healthcheck:
		return s.healthcheck, nil
	case *migrate:
		return s.migrate, nil
	case *verify:
		return func() error { return s.verifyAudit(*known) }, nil
	}
	return s.Run, nil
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
	url, owner := s.DatabaseURL(env), OwnerURL(env, s.Name)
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
	version, err := postgres.MigrateAs(ctx, owner, url, s.Migrations)
	if err != nil {
		return err
	}
	logger.Info("database migrated", "schema_version", version)
	return nil
}

// OwnerURL is who runs the service's migrations and owns its tables. It is empty when the
// service has only one login.
func OwnerURL(env *config.Env, service string) string {
	return env.String(strings.ToUpper(service)+"_OWNER_DATABASE_URL", "")
}

func (s Service) verifyAudit(head string) error {
	env := config.New(os.LookupEnv)
	url := s.DatabaseURL(env)
	if err := env.Err(); err != nil {
		return err
	}
	var known audit.Head
	if head != "" {
		var err error
		if known, err = audit.ParseHead(head); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := postgres.NewPool(ctx, url, 2)
	if err != nil {
		return err
	}
	defer pool.Close()
	last, err := audit.Verify(ctx, pool, known)
	if err != nil {
		return err
	}
	if last.Seq == 0 {
		fmt.Println("The audit log is empty.")
		return nil
	}
	fmt.Printf("The audit log is whole: %d records.\nKeep this somewhere else, for the next check: %s\n", last.Seq, last)
	return nil
}
