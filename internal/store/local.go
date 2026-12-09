package store

import (
	"context"
	"fmt"
	"strconv"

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
	// The % operator filters with pg_trgm.similarity_threshold (default
	// 0.3); at minSim the index returns far fewer rows to recheck (3.6 s →
	// 1.1 s for "the shining" over 750k torrents). SET LOCAL needs a tx.
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("title candidates: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('pg_trgm.similarity_threshold', $1, true)`, strconv.FormatFloat(float64(minSim), 'f', 2, 32)); err != nil {
		return nil, fmt.Errorf("title candidates: %w", err)
	}
	rows, err := tx.Query(ctx, `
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

// GetTorrents loads torrents and their file lists in two queries (unknown
// hashes are absent).
func (s *Store) GetTorrents(ctx context.Context, hs []InfoHash) (map[InfoHash]*Torrent, error) {
	out := make(map[InfoHash]*Torrent, len(hs))
	if len(hs) == 0 {
		return out, nil
	}
	raw := make([][]byte, len(hs))
	for i := range hs {
		raw[i] = hs[i][:]
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT infohash, name, coalesce(size, 0), sources, files_known
		FROM torrents WHERE infohash = ANY($1)`, raw)
	if err != nil {
		return nil, fmt.Errorf("get torrents: %w", err)
	}
	var withFiles [][]byte
	for rows.Next() {
		var b []byte
		t := &Torrent{}
		var known bool
		if err := rows.Scan(&b, &t.Name, &t.Size, &t.Sources, &known); err != nil {
			rows.Close()
			return nil, err
		}
		h, err := infoHashFromBytes(b)
		if err != nil {
			continue
		}
		t.InfoHash = h
		out[h] = t
		if known {
			t.Files = []File{}
			withFiles = append(withFiles, b)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get torrents: %w", err)
	}
	if len(withFiles) == 0 {
		return out, nil
	}
	rows, err = s.Pool.Query(ctx, `SELECT infohash, idx, path, size FROM files WHERE infohash = ANY($1) ORDER BY infohash, idx`, withFiles)
	if err != nil {
		return nil, fmt.Errorf("get files: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		var f File
		if err := rows.Scan(&b, &f.Idx, &f.Path, &f.Size); err != nil {
			return nil, err
		}
		if h, err := infoHashFromBytes(b); err == nil && out[h] != nil {
			out[h].Files = append(out[h].Files, f)
		}
	}
	return out, rows.Err()
}
