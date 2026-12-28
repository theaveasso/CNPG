package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/golang-migrate/migrate/v4/database"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"golang.org/x/sync/errgroup"
)

var databases atomic.Int32

func emptyDatabase(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	name := fmt.Sprintf("migrate_%d", databases.Add(1))
	exec(t, postgresURL, "CREATE DATABASE "+name)
	u, err := url.Parse(postgresURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func exec(t *testing.T, dsn, sql string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func query[T any](t *testing.T, dsn, sql string) T {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var v T
	if err := conn.QueryRow(t.Context(), sql).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func checkSchema(t *testing.T, dsn string, files fs.FS) error {
	t.Helper()
	pool, err := postgres.NewPool(t.Context(), dsn, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	return postgres.CheckSchema(t.Context(), pool, files)
}

func migrations(sql ...string) fstest.MapFS {
	files := fstest.MapFS{}
	for i, up := range sql {
		files[fmt.Sprintf("%06d_step.up.sql", i+1)] = &fstest.MapFile{Data: []byte(up)}
	}
	return files
}

func TestMigrateManyCopiesAtOnce(t *testing.T) {
	t.Parallel()
	files := migrations(
		"CREATE TABLE runs (step int); INSERT INTO runs VALUES (1); SELECT pg_sleep(0.3)",
		"INSERT INTO runs VALUES (2); SELECT pg_sleep(0.3)",
		"INSERT INTO runs VALUES (3)",
	)
	dsn := emptyDatabase(t)

	var g errgroup.Group
	for range 8 {
		g.Go(func() error {
			version, err := postgres.Migrate(t.Context(), dsn, files)
			if err == nil && version != 3 {
				err = fmt.Errorf("version = %d, want 3", version)
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := query[string](t, dsn, "SELECT string_agg(step::text, ',') FROM runs"); got != "1,2,3" {
		t.Errorf("steps run = %s, want 1,2,3", got)
	}
}

func TestMigrateCreatesTheDatabase(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	u, err := url.Parse(postgresURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/not-there-yet"

	var g errgroup.Group
	for range 8 {
		g.Go(func() error {
			_, err := postgres.Migrate(t.Context(), u.String(), migrations("CREATE TABLE a ()"))
			return err
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	if n := query[int](t, u.String(), "SELECT count(*) FROM a"); n != 0 {
		t.Errorf("rows = %d, want an empty table", n)
	}
}

func TestMigrateWaitsForMigrateCommand(t *testing.T) {
	t.Parallel()
	dsn := emptyDatabase(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := database.GenerateAdvisoryLockId(u.Path, "public", "schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), "SELECT pg_advisory_lock("+lock+")"); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := postgres.Migrate(t.Context(), dsn, migrations("CREATE TABLE a ()"))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Migrate returned %v while the migrate command held the lock", err)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := conn.Exec(t.Context(), "SELECT pg_advisory_unlock_all()"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestMigrateEveryService(t *testing.T) {
	t.Parallel()
	for _, service := range []string{"auth", "wallet", "transfer", "notification", "webhook"} {
		t.Run(service, func(t *testing.T) {
			t.Parallel()
			files := db.Migrations(service)
			dsn := emptyDatabase(t)

			if err := checkSchema(t, dsn, files); err == nil {
				t.Error("CheckSchema on an empty database: err = nil")
			}
			version, err := postgres.Migrate(t.Context(), dsn, files)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkSchema(t, dsn, files); err != nil {
				t.Errorf("CheckSchema after Migrate: %v", err)
			}

			downs, err := fs.Glob(files, "*.down.sql")
			if err != nil || len(downs) != int(version) {
				t.Fatalf("%d down migrations, want %d (%v)", len(downs), version, err)
			}
			for i := len(downs) - 1; i >= 0; i-- {
				down, err := fs.ReadFile(files, downs[i])
				if err != nil {
					t.Fatal(err)
				}
				exec(t, dsn, string(down))
			}
			exec(t, dsn, "TRUNCATE schema_migrations")
			if _, err := postgres.Migrate(t.Context(), dsn, files); err != nil {
				t.Errorf("up again after going down: %v", err)
			}
		})
	}
}

func TestMigrateLeavesNewerDatabaseAlone(t *testing.T) {
	t.Parallel()
	newer := migrations("CREATE TABLE a ()", "CREATE TABLE b ()")
	older := migrations("CREATE TABLE a ()")
	dsn := emptyDatabase(t)
	if _, err := postgres.Migrate(t.Context(), dsn, newer); err != nil {
		t.Fatal(err)
	}

	version, err := postgres.Migrate(t.Context(), dsn, older)
	if err != nil || version != 2 {
		t.Errorf("Migrate = %d, %v, want 2 and no error", version, err)
	}
	if err := checkSchema(t, dsn, older); err != nil {
		t.Errorf("CheckSchema: %v", err)
	}
}

func TestMigrateFailedMigration(t *testing.T) {
	t.Parallel()
	files := migrations("CREATE TABLE a ()", "BEGIN; CREATE TABLE b (); SELECT 1/0; COMMIT")
	dsn := emptyDatabase(t)

	if _, err := postgres.Migrate(t.Context(), dsn, files); err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("first run: err = %v, want the SQL error", err)
	}
	if _, err := postgres.Migrate(t.Context(), dsn, files); err == nil || !strings.Contains(err.Error(), "migrate-force") {
		t.Errorf("second run: err = %v, want advice to use migrate-force", err)
	}
	if err := checkSchema(t, dsn, files); err == nil {
		t.Error("CheckSchema: err = nil")
	}
	if query[bool](t, dsn, "SELECT to_regclass('b') IS NOT NULL") {
		t.Error("the failed migration left a table behind")
	}
}

func TestMigrateFinishesRunningMigrationWhenStopped(t *testing.T) {
	t.Parallel()
	files := migrations(
		"CREATE TABLE a ()",
		"SELECT pg_sleep(1); CREATE TABLE b ()",
		"CREATE TABLE c ()",
	)
	dsn := emptyDatabase(t)

	ctx, stop := context.WithCancel(t.Context())
	time.AfterFunc(500*time.Millisecond, stop)
	version, err := postgres.Migrate(ctx, dsn, files)
	if !errors.Is(err, context.Canceled) || version != 2 {
		t.Errorf("Migrate = %d, %v, want 2 and context canceled", version, err)
	}
	if query[bool](t, dsn, "SELECT dirty FROM schema_migrations") {
		t.Error("the database is dirty")
	}
	if version, err := postgres.Migrate(t.Context(), dsn, files); err != nil || version != 3 {
		t.Errorf("next run = %d, %v, want 3", version, err)
	}
}
