package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SeedsDue returns matched torrents whose seeder counts need a refresh:
// first those of titles requested since requestedSince whose counts are
// older than hotBefore, then any matched torrent with counts older than
// coldBefore, oldest (never scraped) first.
func (s *Store) SeedsDue(ctx context.Context, requestedSince, hotBefore, coldBefore time.Time, limit int) ([]InfoHash, error) {
	rows, err := s.Pool.Query(ctx, `
		WITH requested AS (
			SELECT DISTINCT split_part(key, ':', 1) AS imdb_id FROM title_requests WHERE day >= $1::date
		), hot AS (
			SELECT DISTINCT t.infohash, t.seeds_at FROM requested r
			JOIN matches m ON m.imdb_id = r.imdb_id
			JOIN torrents t ON t.infohash = m.infohash
			WHERE t.seeds_at IS NULL OR t.seeds_at < $2
		), cold AS (
			SELECT t.infohash, t.seeds_at FROM torrents t
			WHERE (t.seeds_at IS NULL OR t.seeds_at < $3)
			  AND EXISTS (SELECT 1 FROM matches m WHERE m.infohash = t.infohash)
			ORDER BY t.seeds_at NULLS FIRST
			LIMIT $4
		)
		SELECT infohash FROM (
			SELECT infohash, 0 AS tier, seeds_at FROM hot
			UNION ALL
			SELECT infohash, 1, seeds_at FROM cold
		) x
		GROUP BY infohash
		ORDER BY min(tier), min(seeds_at) NULLS FIRST, infohash
		LIMIT $4`, requestedSince.UTC().Format(time.DateOnly), hotBefore, coldBefore, limit)
	if err != nil {
		return nil, fmt.Errorf("seeds due: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (InfoHash, error) {
		var raw []byte
		if err := r.Scan(&raw); err != nil {
			return InfoHash{}, err
		}
		return infoHashFromBytes(raw)
	})
	if err != nil {
		return nil, fmt.Errorf("seeds due: %w", err)
	}
	return out, nil
}

// SeedCount is a scrape result for one torrent.
type SeedCount struct {
	InfoHash          InfoHash
	Seeders, Leechers int
}

// UpdateSeedsBatch stores scrape results.
func (s *Store) UpdateSeedsBatch(ctx context.Context, counts []SeedCount, at time.Time) error {
	if len(counts) == 0 {
		return nil
	}
	hashes := make([][]byte, len(counts))
	seeds := make([]int32, len(counts))
	leech := make([]int32, len(counts))
	for i, c := range counts {
		hashes[i] = c.InfoHash[:]
		seeds[i] = int32(min(c.Seeders, 1<<30))
		leech[i] = int32(min(c.Leechers, 1<<30))
	}
	_, err := s.Pool.Exec(ctx, `
		UPDATE torrents t SET seeders = u.s, leechers = u.l, seeds_at = $4
		FROM unnest($1::bytea[], $2::int[], $3::int[]) AS u(h, s, l)
		WHERE t.infohash = u.h`, hashes, seeds, leech, at)
	if err != nil {
		return fmt.Errorf("update seeds: %w", err)
	}
	return nil
}
