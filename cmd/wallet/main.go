package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

var logger *slog.Logger
var pool *pgxpool.Pool
var cfg Config

func main() {
	var err error
	cfg, err = loadConfig(config.New(os.LookupEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "wallet:", err)
		os.Exit(2)
	}

	logger = slog.New(slog.NewTextHandler(os.Stdout, nil))

	pool, err = postgres.NewPool(context.Background(), cfg.DatabaseUrl)
	if err != nil {
		logger.Error("wallet: connect to postgres", "error", err)
		os.Exit(1)
	}
	logger.Info("wallet: connect to postgres", "max_conns", cfg.DbMaxConns)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthCheck)
	mux.HandleFunc("GET /readyz", readyCheck)

	srv := &http.Server{
		Addr:              cfg.HttpAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("wallet service listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("wallet: server failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	logger.Info("wallet: shutdown gracefully")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("wallet: shutdown failed", "err", err)
	}
	logger.Info("wallet: server stopped")

	pool.Close()
	logger.Info("wallet: database pool closed")
}

func healthCheck(w http.ResponseWriter, r *http.Request) {
	logger.Info("wallet: health check", "remote", r.RemoteAddr)
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status": "ok"}` + "\n"))
}

func readyCheck(w http.ResponseWriter, r *http.Request) {
	logger.Info("wallet: ready check", "remote", r.RemoteAddr)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	if err := pool.Ping(ctx); err != nil {
		logger.Warn("wallet: not ready: database unreachable", "err", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":"unavailable"}` + "\n"))
		return
	}
	w.Write([]byte(`{"status":"ready"}` + "\n"))
}
