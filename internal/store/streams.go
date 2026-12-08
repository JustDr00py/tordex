package store

import (
	"context"
	"fmt"
	"strconv"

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
	cond, args := seasonEpisodeCond("", season, episode)
	limitArg := len(args) + 2
	// Pick the top matches from the matches table alone, then join only
	// those. Joining first lets the planner hash-join every torrent for a
	// popular title (2000 matches: 21 ms instead of ~2 ms).
	rows, err := s.Pool.Query(ctx, `
		WITH top AS (
			SELECT infohash, file_idx, confidence FROM matches
			WHERE imdb_id = $1 AND `+cond+`
			ORDER BY confidence DESC, infohash, file_idx
			LIMIT $`+strconv.Itoa(limitArg)+`
		)
		SELECT m.infohash, m.file_idx, m.confidence, t.name, coalesce(t.size, 0), t.seeders, t.sources,
		       coalesce(f.path, ''), coalesce(f.size, 0),
		       coalesce(p.title, ''), coalesce(p.year, 0), coalesce(p.resolution, ''), coalesce(p.quality, ''),
		       coalesce(p.codec, ''), coalesce(p.hdr, '{}'), coalesce(p.audio, '{}'), coalesce(p.languages, '{}'),
		       coalesce(p.grp, '')
		FROM top m
		JOIN torrents t ON t.infohash = m.infohash
		LEFT JOIN files f ON f.infohash = m.infohash AND f.idx = m.file_idx
		LEFT JOIN parsed p ON p.infohash = m.infohash
		ORDER BY m.confidence DESC, m.infohash, m.file_idx`,
		append(append([]any{imdbID}, args...), limit)...)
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

// seasonEpisodeCond returns a season/episode condition the ordered matches
// index can use, plus its arguments starting at $2. "IS NOT DISTINCT FROM"
// and an OR of both forms are not usable in index order: Postgres then reads
// every match of the title and sorts before LIMIT, which costs 13 ms instead
// of under 2 ms for a title with 2000 matches.
func seasonEpisodeCond(alias string, season, episode *int) (string, []any) {
	if season == nil && episode == nil {
		return alias + "season IS NULL AND " + alias + "episode IS NULL", nil
	}
	if episode == nil {
		return alias + "season = $2 AND " + alias + "episode IS NULL", []any{season}
	}
	return alias + "season = $2 AND " + alias + "episode = $3", []any{season, episode}
}
