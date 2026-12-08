// Package store owns the Postgres connection pool, schema migrations and the
// queries for torrents, files, parse results, matches and metadata.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store wraps the connection pool. Safe for concurrent use.
type Store struct {
	Pool *pgxpool.Pool

	db       *sql.DB // database/sql view of Pool, for goose
	provider *goose.Provider
	migrated atomic.Bool
}

// Open creates the pool. pgxpool connects lazily, so Open succeeds even if
// Postgres is not up yet; use Ping or Migrate to wait for it.
func Open(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	db := stdlib.OpenDBFromPool(pool)
	sub, err := fs.Sub(migrationFS, "migrations")
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrations fs: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, sub)
	if err != nil {
		_ = db.Close()
		pool.Close()
		return nil, fmt.Errorf("migration provider: %w", err)
	}
	return &Store{Pool: pool, db: db, provider: p}, nil
}

// Close releases all connections.
func (s *Store) Close() {
	_ = s.db.Close()
	s.Pool.Close()
}

// MigrationResult describes one applied migration.
type MigrationResult struct {
	Version int64
	Source  string
}

// Migrate applies all pending migrations and returns the ones it applied.
// goose takes a Postgres advisory lock, so concurrent callers are safe.
func (s *Store) Migrate(ctx context.Context) ([]MigrationResult, error) {
	res, err := s.provider.Up(ctx)
	out := make([]MigrationResult, 0, len(res))
	for _, r := range res {
		out = append(out, MigrationResult{Version: r.Source.Version, Source: r.Source.Path})
	}
	if err != nil {
		return out, fmt.Errorf("migrate: %w", err)
	}
	s.migrated.Store(true)
	return out, nil
}

// SchemaVersion returns the current and the newest known migration version.
func (s *Store) SchemaVersion(ctx context.Context) (current, latest int64, err error) {
	current, err = s.provider.GetDBVersion(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("schema version: %w", err)
	}
	srcs := s.provider.ListSources()
	if len(srcs) > 0 {
		latest = srcs[len(srcs)-1].Version
	}
	return current, latest, nil
}

// ErrMigrationsPending is returned by Ping when the schema is behind.
var ErrMigrationsPending = errors.New("database migrations pending")

// Ping reports whether the database is reachable and fully migrated. Used by
// /readyz. Once migrations are seen as applied, only the connection is checked.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.Pool.Ping(ctx); err != nil {
		return err
	}
	if s.migrated.Load() {
		return nil
	}
	cur, latest, err := s.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	if cur < latest {
		return fmt.Errorf("%w: at %d, want %d", ErrMigrationsPending, cur, latest)
	}
	s.migrated.Store(true)
	return nil
}

// InfoHash is a BitTorrent v1 infohash (SHA-1 of the info dict).
type InfoHash [20]byte

// ParseInfoHash decodes a 40-character hex infohash (either case).
func ParseInfoHash(s string) (InfoHash, error) {
	var h InfoHash
	if len(s) != 40 {
		return h, fmt.Errorf("infohash %q: want 40 hex chars", s)
	}
	if _, err := hex.Decode(h[:], []byte(strings.ToLower(s))); err != nil {
		return h, fmt.Errorf("infohash %q: %w", s, err)
	}
	return h, nil
}

// String returns lowercase hex, the form Stremio and magnet links use.
func (h InfoHash) String() string { return hex.EncodeToString(h[:]) }

// infoHashFromBytes copies a bytea column into an InfoHash.
func infoHashFromBytes(b []byte) (InfoHash, error) {
	var h InfoHash
	if len(b) != len(h) {
		return h, fmt.Errorf("infohash column has %d bytes", len(b))
	}
	copy(h[:], b)
	return h, nil
}
