package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// File is one file inside a torrent.
type File struct {
	Idx  int
	Path string
	Size int64
}

// Torrent is a row of the torrents table plus, when known, its file list.
type Torrent struct {
	InfoHash  InfoHash
	Name      string
	Size      int64 // 0 = unknown
	Sources   []string
	Seeders   *int
	Leechers  *int
	SeedsAt   *time.Time
	FirstSeen time.Time
	Files     []File // nil when the file list is unknown
}

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("not found")

// UpsertTorrent inserts t or merges it into the existing row: sources are
// unioned, a missing size is filled in, and the file list is stored the first
// time one is supplied. It reports whether the torrent was new.
func (s *Store) UpsertTorrent(ctx context.Context, t Torrent) (created bool, err error) {
	if t.Name == "" {
		return false, fmt.Errorf("upsert torrent %s: empty name", t.InfoHash)
	}
	var size *int64
	if t.Size > 0 {
		size = &t.Size
	}
	sources := t.Sources
	if sources == nil {
		sources = []string{}
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// xmax = 0 only for a freshly inserted row.
		err := tx.QueryRow(ctx, `
			INSERT INTO torrents (infohash, name, size, sources)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (infohash) DO UPDATE SET
				size    = COALESCE(torrents.size, EXCLUDED.size),
				sources = ARRAY(SELECT DISTINCT unnest(torrents.sources || EXCLUDED.sources) ORDER BY 1)
			RETURNING (xmax = 0)`,
			t.InfoHash[:], t.Name, size, sources,
		).Scan(&created)
		if err != nil {
			return fmt.Errorf("insert torrent: %w", err)
		}
		if t.Files == nil {
			return nil
		}
		var known bool
		if err := tx.QueryRow(ctx, `SELECT files_known FROM torrents WHERE infohash = $1 FOR UPDATE`, t.InfoHash[:]).Scan(&known); err != nil {
			return fmt.Errorf("lock torrent: %w", err)
		}
		if known {
			return nil
		}
		rows := make([][]any, len(t.Files))
		for i, f := range t.Files {
			rows[i] = []any{t.InfoHash[:], f.Idx, f.Path, f.Size}
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"files"}, []string{"infohash", "idx", "path", "size"}, pgx.CopyFromRows(rows)); err != nil {
			return fmt.Errorf("insert files: %w", err)
		}
		_, err = tx.Exec(ctx, `
			UPDATE torrents SET files_known = true,
				size = COALESCE(size, (SELECT sum(size) FROM files WHERE infohash = $1))
			WHERE infohash = $1`, t.InfoHash[:])
		if err != nil {
			return fmt.Errorf("mark files known: %w", err)
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("upsert torrent %s: %w", t.InfoHash, err)
	}
	return created, nil
}

