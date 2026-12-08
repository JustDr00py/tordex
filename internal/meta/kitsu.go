package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tordex/tordex/internal/store"
)

// KitsuEpisode maps a Kitsu (absolute) episode number to IMDb numbering.
type KitsuEpisode struct {
	Episode     int `json:"ep"`
	IMDbSeason  int `json:"season,omitempty"`
	IMDbEpisode int `json:"episode,omitempty"`
}

// KitsuTitle is an anime from Kitsu, with its IMDb mapping when one exists.
// Stremio sends kitsu:ID[:EP] ids for anime from Kitsu-based catalogs.
type KitsuTitle struct {
	KitsuID  int
	IMDbID   string // "" when Kitsu has no IMDb mapping
	Name     string
	Aliases  []string
	Year     int
	Episodes []KitsuEpisode
	Stale    bool
}

// ToIMDb maps an absolute Kitsu episode to IMDb season/episode.
func (k *KitsuTitle) ToIMDb(ep int) (season, episode int, ok bool) {
	for _, e := range k.Episodes {
		if e.Episode == ep && e.IMDbEpisode > 0 {
			return e.IMDbSeason, e.IMDbEpisode, true
		}
	}
	return 0, 0, false
}

// Kitsu returns a Kitsu title, cached like Get. It uses the anime-kitsu
// Stremio addon, which carries Kitsu → IMDb episode mappings.
func (s *Service) Kitsu(ctx context.Context, kitsuID int) (*KitsuTitle, error) {
	cached, err := s.Store.GetKitsuTitle(ctx, kitsuID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if cached != nil && s.now().Sub(cached.FetchedAt) < s.TTL {
		return KitsuFromRow(cached)
	}
	k, err := s.fetchKitsu(ctx, kitsuID)
	if err != nil {
		if cached != nil && !errors.Is(err, ErrNotFound) {
			s.Log.Warn("kitsu refresh failed; using stale cache", "kitsu", kitsuID, "err", err)
			out, cerr := KitsuFromRow(cached)
			if cerr == nil {
				out.Stale = true
			}
			return out, cerr
		}
		return nil, err
	}
	eps, _ := json.Marshal(k.Episodes)
	row := store.KitsuTitle{KitsuID: k.KitsuID, IMDbID: k.IMDbID, Title: k.Name, Aliases: k.Aliases,
		Year: k.Year, Episodes: eps, FetchedAt: s.now()}
	if err := s.Store.PutKitsuTitle(ctx, row); err != nil {
		return nil, err
	}
	return k, nil
}

type kitsuResp struct {
	Meta *struct {
		Name        string   `json:"name"`
		Aliases     []string `json:"aliases"`
		Year        string   `json:"year"`
		ReleaseInfo string   `json:"releaseInfo"`
		IMDbID      string   `json:"imdb_id"`
		Videos      []struct {
			Episode         int `json:"episode"`
			AbsoluteEpisode int `json:"absoluteEpisode"`
			IMDbSeason      int `json:"imdbSeason"`
			IMDbEpisode     int `json:"imdbEpisode"`
		} `json:"videos"`
	} `json:"meta"`
}

func (s *Service) fetchKitsu(ctx context.Context, kitsuID int) (*KitsuTitle, error) {
	var r kitsuResp
	if err := s.getJSON(ctx, fmt.Sprintf("%s/meta/series/kitsu:%d.json", s.KitsuURL, kitsuID), &r); err != nil {
		return nil, fmt.Errorf("kitsu %d: %w", kitsuID, err)
	}
	m := r.Meta
	if m == nil || m.Name == "" {
		return nil, fmt.Errorf("kitsu %d: %w", kitsuID, ErrNotFound)
	}
	k := &KitsuTitle{KitsuID: kitsuID, Name: strings.TrimSpace(m.Name)}
	if strings.HasPrefix(m.IMDbID, "tt") {
		k.IMDbID = m.IMDbID
	}
	k.Year, _ = parseYears(firstNonEmpty(m.Year, m.ReleaseInfo))
	for _, a := range m.Aliases {
		k.Aliases = addAlias(k.Aliases, k.Name, a)
	}
	for _, v := range m.Videos {
		ep := v.Episode
		if v.AbsoluteEpisode > 0 {
			ep = v.AbsoluteEpisode
		}
		if ep == 0 {
			continue
		}
		k.Episodes = append(k.Episodes, KitsuEpisode{Episode: ep, IMDbSeason: v.IMDbSeason, IMDbEpisode: v.IMDbEpisode})
	}
	return k, nil
}

// KitsuFromRow decodes a cached kitsu_titles row (for readers that must not
// call upstream, like the addon request path).
func KitsuFromRow(r *store.KitsuTitle) (*KitsuTitle, error) {
	k := &KitsuTitle{KitsuID: r.KitsuID, IMDbID: r.IMDbID, Name: r.Title, Aliases: r.Aliases, Year: r.Year}
	if len(r.Episodes) > 0 {
		if err := json.Unmarshal(r.Episodes, &k.Episodes); err != nil {
			return nil, fmt.Errorf("kitsu %d: cached episodes: %w", r.KitsuID, err)
		}
	}
	return k, nil
}
