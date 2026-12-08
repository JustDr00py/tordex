package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Unparsed is a torrent that has no parse (or one without title_norm).
type Unparsed struct {
	InfoHash InfoHash
	Name     string
}

// UnparsedTorrents pages through torrents needing a (local, offline) parse,
// in infohash order after the cursor.
func (s *Store) UnparsedTorrents(ctx context.Context, after InfoHash, limit int) ([]Unparsed, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT t.infohash, t.name FROM torrents t
		LEFT JOIN parsed p ON p.infohash = t.infohash
		WHERE t.infohash > $1 AND (p.infohash IS NULL OR p.title_norm IS NULL)
		ORDER BY t.infohash LIMIT $2`, after[:], limit)
	if err != nil {
		return nil, fmt.Errorf("unparsed torrents: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Unparsed, error) {
		var raw []byte
		var u Unparsed
		if err := r.Scan(&raw, &u.Name); err != nil {
			return u, err
		}
		u.InfoHash, err = infoHashFromBytes(raw)
		return u, err
	})
	if err != nil {
		return nil, fmt.Errorf("unparsed torrents: %w", err)
	}
	return out, nil
}

// TitleCandidates returns torrents not yet matched by matcher version v
// whose normalized parsed title equals or resembles (trigram similarity
// ≥ minSim) any of names (already normalized).
func (s *Store) TitleCandidates(ctx context.Context, names []string, v int, minSim float32, limit int) ([]InfoHash, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT DISTINCT p.infohash FROM unnest($1::text[]) AS n(name)
		JOIN LATERAL (
			SELECT infohash, matcher_version FROM parsed WHERE title_norm = n.name
			UNION ALL
			SELECT infohash, matcher_version FROM parsed
			WHERE title_norm % n.name AND similarity(title_norm, n.name) >= $3
		) p ON true
		WHERE p.matcher_version < $2
		LIMIT $4`, names, v, minSim, limit)
	if err != nil {
		return nil, fmt.Errorf("title candidates: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (InfoHash, error) {
		var raw []byte
		if err := r.Scan(&raw); err != nil {
			return InfoHash{}, err
		}
		return infoHashFromBytes(raw)
	})
	if err != nil {
		return nil, fmt.Errorf("title candidates: %w", err)
	}
	return out, nil
}

// KnownInfoHashes returns which of hs are already stored.
func (s *Store) KnownInfoHashes(ctx context.Context, hs [][20]byte) (map[[20]byte]bool, error) {
	raw := make([][]byte, len(hs))
	for i := range hs {
		raw[i] = hs[i][:]
	}
	rows, err := s.Pool.Query(ctx, `SELECT infohash FROM torrents WHERE infohash = ANY($1)`, raw)
	if err != nil {
		return nil, fmt.Errorf("known infohashes: %w", err)
	}
	defer rows.Close()
	out := map[[20]byte]bool{}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		if h, err := infoHashFromBytes(b); err == nil {
			out[h] = true
		}
	}
	return out, rows.Err()
}
