package postgres_test

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/testkit"
	"golang.org/x/sync/errgroup"
)

func as(t *testing.T, dsn, user, password string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, password)
	return u.String()
}

func codeOf(err error) string {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pgErr.Code
	}
	return ""
}

func TestRuntimeRole(t *testing.T) {
	t.Parallel()
	refused := map[string][]string{
		"auth": {
			`UPDATE users SET roles = '{reviewer}'`,
			`INSERT INTO users (email, password_hash, roles) VALUES ('eve@example.com', 'x', '{reviewer}')`,
			`UPDATE users SET password_hash = 'x'`,
			`DELETE FROM users`,
			`UPDATE refresh_tokens SET user_id = gen_random_uuid()`,
			`DELETE FROM refresh_tokens`,
		},
		"wallet": {
			`UPDATE entries SET amount = 1`,
			`DELETE FROM entries`,
			`DELETE FROM transactions`,
			`UPDATE accounts SET owner_id = gen_random_uuid()`,
			`DELETE FROM accounts`,
			`UPDATE settlement_lines SET amount = 1`,
			`DELETE FROM holds`,
			`DELETE FROM balance_snapshots`,
		},
		"transfer": {
			`UPDATE risk_decisions SET decision = 'allow'`,
			`DELETE FROM risk_decisions`,
			`DELETE FROM transfers`,
		},
		"notification": {
			`DELETE FROM notifications`,
			`UPDATE dead_letters SET payload = ''`,
		},
		"webhook": {
			`UPDATE webhook_attempts SET status = 200`,
			`DELETE FROM webhook_attempts`,
		},
	}
	every := []string{
		`UPDATE schema_migrations SET version = 1`,
		`CREATE TABLE mine (id int)`,
		`CREATE TEMPORARY TABLE mine (id int)`,
		`CREATE ROLE mallory`,
	}
	audited := []string{`UPDATE audit_log SET actor = 'x'`, `DELETE FROM audit_log`, `TRUNCATE audit_log`,
		`ALTER TABLE audit_log DISABLE TRIGGER ALL`, `DROP TABLE audit_log`}

	for service, statements := range refused {
		t.Run(service, func(t *testing.T) {
			t.Parallel()
			owner := emptyDatabase(t)
			app := as(t, owner, service+"_app", "it's a p@ss/word")
			var g errgroup.Group
			for range 4 {
				g.Go(func() error {
					_, err := postgres.MigrateAs(t.Context(), owner, app, db.Migrations(service))
					return err
				})
			}
			if err := g.Wait(); err != nil {
				t.Fatal(err)
			}
			if err := checkSchema(t, app, db.Migrations(service)); err != nil {
				t.Errorf("the service can't start: %v", err)
			}

			conn, err := pgx.Connect(t.Context(), app)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(t.Context())
			rows, _ := conn.Query(t.Context(), `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public'`)
			tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			unread := query[int](t, owner, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`) - len(tables)
			if unread != 0 {
				t.Errorf("%d tables have no grant at all: did a migration add one and forget it?", unread)
			}
			for _, table := range tables {
				if _, err := conn.Exec(t.Context(), "SELECT * FROM "+table); err != nil {
					t.Errorf("read %s: %v", table, err)
				}
			}

			statements = append(statements, every...)
			if service == "auth" || service == "wallet" || service == "transfer" {
				statements = append(statements, audited...)
			}
			for _, sql := range statements {
				if _, err := conn.Exec(t.Context(), sql); codeOf(err) != "42501" {
					t.Errorf("%s: err = %v, want permission denied", sql, err)
				}
			}

			other := emptyDatabase(t)
			exec(t, other, `DO $$ BEGIN EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database()); END $$`)
			if _, err := pgx.Connect(t.Context(), as(t, other, service+"_app", "it's a p@ss/word")); codeOf(err) != "42501" {
				t.Errorf("connect to another service's database: err = %v, want permission denied", err)
			}
		})
	}
}

func TestMigrateAsChangesThePassword(t *testing.T) {
	t.Parallel()
	owner := emptyDatabase(t)
	files := migrations(`CREATE TABLE things (id int); CREATE ROLE things_app NOLOGIN`)
	for _, password := range []string{"first", "second"} {
		app := as(t, owner, "things_app", password)
		if _, err := postgres.MigrateAs(t.Context(), owner, app, files); err != nil {
			t.Fatal(err)
		}
		if got := query[string](t, app, "SELECT current_user"); got != "things_app" {
			t.Errorf("signed in as %s", got)
		}
	}
	if _, err := pgx.Connect(t.Context(), as(t, owner, "things_app", "first")); codeOf(err) != "28P01" {
		t.Errorf("the old password: err = %v, want it refused", err)
	}

	for name, tt := range map[string]struct{ dsn, want string }{
		"a role no migration made": {as(t, owner, "nobody_app", "x"), "no role nobody_app"},
		"no password":              {as(t, owner, "things_app", ""), "no password"},
	} {
		if _, err := postgres.MigrateAs(t.Context(), owner, tt.dsn, files); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want one with %q", name, err, tt.want)
		}
	}
}

func TestSuperuserWarning(t *testing.T) {
	owner := emptyDatabase(t)
	for user, want := range map[string]bool{owner: true, as(t, owner, "auth_app", "secret"): false} {
		log := testkit.Logs(t)
		pool, err := postgres.Open(t.Context(), postgres.Options{
			URL: user, OwnerURL: owner, MaxConns: 1, Migrations: db.Migrations("auth"), Migrate: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		pool.Close()
		if got := strings.Contains(log.String(), "as a superuser"); got != want {
			t.Errorf("%s: warned = %v, want %v: %s", pool.Config().ConnConfig.User, got, want, log)
		}
	}
}

func TestMigrateAsOneUser(t *testing.T) {
	t.Parallel()
	dsn := emptyDatabase(t)
	for _, owner := range []string{"", dsn} {
		if _, err := postgres.MigrateAs(t.Context(), owner, dsn, db.Migrations("auth")); err != nil {
			t.Errorf("owner %q: %v", owner, err)
		}
	}
	if err := checkSchema(t, dsn, db.Migrations("auth")); err != nil {
		t.Error(err)
	}
}

func TestMigrationsDownAndUp(t *testing.T) {
	t.Parallel()
	for _, service := range []string{"auth", "wallet", "transfer", "notification", "webhook"} {
		t.Run(service, func(t *testing.T) {
			t.Parallel()
			dsn := emptyDatabase(t)
			src, err := iofs.New(db.Migrations(service), ".")
			if err != nil {
				t.Fatal(err)
			}
			m, err := migrate.NewWithSourceInstance("iofs", src, strings.Replace(dsn, "postgres://", "pgx5://", 1))
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			for i, step := range []func() error{m.Up, m.Down, m.Up} {
				if err := step(); err != nil {
					t.Fatalf("step %d: %v", i+1, err)
				}
			}
			if err := checkSchema(t, dsn, db.Migrations(service)); err != nil {
				t.Error(err)
			}
		})
	}
}
