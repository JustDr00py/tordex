package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DMMListsSeen returns imported hashlist pages and their blob sha.
func (s *Store) DMMListsSeen(ctx context.Context) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT name, sha FROM dmm_lists`)
	if err != nil {
		return nil, fmt.Errorf("dmm lists: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, sha string
		if err := rows.Scan(&n, &sha); err != nil {
			return nil, fmt.Errorf("dmm lists: %w", err)
		}
		out[n] = sha
	}
	return out, rows.Err()
}

// MarkDMMList records an imported page (torrents = -1: undecodable).
func (s *Store) MarkDMMList(ctx context.Context, name, sha string, torrents int, at time.Time) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO dmm_lists (name, sha, torrents, imported_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (name) DO UPDATE SET sha = $2, torrents = $3, imported_at = $4`, name, sha, torrents, at)
	if err != nil {
		return fmt.Errorf("mark dmm list %s: %w", name, err)
	}
	return nil
}

// UpsertTorrentsBatch inserts torrents (no file lists) in one statement,
// merging source into existing rows and filling missing sizes. Duplicate
// infohashes in ts are merged (first name wins). It returns how many rows
// were new.
func (s *Store) UpsertTorrentsBatch(ctx context.Context, ts []Torrent, source string) (created int, err error) {
	seen := make(map[InfoHash]bool, len(ts))
	hashes := make([][]byte, 0, len(ts))
	names := make([]string, 0, len(ts))
	sizes := make([]*int64, 0, len(ts))
	for _, t := range ts {
		if seen[t.InfoHash] || t.Name == "" {
			continue
		}
		seen[t.InfoHash] = true
		hashes = append(hashes, t.InfoHash[:])
		names = append(names, t.Name)
		var size *int64
		if t.Size > 0 {
			size = &t.Size
		}
		sizes = append(sizes, size)
	}
	if len(hashes) == 0 {
		return 0, nil
	}
	err = s.Pool.QueryRow(ctx, `
		WITH up AS (
			INSERT INTO torrents (infohash, name, size, sources)
			SELECT h, n, sz, ARRAY[$4::text] FROM unnest($1::bytea[], $2::text[], $3::bigint[]) AS u(h, n, sz)
			ON CONFLICT (infohash) DO UPDATE SET
				size    = COALESCE(torrents.size, EXCLUDED.size),
				sources = CASE WHEN $4 = ANY(torrents.sources) THEN torrents.sources
				               ELSE ARRAY(SELECT DISTINCT unnest(torrents.sources || EXCLUDED.sources) ORDER BY 1) END
			RETURNING (xmax = 0) AS created
		)
		SELECT count(*) FILTER (WHERE created) FROM up`, hashes, names, sizes, source).Scan(&created)
	if err != nil {
		return 0, fmt.Errorf("upsert %d torrents: %w", len(hashes), err)
	}
	return created, nil
}

// GetTitleSearch returns cached search hits (as stored JSON) fetched after
// notBefore, or ErrNotFound.
func (s *Store) GetTitleSearch(ctx context.Context, kind, query string, notBefore time.Time, v any) error {
	var raw []byte
	err := s.Pool.QueryRow(ctx, `SELECT hits FROM title_searches WHERE kind = $1 AND query = $2 AND fetched_at >= $3`,
		kind, query, notBefore).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("get title search: %w", err)
	}
	return json.Unmarshal(raw, v)
}

// PutTitleSearch caches search hits.
func (s *Store) PutTitleSearch(ctx context.Context, kind, query string, hits any, at time.Time) error {
	raw, err := json.Marshal(hits)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `
		INSERT INTO title_searches (kind, query, hits, fetched_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (kind, query) DO UPDATE SET hits = $3, fetched_at = $4`, kind, query, raw, at)
	if err != nil {
		return fmt.Errorf("put title search: %w", err)
	}
	return nil
}
