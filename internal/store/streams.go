package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Candidate is one matched torrent/file for a title, with everything the
// stream builder needs. File fields are empty when the match is for the
// whole torrent (FileIdx -1) or the file list is unknown.
type Candidate struct {
	InfoHash   InfoHash
	FileIdx    int
	Confidence float32
	Name       string // torrent name
	Size       int64  // torrent size, 0 = unknown
	Seeders    *int
	Sources    []string
	FilePath   string
	FileSize   int64
	Parsed     Parsed // zero value when not parsed yet
}

// StreamCandidates lists matches for a movie (season and episode nil) or an
// episode, best confidence first. Whole-season rows (episode NULL) are not
// returned: they can't be played without knowing the file.
func (s *Store) StreamCandidates(ctx context.Context, imdbID string, season, episode *int, limit int) ([]Candidate, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT m.infohash, m.file_idx, m.confidence, t.name, coalesce(t.size, 0), t.seeders, t.sources,
		       coalesce(f.path, ''), coalesce(f.size, 0),
		       coalesce(p.title, ''), coalesce(p.year, 0), coalesce(p.resolution, ''), coalesce(p.quality, ''),
		       coalesce(p.codec, ''), coalesce(p.hdr, '{}'), coalesce(p.audio, '{}'), coalesce(p.languages, '{}'),
		       coalesce(p.grp, '')
		FROM matches m
		JOIN torrents t ON t.infohash = m.infohash
		LEFT JOIN files f ON f.infohash = m.infohash AND f.idx = m.file_idx
		LEFT JOIN parsed p ON p.infohash = m.infohash
		WHERE m.imdb_id = $1 AND m.season IS NOT DISTINCT FROM $2 AND m.episode IS NOT DISTINCT FROM $3
		ORDER BY m.confidence DESC, m.infohash, m.file_idx
		LIMIT $4`, imdbID, season, episode, limit)
	if err != nil {
		return nil, fmt.Errorf("stream candidates %s: %w", imdbID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Candidate, error) {
		var c Candidate
		var raw []byte
		p := &c.Parsed
		err := r.Scan(&raw, &c.FileIdx, &c.Confidence, &c.Name, &c.Size, &c.Seeders, &c.Sources,
			&c.FilePath, &c.FileSize, &p.Title, &p.Year, &p.Resolution, &p.Quality, &p.Codec,
			&p.HDR, &p.Audio, &p.Languages, &p.Group)
		if err != nil {
			return c, err
		}
		c.InfoHash, err = infoHashFromBytes(raw)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("stream candidates %s: %w", imdbID, err)
	}
	return out, nil
}
