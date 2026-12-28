// Package testkit starts throwaway containers for tests.
package testkit

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tclog "github.com/testcontainers/testcontainers-go/log"
	"github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/modules/redis"
	"github.com/testcontainers/testcontainers-go/wait"
)

// The same images as docker-compose.yml.
const (
	postgresImage = "postgres:18-alpine"
	natsImage     = "nats:2.11-alpine"
	redisImage    = "redis:8.12-alpine"
	mailpitImage  = "axllent/mailpit:v1.27"
)

type Kit struct {
	ctx        context.Context
	containers []testcontainers.Container
	err        error
}

// Main runs a package's tests with the containers start asks for. With -short it starts none.
func Main(m *testing.M, start func(*Kit)) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	if !testing.Verbose() {
		tclog.SetDefault(tclog.NewNoopLogger())
	}
	k := &Kit{ctx: context.Background()}
	start(k)
	code := 1
	if k.err != nil {
		fmt.Fprintln(os.Stderr, "testkit:", k.err)
	} else {
		code = m.Run()
	}
	for _, c := range k.containers {
		testcontainers.TerminateContainer(c)
	}
	os.Exit(code)
}
func (k *Kit) keep(c testcontainers.Container, err error) bool {
	k.containers = append(k.containers, c)
	k.err = err
	return err == nil
}
func (k *Kit) Postgres(service string) string {
	if k.err != nil {
		return ""
	}
	dir := filepath.Join(ModuleRoot(), "db", service, "migrations")
	migrations, _ := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if len(migrations) == 0 {
		k.err = fmt.Errorf("no migrations in %s", dir)
		return ""
	}
	c, err := postgres.Run(k.ctx, postgresImage,
		postgres.WithDatabase(service),
		postgres.WithUsername("cnpg"),
		postgres.WithPassword("cnpg"),
		postgres.WithOrderedInitScripts(migrations...),
		postgres.BasicWaitStrategies(),
		// Parallel tests have a pool each: on a computer with many cores that is more than the usual 100.
		testcontainers.WithCmdArgs("-c", "max_connections=300"),
	)
	if !k.keep(c, err) {
		return ""
	}
	url, err := c.ConnectionString(k.ctx, "sslmode=disable")
	k.err = err
	return url
}
func (k *Kit) NATS() string {
	if k.err != nil {
		return ""
	}
	c, err := nats.Run(k.ctx, natsImage)
	if !k.keep(c, err) {
		return ""
	}
	url, err := c.ConnectionString(k.ctx)
	k.err = err
	return url
}
func (k *Kit) Redis() string {
	if k.err != nil {
		return ""
	}
	c, err := redis.Run(k.ctx, redisImage)
	if !k.keep(c, err) {
		return ""
	}
	url, err := c.ConnectionString(k.ctx)
	k.err = err
	return url
}

// Logs catches what goes to the default logger. Tests that use it can't be parallel.
func Logs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &log
}

// ModuleRoot is the directory with go.mod.
func ModuleRoot() string {
	dir, _ := os.Getwd()
	for dir != filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	return dir
}

// Mailpit catches every email. It returns where to send them, and the API that lists them.
func (k *Kit) Mailpit() (smtp, api string) {
	if k.err != nil {
		return "", ""
	}
	c, err := testcontainers.Run(k.ctx, mailpitImage,
		testcontainers.WithExposedPorts("1025/tcp", "8025/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/readyz").WithPort("8025/tcp")))
	if !k.keep(c, err) {
		return "", ""
	}
	if smtp, k.err = c.PortEndpoint(k.ctx, "1025/tcp", ""); k.err != nil {
		return "", ""
	}
	api, k.err = c.PortEndpoint(k.ctx, "8025/tcp", "http")
	return smtp, api
}
