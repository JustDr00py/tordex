package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AddRequests adds per-title request counts for day (UTC date).
func (s *Store) AddRequests(ctx context.Context, day time.Time, counts map[string]int) error {
	if len(counts) == 0 {
		return nil
	}
	keys := make([]string, 0, len(counts))
	ns := make([]int32, 0, len(counts))
	for k, n := range counts {
		keys = append(keys, k)
		ns = append(ns, int32(min(n, 1<<30)))
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO title_requests (key, day, count)
		SELECT k, $2::date, n FROM unnest($1::text[], $3::int[]) AS u(k, n)
		ON CONFLICT (key, day) DO UPDATE SET count = title_requests.count + EXCLUDED.count`,
		keys, day.UTC().Format(time.DateOnly), ns)
	if err != nil {
		return fmt.Errorf("add requests: %w", err)
	}
	return nil
}

// PopularStale returns, of the top most-requested titles since `since`,
// those never searched or last searched before staleBefore, most requested
// first.
func (s *Store) PopularStale(ctx context.Context, since, staleBefore time.Time, top int) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `
		WITH popular AS (
			SELECT key, sum(count) AS n FROM title_requests
			WHERE day >= $1::date
			GROUP BY key ORDER BY n DESC, key LIMIT $3
		)
		SELECT p.key FROM popular p LEFT JOIN searches s ON s.key = p.key
		WHERE s.searched_at IS NULL OR s.searched_at < $2
		ORDER BY p.n DESC, p.key`, since.UTC().Format(time.DateOnly), staleBefore, top)
	if err != nil {
		return nil, fmt.Errorf("popular titles: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("popular titles: %w", err)
	}
	return keys, nil
}

// PruneRequests deletes request counts older than before.
func (s *Store) PruneRequests(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM title_requests WHERE day < $1::date`, before.UTC().Format(time.DateOnly))
	if err != nil {
		return 0, fmt.Errorf("prune requests: %w", err)
	}
	return tag.RowsAffected(), nil
}
