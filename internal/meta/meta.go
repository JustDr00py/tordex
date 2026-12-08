// Package meta looks up title metadata (name, aliases, year, episode list)
// from Cinemeta, optionally TMDB (aliases), and Kitsu (anime → IMDb episode
// mapping), and caches it in Postgres.
//
// Lookups call upstream services, so they belong in background workers (the
// matcher, ingest), never in the Stremio request path.
package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// Kinds of title.
const (
	KindMovie  = "movie"
	KindSeries = "series"
)

// DefaultTTL is how long cached metadata is used before refreshing (TDD §4).
const DefaultTTL = 7 * 24 * time.Hour

// ErrNotFound means no upstream source knows the id.
var ErrNotFound = errors.New("title not found")

// Episode is one episode of a series. Released is zero when unknown.
type Episode struct {
	Season   int       `json:"s"`
	Episode  int       `json:"e"`
	Released time.Time `json:"r,omitzero"`
}

// Title is the metadata the matcher needs.
type Title struct {
	IMDbID   string
	Kind     string
	Name     string
	Aliases  []string // other known titles (original-language, regional); excludes Name
	Year     int
	EndYear  int // series only; 0 = unknown or still running
	KitsuID  int
	TMDBID   int
	Episodes []Episode // series only, sorted by season then episode
	Stale    bool      // served from cache after a failed refresh
}

// Names returns Name followed by Aliases.
func (t *Title) Names() []string { return append([]string{t.Name}, t.Aliases...) }

// Seasons returns the distinct season numbers, ascending.
func (t *Title) Seasons() []int {
	var out []int
	for _, e := range t.Episodes {
		if len(out) == 0 || out[len(out)-1] != e.Season {
			out = append(out, e.Season)
		}
	}
	return out
}

// EpisodeOn returns the episodes released on the given date (UTC day),
// used for daily shows named by air date.
func (t *Title) EpisodeOn(day time.Time) []Episode {
	var out []Episode
	y, m, d := day.Date()
	for _, e := range t.Episodes {
		ey, em, ed := e.Released.UTC().Date()
		if !e.Released.IsZero() && ey == y && em == m && ed == d {
			out = append(out, e)
		}
	}
	return out
}

// Service fetches and caches metadata. The zero value is not usable; use New.
type Service struct {
	Store *store.Store
	HTTP  *http.Client
	Log   *slog.Logger
	TTL   time.Duration

	CinemetaURL string // default https://v3-cinemeta.strem.io
	KitsuURL    string // default https://anime-kitsu.strem.fun
	TMDBURL     string // default https://api.themoviedb.org
	TMDBKey     string // optional; enables aliases from TMDB
	UserAgent   string // some upstreams reject Go's default User-Agent
	// MinInterval spaces upstream requests (all hosts together), so bulk
	// matching can't flood Cinemeta. 0 = no limit.
	MinInterval time.Duration

	limitMu  sync.Mutex
	nextCall time.Time

	now func() time.Time
}

// New returns a Service with default upstream URLs.
// DefaultMinInterval caps upstream metadata requests at 10 per second.
const DefaultMinInterval = 100 * time.Millisecond

func New(s *store.Store, tmdbKey, version string, log *slog.Logger) *Service {
	return &Service{
		Store:       s,
		HTTP:        &http.Client{Timeout: 10 * time.Second},
		Log:         log,
		TTL:         DefaultTTL,
		CinemetaURL: "https://v3-cinemeta.strem.io",
		KitsuURL:    "https://anime-kitsu.strem.fun",
		TMDBURL:     "https://api.themoviedb.org",
		TMDBKey:     tmdbKey,
		UserAgent:   "tordex/" + version,
		MinInterval: DefaultMinInterval,
		now:         time.Now,
	}
}

