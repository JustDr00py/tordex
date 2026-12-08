package meta

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// Hit is one title search result.
type Hit struct {
	IMDbID string `json:"id"`
	Kind   string `json:"k"`
	Name   string `json:"n"`
	Year   int    `json:"y,omitempty"`
}

// SearchTTL is how long title searches are cached. Bulk imports (DMM, DHT)
// match many torrents of the same title; the cache turns that into one
// upstream search per distinct title.
const SearchTTL = 7 * 24 * time.Hour

// Search finds titles by name in Cinemeta's catalog, most popular first.
// Results (including empty ones) are cached in the database by kind and
// normalized query.
func (s *Service) Search(ctx context.Context, query, kind string) ([]Hit, error) {
	query = strings.Join(strings.Fields(strings.ToLower(query)), " ")
	if query == "" {
		return nil, nil
	}
	if kind != KindMovie && kind != KindSeries {
		return nil, fmt.Errorf("search: kind must be movie or series, got %q", kind)
	}
	if s.Store != nil {
		var hits []Hit
		err := s.Store.GetTitleSearch(ctx, kind, query, time.Now().Add(-SearchTTL), &hits)
		if err == nil {
			return hits, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			s.Log.Warn("title search cache read failed", "err", err)
		}
	}
	hits, err := s.search(ctx, query, kind)
	if err != nil {
		return nil, err
	}
	if s.Store != nil {
		if hits == nil {
			hits = []Hit{}
		}
		if err := s.Store.PutTitleSearch(ctx, kind, query, hits, time.Now()); err != nil {
			s.Log.Warn("title search cache write failed", "err", err)
		}
	}
	return hits, nil
}

func (s *Service) search(ctx context.Context, query, kind string) ([]Hit, error) {
	var r struct {
		Metas []struct {
			ID          string `json:"id"`
			IMDbID      string `json:"imdb_id"`
			Type        string `json:"type"`
			Name        string `json:"name"`
			ReleaseInfo string `json:"releaseInfo"`
			Year        string `json:"year"`
		} `json:"metas"`
	}
	u := fmt.Sprintf("%s/catalog/%s/top/search=%s.json", s.CinemetaURL, kind, url.PathEscape(query))
	if err := s.getJSON(ctx, u, &r); err != nil {
		if err == ErrNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("cinemeta search %q: %w", query, err)
	}
	var out []Hit
	for _, m := range r.Metas {
		id := firstNonEmpty(m.IMDbID, m.ID)
		if !strings.HasPrefix(id, "tt") || m.Name == "" {
			continue
		}
		y, _ := parseYears(firstNonEmpty(m.Year, m.ReleaseInfo))
		out = append(out, Hit{IMDbID: id, Kind: kind, Name: m.Name, Year: y})
	}
	return out, nil
}
