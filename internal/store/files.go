package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// FileFetchMaxAttempts is how often a file-list fetch is tried before the
// torrent is given up on (dead swarms never answer).
const FileFetchMaxAttempts = 5

// NeedFiles is a torrent whose file list should be fetched.
type NeedFiles struct {
	InfoHash InfoHash
	Hint     string // IMDb id of its best pack match
}

// TorrentsNeedingFiles returns season packs (matched to a season but no
// episode) without a file list that are due for a fetch attempt. Packs of
// seasons requested in the last 7 days come first, then by seeders.
func (s *Store) TorrentsNeedingFiles(ctx context.Context, now time.Time, limit int) ([]NeedFiles, error) {
	rows, err := s.Pool.Query(ctx, `
		WITH packs AS (
			SELECT DISTINCT ON (infohash) infohash, imdb_id, season
			FROM matches WHERE season IS NOT NULL AND episode IS NULL
			ORDER BY infohash, confidence DESC
		), requested AS (
			SELECT key, sum(count) AS n FROM title_requests
			WHERE day >= ($1::timestamptz - interval '7 days')::date GROUP BY key
		)
		SELECT p.infohash, p.imdb_id
		FROM packs p
		JOIN torrents t ON t.infohash = p.infohash AND NOT t.files_known
		LEFT JOIN file_fetches ff ON ff.infohash = p.infohash
		LEFT JOIN requested r ON r.key = p.imdb_id || ':' || p.season
		WHERE ff.infohash IS NULL OR (ff.next_try <= $1 AND ff.attempts < $2)
		ORDER BY coalesce(r.n, 0) DESC, coalesce(t.seeders, 0) DESC, p.infohash
		LIMIT $3`, now, FileFetchMaxAttempts, limit)
	if err != nil {
		return nil, fmt.Errorf("torrents needing files: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (NeedFiles, error) {
		var raw []byte
		var n NeedFiles
		if err := r.Scan(&raw, &n.Hint); err != nil {
			return n, err
		}
		n.InfoHash, err = infoHashFromBytes(raw)
		return n, err
	})
	if err != nil {
		return nil, fmt.Errorf("torrents needing files: %w", err)
	}
	return out, nil
}

// FileFetchFailed records a failed attempt; the next one waits
// 6 h × 2^(attempts-1).
func (s *Store) FileFetchFailed(ctx context.Context, h InfoHash, now time.Time, reason string) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO file_fetches (infohash, attempts, next_try, last_error) VALUES ($1, 1, $2::timestamptz + interval '6 hours', $3)
		ON CONFLICT (infohash) DO UPDATE SET
			attempts   = file_fetches.attempts + 1,
			next_try   = $2::timestamptz + interval '6 hours' * power(2, file_fetches.attempts),
			last_error = $3`, h[:], now, reason)
	if err != nil {
		return fmt.Errorf("file fetch failed %s: %w", h, err)
	}
	return nil
}

// SetFiles stores a fetched file list (no-op if one is already known).
func (s *Store) SetFiles(ctx context.Context, h InfoHash, files []File) error {
	t, err := s.GetTorrent(ctx, h)
	if err != nil {
		return err
	}
	if _, err := s.UpsertTorrent(ctx, Torrent{InfoHash: h, Name: t.Name, Files: files}); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, `DELETE FROM file_fetches WHERE infohash = $1`, h[:]); err != nil {
		return fmt.Errorf("clear file fetch %s: %w", h, err)
	}
	return nil
}
