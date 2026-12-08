package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MarkMatched records that matcher version v has processed the torrent.
func (s *Store) MarkMatched(ctx context.Context, h InfoHash, v int) error {
	if _, err := s.Pool.Exec(ctx, `UPDATE parsed SET matcher_version = $2 WHERE infohash = $1`, h[:], v); err != nil {
		return fmt.Errorf("mark matched %s: %w", h, err)
	}
	return nil
}

// Stale is a torrent that needs parsing or matching again.
type Stale struct {
	InfoHash InfoHash
	Hint     string // IMDb id of its best current match, or ""
}

// StaleTorrents pages through torrents whose parse or match is missing or
// older than the given versions (all torrents when all is set), in infohash
// order after the cursor. Pass the last returned InfoHash as the next after.
func (s *Store) StaleTorrents(ctx context.Context, after InfoHash, parserV, matcherV int, all bool, limit int) ([]Stale, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT t.infohash,
		       (SELECT m.imdb_id FROM matches m WHERE m.infohash = t.infohash
		        ORDER BY m.confidence DESC, m.imdb_id LIMIT 1)
		FROM torrents t
		LEFT JOIN parsed p ON p.infohash = t.infohash
		WHERE t.infohash > $1
		  AND ($4 OR p.infohash IS NULL OR p.parser_version < $2 OR p.matcher_version < $3)
		ORDER BY t.infohash
		LIMIT $5`, after[:], parserV, matcherV, all, limit)
	if err != nil {
		return nil, fmt.Errorf("stale torrents: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Stale, error) {
		var raw []byte
		var hint *string
		if err := r.Scan(&raw, &hint); err != nil {
			return Stale{}, err
		}
		h, err := infoHashFromBytes(raw)
		return Stale{InfoHash: h, Hint: deref(hint)}, err
	})
	if err != nil {
		return nil, fmt.Errorf("stale torrents: %w", err)
	}
	return out, nil
}
