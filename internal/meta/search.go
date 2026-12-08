package meta

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// Hit is one title search result.
type Hit struct {
	IMDbID string
	Kind   string
	Name   string
	Year   int
}

// Search finds titles by name in Cinemeta's catalog, most popular first.
// Results are not cached; callers that search at volume (the DHT crawler)
// should cache by normalized name.
func (s *Service) Search(ctx context.Context, query, kind string) ([]Hit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if kind != KindMovie && kind != KindSeries {
		return nil, fmt.Errorf("search: kind must be movie or series, got %q", kind)
	}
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
