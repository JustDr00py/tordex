package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Search records when a title was last searched upstream.
type Search struct {
	SearchedAt time.Time
	Results    int
}

// GetSearch returns the last search for key, or ErrNotFound.
func (s *Store) GetSearch(ctx context.Context, key string) (Search, error) {
	var r Search
	err := s.Pool.QueryRow(ctx, `SELECT searched_at, results FROM searches WHERE key = $1`, key).Scan(&r.SearchedAt, &r.Results)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, fmt.Errorf("search %s: %w", key, ErrNotFound)
	}
	if err != nil {
		return r, fmt.Errorf("get search %s: %w", key, err)
	}
	return r, nil
}

// PutSearch records a finished search.
func (s *Store) PutSearch(ctx context.Context, key string, at time.Time, results int) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO searches (key, searched_at, results) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET searched_at = EXCLUDED.searched_at, results = EXCLUDED.results`, key, at, results)
	if err != nil {
		return fmt.Errorf("put search %s: %w", key, err)
	}
	return nil
}

// RecordSource updates a source's health in source_state.
func (s *Store) RecordSource(ctx context.Context, source string, ok bool, at time.Time) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO source_state (source, healthy, last_ok, fail_count)
		VALUES ($1, $2, CASE WHEN $2 THEN $3::timestamptz END, CASE WHEN $2 THEN 0 ELSE 1 END)
		ON CONFLICT (source) DO UPDATE SET
			healthy = $2,
			last_ok = CASE WHEN $2 THEN $3::timestamptz ELSE source_state.last_ok END,
			fail_count = CASE WHEN $2 THEN 0 ELSE source_state.fail_count + 1 END`, source, ok, at)
	if err != nil {
		return fmt.Errorf("record source %s: %w", source, err)
	}
	return nil
}