// Get returns metadata for an IMDb id. kind may be "" when unknown; then
// series is tried first, then movie: Cinemeta's series endpoint returns null
// for movies, but its movie endpoint answers for series ids too, sometimes
// with an unrelated title (tt0903747 as a movie is "Mirror", 1975). Fresh cache is returned without network
// access; if a refresh fails, stale cache is returned with Stale set.
func (s *Service) Get(ctx context.Context, imdbID, kind string) (*Title, error) {
	if !strings.HasPrefix(imdbID, "tt") {
		return nil, fmt.Errorf("meta: %q is not an IMDb id", imdbID)
	}
	cached, err := s.Store.GetMetaTitle(ctx, imdbID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if cached != nil && s.now().Sub(cached.FetchedAt) < s.TTL {
		return fromRow(cached)
	}
	if cached != nil && kind == "" {
		kind = cached.Kind
	}

	t, err := s.fetch(ctx, imdbID, kind)
	if err != nil {
		if cached != nil && !errors.Is(err, ErrNotFound) {
			s.Log.Warn("metadata refresh failed; using stale cache", "imdb", imdbID, "err", err)
			out, cerr := fromRow(cached)
			if cerr == nil {
				out.Stale = true
			}
			return out, cerr
		}
		return nil, err
	}
	if err := s.Store.PutMetaTitle(ctx, toRow(t, s.now())); err != nil {
		return nil, err
	}
	return t, nil
}

func (s *Service) fetch(ctx context.Context, imdbID, kind string) (*Title, error) {
	kinds := []string{kind}
	if kind == "" {
		kinds = []string{KindSeries, KindMovie}
	}
	var t *Title
	var err error
	for _, k := range kinds {
		t, err = s.cinemeta(ctx, k, imdbID)
		if err == nil || !errors.Is(err, ErrNotFound) {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	if s.TMDBKey != "" {
		if err := s.tmdbAliases(ctx, t); err != nil {
			// Aliases are an extra; Cinemeta data alone is still useful.
			s.Log.Warn("tmdb lookup failed", "imdb", imdbID, "err", err)
		}
	}
	return t, nil
}

// --- Cinemeta ---------------------------------------------------------------

type cinemetaResp struct {
	Meta *struct {
		ID          string          `json:"id"`
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Year        string          `json:"year"`
		ReleaseInfo string          `json:"releaseInfo"`
		MovieDBID   json.Number     `json:"moviedb_id"`
		Videos      []cinemetaVideo `json:"videos"`
	} `json:"meta"`
}

type cinemetaVideo struct {
	Season     int    `json:"season"`
	Episode    int    `json:"episode"`
	Number     int    `json:"number"`
	Released   string `json:"released"`
	FirstAired string `json:"firstAired"`
}

func (s *Service) cinemeta(ctx context.Context, kind, imdbID string) (*Title, error) {
	var r cinemetaResp
	u := fmt.Sprintf("%s/meta/%s/%s.json", s.CinemetaURL, kind, imdbID)
	if err := s.getJSON(ctx, u, &r); err != nil {
		return nil, fmt.Errorf("cinemeta %s %s: %w", kind, imdbID, err)
	}
	m := r.Meta
	if m == nil || m.Name == "" || (m.Type != "" && m.Type != kind) {
		return nil, fmt.Errorf("cinemeta %s %s: %w", kind, imdbID, ErrNotFound)
	}
	t := &Title{IMDbID: imdbID, Kind: kind, Name: strings.TrimSpace(m.Name)}
	t.Year, t.EndYear = parseYears(firstNonEmpty(m.Year, m.ReleaseInfo))
	if id, err := m.MovieDBID.Int64(); err == nil {
		t.TMDBID = int(id)
	}
	if kind == KindSeries {
		for _, v := range m.Videos {
			ep := v.Episode
			if ep == 0 {
				ep = v.Number
			}
			if ep == 0 {
				continue
			}
			e := Episode{Season: v.Season, Episode: ep}
			if ts, err := time.Parse(time.RFC3339, firstNonEmpty(v.Released, v.FirstAired)); err == nil {
				e.Released = ts.UTC()
			}
			t.Episodes = append(t.Episodes, e)
		}
		slices.SortFunc(t.Episodes, func(a, b Episode) int {
			if a.Season != b.Season {
				return a.Season - b.Season
			}
			return a.Episode - b.Episode
		})
		t.Episodes = slices.CompactFunc(t.Episodes, func(a, b Episode) bool {
			return a.Season == b.Season && a.Episode == b.Episode
		})
	}
	return t, nil
}

// --- TMDB (optional) --------------------------------------------------------

func (s *Service) tmdbAliases(ctx context.Context, t *Title) error {
	path := "movie"
	if t.Kind == KindSeries {
		path = "tv"
	}
	if t.TMDBID == 0 {
		var f struct {
			Movie []struct{ ID int } `json:"movie_results"`
			TV    []struct{ ID int } `json:"tv_results"`
		}
		if err := s.getJSON(ctx, fmt.Sprintf("%s/3/find/%s?external_source=imdb_id&api_key=%s", s.TMDBURL, t.IMDbID, s.TMDBKey), &f); err != nil {
			return err
		}
		switch {
		case t.Kind == KindSeries && len(f.TV) > 0:
			t.TMDBID = f.TV[0].ID
		case t.Kind == KindMovie && len(f.Movie) > 0:
			t.TMDBID = f.Movie[0].ID
		default:
			return nil
		}
	}
	var alt struct {
		Titles  []struct{ Title string } `json:"titles"`  // movies
		Results []struct{ Title string } `json:"results"` // tv
	}
	if err := s.getJSON(ctx, fmt.Sprintf("%s/3/%s/%d/alternative_titles?api_key=%s", s.TMDBURL, path, t.TMDBID, s.TMDBKey), &alt); err != nil {
		return err
	}
	for _, a := range append(alt.Titles, alt.Results...) {
		t.Aliases = addAlias(t.Aliases, t.Name, a.Title)
	}
	return nil
}

// --- shared helpers ---------------------------------------------------------

// errHTTP carries a non-2xx status.
type errHTTP struct{ status int }

func (e errHTTP) Error() string { return fmt.Sprintf("http status %d", e.status) }

// wait blocks until the next upstream request may start.
func (s *Service) wait(ctx context.Context) error {
	if s.MinInterval <= 0 {
		return nil
	}
	s.limitMu.Lock()
	now := time.Now()
	at := s.nextCall
	if at.Before(now) {
		at = now
	}
	s.nextCall = at.Add(s.MinInterval)
	s.limitMu.Unlock()
	if d := at.Sub(now); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

func (s *Service) getJSON(ctx context.Context, url string, v any) error {
	if err := s.wait(ctx); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", s.UserAgent)
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return redact(err, s.TMDBKey)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode/100 != 2 {
		return errHTTP{resp.StatusCode}
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 16<<20)).Decode(v); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// redact keeps an API key that is part of a request URL out of errors (and
// therefore logs).
func redact(err error, key string) error {
	if key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "REDACTED"))
}

// parseYears reads "2010", "2008–2013", "2019-" or "1998-1999".
func parseYears(s string) (start, end int) {
	var nums []int
	n, digits := 0, 0
	for _, c := range s + " " {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
			digits++
			continue
		}
		if digits == 4 {
			nums = append(nums, n)
		}
		n, digits = 0, 0
	}
	if len(nums) > 0 {
		start = nums[0]
	}
	if len(nums) > 1 {
		end = nums[1]
	}
	return start, end
}

func addAlias(aliases []string, name, a string) []string {
	a = strings.TrimSpace(a)
	if a == "" || strings.EqualFold(a, name) {
		return aliases
	}
	for _, x := range aliases {
		if strings.EqualFold(x, a) {
			return aliases
		}
	}
	return append(aliases, a)
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// stored is the JSON kept in meta_titles.episodes.
type stored struct {
	EndYear  int       `json:"end_year,omitempty"`
	Episodes []Episode `json:"episodes,omitempty"`
}

func toRow(t *Title, now time.Time) store.MetaTitle {
	ep, _ := json.Marshal(stored{EndYear: t.EndYear, Episodes: t.Episodes})
	row := store.MetaTitle{IMDbID: t.IMDbID, Kind: t.Kind, Title: t.Name, Aliases: t.Aliases,
		Year: t.Year, Episodes: ep, FetchedAt: now}
	if t.KitsuID != 0 {
		row.KitsuID = &t.KitsuID
	}
	if t.TMDBID != 0 {
		row.TMDBID = &t.TMDBID
	}
	return row
}

func fromRow(r *store.MetaTitle) (*Title, error) {
	t := &Title{IMDbID: r.IMDbID, Kind: r.Kind, Name: r.Title, Aliases: r.Aliases, Year: r.Year}
	if r.KitsuID != nil {
		t.KitsuID = *r.KitsuID
	}
	if r.TMDBID != nil {
		t.TMDBID = *r.TMDBID
	}
	if len(r.Episodes) > 0 {
		var st stored
		if err := json.Unmarshal(r.Episodes, &st); err != nil {
			return nil, fmt.Errorf("meta %s: cached episodes: %w", r.IMDbID, err)
		}
		t.EndYear, t.Episodes = st.EndYear, st.Episodes
	}
	return t, nil
}
