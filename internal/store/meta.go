package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// MetaTitle is a cached row of meta_titles. Episodes is opaque JSON owned by
// internal/meta.
type MetaTitle struct {
	IMDbID    string
	Kind      string // movie | series
	Title     string
	Aliases   []string
	Year      int
	KitsuID   *int
	TMDBID    *int
	Episodes  json.RawMessage
	FetchedAt time.Time
}

// GetMetaTitle loads a cached title or returns ErrNotFound.
func (s *Store) GetMetaTitle(ctx context.Context, imdbID string) (*MetaTitle, error) {
	m := MetaTitle{IMDbID: imdbID}
	var year *int
	err := s.Pool.QueryRow(ctx, `
		SELECT kind, title, aliases, year, kitsu_id, tmdb_id, episodes, fetched_at
		FROM meta_titles WHERE imdb_id = $1`, imdbID,
	).Scan(&m.Kind, &m.Title, &m.Aliases, &year, &m.KitsuID, &m.TMDBID, &m.Episodes, &m.FetchedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("meta %s: %w", imdbID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get meta %s: %w", imdbID, err)
	}
	if year != nil {
		m.Year = *year
	}
	return &m, nil
}

// PutMetaTitle inserts or replaces a cached title. A kitsu_id already stored
// is kept when m.KitsuID is nil (Cinemeta doesn't know Kitsu ids).
func (s *Store) PutMetaTitle(ctx context.Context, m MetaTitle) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO meta_titles (imdb_id, kind, title, aliases, year, kitsu_id, tmdb_id, episodes, fetched_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (imdb_id) DO UPDATE SET
			kind = EXCLUDED.kind, title = EXCLUDED.title, aliases = EXCLUDED.aliases, year = EXCLUDED.year,
			kitsu_id = COALESCE(EXCLUDED.kitsu_id, meta_titles.kitsu_id),
			tmdb_id = COALESCE(EXCLUDED.tmdb_id, meta_titles.tmdb_id),
			episodes = EXCLUDED.episodes, fetched_at = EXCLUDED.fetched_at`,
		m.IMDbID, m.Kind, m.Title, nonNil(m.Aliases), nullInt(m.Year), m.KitsuID, m.TMDBID, nullJSON(m.Episodes), m.FetchedAt)
	if err != nil {
		return fmt.Errorf("put meta %s: %w", m.IMDbID, err)
	}
	return nil
}

// KitsuTitle is a cached row of kitsu_titles.
type KitsuTitle struct {
	KitsuID   int
	IMDbID    string // "" = no mapping
	Title     string
	Aliases   []string
	Year      int
	Episodes  json.RawMessage
	FetchedAt time.Time
}

// GetKitsuTitle loads a cached Kitsu title or returns ErrNotFound.
func (s *Store) GetKitsuTitle(ctx context.Context, kitsuID int) (*KitsuTitle, error) {
	k := KitsuTitle{KitsuID: kitsuID}
	var imdb *string
	var year *int
	err := s.Pool.QueryRow(ctx, `
		SELECT imdb_id, title, aliases, year, episodes, fetched_at FROM kitsu_titles WHERE kitsu_id = $1`, kitsuID,
	).Scan(&imdb, &k.Title, &k.Aliases, &year, &k.Episodes, &k.FetchedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("kitsu %d: %w", kitsuID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get kitsu %d: %w", kitsuID, err)
	}
	k.IMDbID = deref(imdb)
	if year != nil {
		k.Year = *year
	}
	return &k, nil
}

// PutKitsuTitle inserts or replaces a cached Kitsu title.
func (s *Store) PutKitsuTitle(ctx context.Context, k KitsuTitle) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO kitsu_titles (kitsu_id, imdb_id, title, aliases, year, episodes, fetched_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (kitsu_id) DO UPDATE SET
			imdb_id = EXCLUDED.imdb_id, title = EXCLUDED.title, aliases = EXCLUDED.aliases,
			year = EXCLUDED.year, episodes = EXCLUDED.episodes, fetched_at = EXCLUDED.fetched_at`,
		k.KitsuID, nullStr(k.IMDbID), k.Title, nonNil(k.Aliases), nullInt(k.Year), nullJSON(k.Episodes), k.FetchedAt)
	if err != nil {
		return fmt.Errorf("put kitsu %d: %w", k.KitsuID, err)
	}
	return nil
}

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return []byte(b)
}