// GetTorrent loads a torrent and its file list (nil if unknown).
func (s *Store) GetTorrent(ctx context.Context, h InfoHash) (*Torrent, error) {
	t := &Torrent{InfoHash: h}
	var size *int64
	var known bool
	err := s.Pool.QueryRow(ctx, `
		SELECT name, size, sources, seeders, leechers, seeds_at, first_seen, files_known
		FROM torrents WHERE infohash = $1`, h[:],
	).Scan(&t.Name, &size, &t.Sources, &t.Seeders, &t.Leechers, &t.SeedsAt, &t.FirstSeen, &known)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("torrent %s: %w", h, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get torrent %s: %w", h, err)
	}
	if size != nil {
		t.Size = *size
	}
	if !known {
		return t, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT idx, path, size FROM files WHERE infohash = $1 ORDER BY idx`, h[:])
	if err != nil {
		return nil, fmt.Errorf("get files %s: %w", h, err)
	}
	t.Files, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (File, error) {
		var f File
		err := r.Scan(&f.Idx, &f.Path, &f.Size)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("get files %s: %w", h, err)
	}
	if t.Files == nil {
		t.Files = []File{}
	}
	return t, nil
}

// UpdateSeeds records a tracker scrape result.
func (s *Store) UpdateSeeds(ctx context.Context, h InfoHash, seeders, leechers int, at time.Time) error {
	_, err := s.Pool.Exec(ctx, `UPDATE torrents SET seeders = $2, leechers = $3, seeds_at = $4 WHERE infohash = $1`,
		h[:], seeders, leechers, at)
	if err != nil {
		return fmt.Errorf("update seeds %s: %w", h, err)
	}
	return nil
}

// Parsed is a row of the parsed table (output of the release-name parser).
type Parsed struct {
	Title         string
	Year          int // 0 = unknown
	Seasons       []int
	Episodes      []int
	Resolution    string
	Quality       string
	Codec         string
	HDR           []string
	Audio         []string
	Languages     []string
	Group         string
	ParserVersion int
	TitleNorm     string // match.Normalize(Title), for local title lookup
}

const saveParsedSQL = `
	INSERT INTO parsed (infohash, title, year, seasons, episodes, resolution, quality, codec,
	                    hdr, audio, languages, grp, parser_version, title_norm)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	ON CONFLICT (infohash) DO UPDATE SET
		title = EXCLUDED.title, year = EXCLUDED.year, seasons = EXCLUDED.seasons,
		episodes = EXCLUDED.episodes, resolution = EXCLUDED.resolution, quality = EXCLUDED.quality,
		codec = EXCLUDED.codec, hdr = EXCLUDED.hdr, audio = EXCLUDED.audio,
		languages = EXCLUDED.languages, grp = EXCLUDED.grp, parser_version = EXCLUDED.parser_version,
		title_norm = EXCLUDED.title_norm`

func saveParsedArgs(h InfoHash, p Parsed) []any {
	return []any{h[:], nullStr(p.Title), nullInt(p.Year), nonNil(p.Seasons), nonNil(p.Episodes),
		nullStr(p.Resolution), nullStr(p.Quality), nullStr(p.Codec),
		nonNil(p.HDR), nonNil(p.Audio), nonNil(p.Languages), nullStr(p.Group), p.ParserVersion, nullStr(p.TitleNorm)}
}

// SaveParsed stores (or replaces) the parse result for a torrent.
func (s *Store) SaveParsed(ctx context.Context, h InfoHash, p Parsed) error {
	if _, err := s.Pool.Exec(ctx, saveParsedSQL, saveParsedArgs(h, p)...); err != nil {
		return fmt.Errorf("save parsed %s: %w", h, err)
	}
	return nil
}

// SaveParsedBatch stores many parse results in one round trip.
func (s *Store) SaveParsedBatch(ctx context.Context, hs []InfoHash, ps []Parsed) error {
	var b pgx.Batch
	for i, h := range hs {
		b.Queue(saveParsedSQL, saveParsedArgs(h, ps[i])...)
	}
	if err := s.Pool.SendBatch(ctx, &b).Close(); err != nil {
		return fmt.Errorf("save %d parsed: %w", len(hs), err)
	}
	return nil
}

// GetParsed loads the stored parse result for a torrent.
func (s *Store) GetParsed(ctx context.Context, h InfoHash) (*Parsed, error) {
	var p Parsed
	var title, res, qual, codec, grp *string
	var year *int
	err := s.Pool.QueryRow(ctx, `
		SELECT title, year, seasons, episodes, resolution, quality, codec, hdr, audio, languages, grp, parser_version
		FROM parsed WHERE infohash = $1`, h[:],
	).Scan(&title, &year, &p.Seasons, &p.Episodes, &res, &qual, &codec, &p.HDR, &p.Audio, &p.Languages, &grp, &p.ParserVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("parsed %s: %w", h, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get parsed %s: %w", h, err)
	}
	p.Title, p.Resolution, p.Quality, p.Codec, p.Group = deref(title), deref(res), deref(qual), deref(codec), deref(grp)
	if year != nil {
		p.Year = *year
	}
	return &p, nil
}

// Match links a torrent (or one file in it) to a title, and for series to a
// season and episode. Season and Episode are nil for movies; Episode is nil
// for a whole-season match.
type Match struct {
	FileIdx        int // -1 = whole torrent
	IMDbID         string
	Season         *int
	Episode        *int
	Confidence     float32
	MatcherVersion int
}

// ReplaceMatches atomically swaps all matches of a torrent for ms.
func (s *Store) ReplaceMatches(ctx context.Context, h InfoHash, ms []Match) error {
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM matches WHERE infohash = $1`, h[:]); err != nil {
			return err
		}
		if len(ms) == 0 {
			return nil
		}
		rows := make([][]any, len(ms))
		for i, m := range ms {
			rows[i] = []any{h[:], m.FileIdx, m.IMDbID, m.Season, m.Episode, m.Confidence, m.MatcherVersion}
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"matches"},
			[]string{"infohash", "file_idx", "imdb_id", "season", "episode", "confidence", "matcher_version"},
			pgx.CopyFromRows(rows))
		return err
	})
	if err != nil {
		return fmt.Errorf("replace matches %s: %w", h, err)
	}
	return nil
}

// MatchedTorrent is one result of MatchesFor.
type MatchedTorrent struct {
	InfoHash   InfoHash
	FileIdx    int
	Confidence float32
}

// MatchesFor lists torrents matched to a movie (season and episode nil) or an
// episode, best confidence first.
func (s *Store) MatchesFor(ctx context.Context, imdbID string, season, episode *int, limit int) ([]MatchedTorrent, error) {
	cond, args := seasonEpisodeCond("", season, episode)
	rows, err := s.Pool.Query(ctx, `
		SELECT infohash, file_idx, confidence FROM matches
		WHERE imdb_id = $1 AND `+cond+`
		ORDER BY confidence DESC, infohash, file_idx LIMIT $`+strconv.Itoa(len(args)+2),
		append(append([]any{imdbID}, args...), limit)...)
	if err != nil {
		return nil, fmt.Errorf("matches for %s: %w", imdbID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (MatchedTorrent, error) {
		var m MatchedTorrent
		var raw []byte
		if err := r.Scan(&raw, &m.FileIdx, &m.Confidence); err != nil {
			return m, err
		}
		h, err := infoHashFromBytes(raw)
		m.InfoHash = h
		return m, err
	})
	if err != nil {
		return nil, fmt.Errorf("matches for %s: %w", imdbID, err)
	}
	return out, nil
}

func nullStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullInt(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
