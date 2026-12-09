package store

import (
	"context"
	"fmt"
	"time"
)

// debrid_cache TTLs (TDD §8): an answer older than this is treated as unknown.
const (
	DebridHitTTL  = 24 * time.Hour
	DebridMissTTL = 6 * time.Hour
)

// DebridCacheStates returns the fresh cached/not-cached answers stored for
// provider; hashes with no fresh answer are absent (unknown).
func (s *Store) DebridCacheStates(ctx context.Context, provider string, hs []InfoHash, now time.Time) (map[InfoHash]bool, error) {
	out := map[InfoHash]bool{}
	if len(hs) == 0 {
		return out, nil
	}
	raw := make([][]byte, len(hs))
	for i := range hs {
		raw[i] = hs[i][:]
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT infohash, cached FROM debrid_cache
		WHERE provider = $1 AND infohash = ANY($2)
		  AND checked_at > CASE WHEN cached THEN $3::timestamptz ELSE $4::timestamptz END`,
		provider, raw, now.Add(-DebridHitTTL), now.Add(-DebridMissTTL))
	if err != nil {
		return nil, fmt.Errorf("debrid cache states: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		var cached bool
		if err := rows.Scan(&b, &cached); err != nil {
			return nil, err
		}
		if h, err := infoHashFromBytes(b); err == nil {
			out[h] = cached
		}
	}
	return out, rows.Err()
}

// PutDebridCache stores definite answers (unknowns must not be passed).
func (s *Store) PutDebridCache(ctx context.Context, provider string, states map[InfoHash]bool, at time.Time) error {
	if len(states) == 0 {
		return nil
	}
	raw := make([][]byte, 0, len(states))
	cached := make([]bool, 0, len(states))
	for h, c := range states {
		raw = append(raw, h[:])
		cached = append(cached, c)
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO debrid_cache (provider, infohash, cached, checked_at)
		SELECT $1, h, c, $4 FROM unnest($2::bytea[], $3::boolean[]) AS t(h, c)
		ON CONFLICT (provider, infohash) DO UPDATE SET cached = EXCLUDED.cached, checked_at = EXCLUDED.checked_at`,
		provider, raw, cached, at)
	if err != nil {
		return fmt.Errorf("put debrid cache: %w", err)
	}
	return nil
}

// PruneDebridCache deletes answers past both TTLs.
func (s *Store) PruneDebridCache(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM debrid_cache WHERE checked_at < $1`, now.Add(-DebridHitTTL))
	if err != nil {
		return 0, fmt.Errorf("prune debrid cache: %w", err)
	}
	return tag.RowsAffected(), nil
}
