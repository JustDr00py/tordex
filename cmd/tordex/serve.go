package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tordex/tordex/internal/addon"
	"github.com/tordex/tordex/internal/config"
	"github.com/tordex/tordex/internal/obs"
	"github.com/tordex/tordex/internal/store"
)

const shutdownTimeout = 10 * time.Second

func serve(getenv func(string) string, stderr io.Writer) int {
	cfg, err := config.Load(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "invalid configuration:\n%v\n", err)
		return 1
	}
	log := obs.NewLogger(stderr, cfg.LogLevel)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("cannot create database pool", "err", err)
		return 1
	}
	defer db.Close()

	applied, err := migrateWithRetry(ctx, db, log)
	if err != nil {
		log.Error("database migration failed", "err", err)
		return 1
	}
	for _, m := range applied {
		log.Info("applied migration", "version", m.Version, "source", m.Source)
	}

	mux := http.NewServeMux()
	obs.Register(mux, obs.NewRegistry(version), db, version, log)
	if cfg.Has(config.RoleAPI) {
		(&addon.Server{PublicURL: cfg.PublicURL.String(), Version: version, Password: cfg.AddonPassword, Log: log}).Register(mux)
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           addon.Middleware(mux, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("tordex starting", "version", version, "config", cfg)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server failed", "err", err)
			return 1
		}
		return 0
	case <-ctx.Done():
	}

	log.Info("shutting down", "timeout", shutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
		return 1
	}
	log.Info("stopped")
	return 0
}
