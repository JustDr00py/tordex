package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// migrateTimeout bounds how long `tordex migrate` and startup migrations wait
// for Postgres to accept connections.
const migrateTimeout = 60 * time.Second

// migrateCmd applies pending migrations. It needs only TORDEX_DATABASE_URL so
// it can run as a one-off job without the rest of the configuration.
func migrateCmd(getenv func(string) string, stdout, stderr io.Writer) int {
	dsn := getenv("TORDEX_DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(stderr, "migrate: TORDEX_DATABASE_URL is required")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	s, err := store.Open(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "migrate: %v\n", err)
		return 1
	}
	defer s.Close()
	applied, err := migrateWithRetry(ctx, s, slog.New(slog.DiscardHandler))
	for _, m := range applied {
		fmt.Fprintf(stdout, "applied %05d %s\n", m.Version, m.Source)
	}
	if err != nil {
		fmt.Fprintf(stderr, "migrate: %v\n", err)
		return 1
	}
	cur, _, err := s.SchemaVersion(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "migrate: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "schema at version %d\n", cur)
	return 0
}

// migrateWithRetry waits for the database to accept connections, then
// migrates. Startup order in compose is not a guarantee that Postgres is
// ready, so connection failures are retried until migrateTimeout.
func migrateWithRetry(ctx context.Context, s *store.Store, log *slog.Logger) ([]store.MigrationResult, error) {
	ctx, cancel := context.WithTimeout(ctx, migrateTimeout)
	defer cancel()
	delay := 500 * time.Millisecond
	for {
		err := s.Pool.Ping(ctx)
		if err == nil {
			return s.Migrate(ctx)
		}
		log.Warn("database not reachable yet", "err", err, "retry_in", delay.String())
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("database not reachable: %w", err)
		case <-time.After(delay):
		}
		delay = min(delay*2, 5*time.Second)
	}
}
