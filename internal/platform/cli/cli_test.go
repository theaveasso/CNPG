package cli

import (
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/audit"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

var errServed = errors.New("the service ran")

func authService() Service {
	return Service{
		Name:        "auth",
		ProbeAddr:   func(env *config.Env) string { return env.String("AUTH_HTTP_ADDR", ":8082") },
		DatabaseURL: func(env *config.Env) string { return env.Required("AUTH_DATABASE_URL") },
		Migrations:  db.Migrations("auth"),
		AuditLog:    true,
		Run:         func() error { return errServed },
	}
}

func run(s Service, args ...string) error {
	flags := flag.NewFlagSet(s.Name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cmd, err := s.command(flags, args)
	if err != nil {
		return err
	}
	return cmd()
}

func TestFlags(t *testing.T) {
	small := authService()
	small.DatabaseURL, small.AuditLog = nil, false
	if err := run(authService()); !errors.Is(err, errServed) {
		t.Errorf("no flags: err = %v, want the service to run", err)
	}
	for _, name := range []string{"-migrate", "-verify-audit"} {
		if err := run(small, name); err == nil || !strings.Contains(err.Error(), "not defined") {
			t.Errorf("%s without a database: err = %v, want an unknown flag", name, err)
		}
		t.Setenv("AUTH_DATABASE_URL", "")
		if err := run(authService(), name); err == nil || !strings.Contains(err.Error(), "AUTH_DATABASE_URL: required") {
			t.Errorf("%s without a setting: err = %v", name, err)
		}
	}
}

func TestHealthcheck(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	t.Setenv("AUTH_HTTP_ADDR", srv.Listener.Addr().String())
	if err := run(authService(), "-healthcheck"); err != nil {
		t.Errorf("ready: %v", err)
	}
	status = http.StatusServiceUnavailable
	if err := run(authService(), "-healthcheck"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("not ready: err = %v, want a 503", err)
	}
	srv.Close()
	if err := run(authService(), "-healthcheck"); err == nil || errors.Is(err, errServed) {
		t.Errorf("not running: err = %v", err)
	}
}

func TestMigrateThenVerifyAudit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	u, err := url.Parse(postgresURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/cli"
	owner := u.String()
	u.User = url.UserPassword("auth_app", "secret")
	t.Setenv("AUTH_OWNER_DATABASE_URL", owner)
	t.Setenv("AUTH_DATABASE_URL", u.String())

	for range 2 {
		if err := run(authService(), "-migrate"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	if err := run(authService(), "-verify-audit"); err != nil {
		t.Fatalf("an empty log: %v", err)
	}

	pool, err := postgres.NewPool(t.Context(), owner, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for range 3 {
		if err := postgres.InTxRetry(t.Context(), pool, func(tx pgx.Tx) error {
			return audit.Record(t.Context(), tx, audit.Event{Action: "login.failed"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	head, err := audit.Verify(t.Context(), pool, audit.Head{})
	if err != nil {
		t.Fatal(err)
	}
	if err := run(authService(), "-verify-audit", "-audit-head", head.String()); err != nil {
		t.Errorf("a whole log: %v", err)
	}
	if err := run(authService(), "-verify-audit", "-audit-head", "nonsense"); err == nil {
		t.Error("a head that isn't one: no error")
	}

	for _, sql := range []string{`ALTER TABLE audit_log DISABLE TRIGGER ALL`, `UPDATE audit_log SET action = 'login.succeeded' WHERE seq = 2`} {
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	var broken *audit.BrokenError
	if err := run(authService(), "-verify-audit"); !errors.As(err, &broken) || broken.Seq != 2 {
		t.Errorf("a changed record: err = %v, want record 2", err)
	}
}
