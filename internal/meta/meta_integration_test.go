//go:build integration

package meta

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store/storetest"
)

const (
	bbSeries = `{"meta":{"id":"tt0903747","type":"series","name":"Breaking Bad","year":"2008–2013","moviedb_id":1396,
		"videos":[{"season":1,"episode":2,"released":"2008-01-28T05:00:00.000Z"},{"season":1,"number":1,"released":"2008-01-21T05:00:00.000Z"},
		          {"season":0,"episode":1},{"season":1,"episode":1,"released":"2008-01-21T05:00:00.000Z"}]}}`
	dunkirk = `{"meta":{"id":"tt5013056","type":"movie","name":"Dunkirk","year":"2017"}}`
	bebop   = `{"meta":{"id":"kitsu:1","name":"Cowboy Bebop","aliases":["Cowboy Bebop","カウボーイビバップ"],"year":"1998-1999","imdb_id":"tt0213338",
		"videos":[{"episode":1,"imdbSeason":1,"imdbEpisode":1,"absoluteEpisode":1},{"episode":2,"imdbSeason":1,"imdbEpisode":2}]}}`
)

type fake struct {
	hits atomic.Int32
	fail atomic.Bool
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	if !strings.HasPrefix(r.UserAgent(), "tordex/") {
		http.Error(w, "bots go away", http.StatusForbidden) // like anime-kitsu
		return
	}
	if f.fail.Load() {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	body := map[string]string{
		"/meta/series/tt0903747.json": bbSeries,
		// Like real Cinemeta: a series id on the movie endpoint gives a bogus movie.
		"/meta/movie/tt0903747.json":                  `{"meta":{"id":"tt0903747","type":"movie","name":"Mirror","year":"1975"}}`,
		"/meta/series/tt5013056.json":                 `{"meta":null}`,
		"/meta/movie/tt5013056.json":                  dunkirk,
		"/meta/series/kitsu:1.json":                   bebop,
		"/3/tv/1396/alternative_titles":               `{"results":[{"title":"Breaking Bad"},{"title":"Reazione a catena"}]}`,
		"/catalog/movie/top/search=dunkirk.json":      `{"metas":[{"id":"tt5013056","type":"movie","name":"Dunkirk","releaseInfo":"2017"},{"id":"kitsu:9","name":"x"}]}`,
		"/catalog/movie/top/search=nothing here.json": `{"metas":[]}`,
	}[r.URL.Path]
	if body == "" {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/3/") && r.URL.Query().Get("api_key") != "k" {
		http.Error(w, "no key", http.StatusUnauthorized)
		return
	}
	w.Write([]byte(body))
}

func newService(t *testing.T) (*Service, *fake, *time.Time) {
	f := &fake{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	s := New(storetest.New(t), "", "test", slog.New(slog.DiscardHandler))
	s.CinemetaURL, s.KitsuURL, s.TMDBURL = srv.URL, srv.URL, srv.URL
	now := time.Now()
	s.now = func() time.Time { return now }
	return s, f, &now
}

func TestGetSeriesCachesAndFallsBackToStale(t *testing.T) {
	s, f, now := newService(t)
	ctx := context.Background()

	// Unknown kind: series is tried first, so the bogus movie answer is never used.
	ti, err := s.Get(ctx, "tt0903747", "")
	if err != nil {
		t.Fatal(err)
	}
	if ti.Kind != KindSeries || ti.Name != "Breaking Bad" || ti.Year != 2008 || ti.EndYear != 2013 || ti.TMDBID != 1396 {
		t.Errorf("title = %+v", ti)
	}
	if len(ti.Episodes) != 3 || ti.Episodes[0] != (Episode{Season: 0, Episode: 1}) || ti.Episodes[1].Episode != 1 {
		t.Errorf("episodes = %+v (want sorted, deduplicated, number→episode)", ti.Episodes)
	}

	hits := f.hits.Load()
	again, err := s.Get(ctx, "tt0903747", "")
	if err != nil || f.hits.Load() != hits {
		t.Fatalf("fresh cache not used: hits %d→%d, err %v", hits, f.hits.Load(), err)
	}
	if !slices.Equal(again.Seasons(), []int{0, 1}) || again.Episodes[1].Released.IsZero() {
		t.Errorf("cached title lost data: %+v", again)
	}

	// Expired and upstream down: stale cache is served.
	*now = now.Add(DefaultTTL + time.Hour)
	f.fail.Store(true)
	stale, err := s.Get(ctx, "tt0903747", "")
	if err != nil || !stale.Stale || stale.Name != "Breaking Bad" {
		t.Fatalf("stale fallback = %+v, %v", stale, err)
	}
	// Upstream back: refreshed (uses the cached kind, one request).
	f.fail.Store(false)
	hits = f.hits.Load()
	fresh, err := s.Get(ctx, "tt0903747", "")
	if err != nil || fresh.Stale || f.hits.Load() != hits+1 {
		t.Errorf("refresh: %+v %v, %d requests", fresh, err, f.hits.Load()-hits)
	}
}

func TestGetMovieAndNotFound(t *testing.T) {
	s, f, _ := newService(t)
	ctx := context.Background()
	// Unknown kind: series answers null, movie is used.
	ti, err := s.Get(ctx, "tt5013056", "")
	if err != nil || ti.Kind != KindMovie || ti.Name != "Dunkirk" || ti.Year != 2017 || ti.Episodes != nil {
		t.Errorf("movie = %+v, %v", ti, err)
	}
	if _, err := s.Get(ctx, "tt0000001", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id err = %v", err)
	}
	f.fail.Store(true)
	if _, err := s.Get(ctx, "tt0000002", ""); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("upstream failure without cache should be a non-NotFound error, got %v", err)
	}
	if _, err := s.Get(ctx, "kitsu:1", ""); err == nil {
		t.Error("non-IMDb id accepted")
	}
}

func TestTMDBAliases(t *testing.T) {
	s, _, _ := newService(t)
	s.TMDBKey = "k"
	ti, err := s.Get(context.Background(), "tt0903747", KindSeries)
	if err != nil || !slices.Equal(ti.Aliases, []string{"Reazione a catena"}) {
		t.Errorf("aliases = %v, %v", ti.Aliases, err)
	}
	// A bad key only loses aliases; the title still loads.
	s2, _, _ := newService(t)
	s2.TMDBKey = "wrong"
	if ti, err := s2.Get(context.Background(), "tt0903747", KindSeries); err != nil || len(ti.Aliases) != 0 {
		t.Errorf("bad TMDB key: %+v, %v", ti, err)
	}
}

func TestKitsu(t *testing.T) {
	s, f, _ := newService(t)
	ctx := context.Background()
	k, err := s.Kitsu(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if k.IMDbID != "tt0213338" || k.Name != "Cowboy Bebop" || k.Year != 1998 || !slices.Equal(k.Aliases, []string{"カウボーイビバップ"}) {
		t.Errorf("kitsu = %+v", k)
	}
	if se, ep, ok := k.ToIMDb(2); !ok || se != 1 || ep != 2 {
		t.Errorf("ToIMDb(2) = %d %d %v", se, ep, ok)
	}
	hits := f.hits.Load()
	if k2, err := s.Kitsu(ctx, 1); err != nil || f.hits.Load() != hits || len(k2.Episodes) != 2 {
		t.Errorf("kitsu cache: %+v %v", k2, err)
	}
	if _, err := s.Kitsu(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown kitsu err = %v", err)
	}
}

func TestSearchIsCached(t *testing.T) {
	s, f, _ := newService(t)
	ctx := context.Background()
	for _, q := range []string{"Dunkirk", "  dunkirk ", "DUNKIRK"} {
		hits, err := s.Search(ctx, q, KindMovie)
		if err != nil || len(hits) != 1 || hits[0] != (Hit{IMDbID: "tt5013056", Kind: KindMovie, Name: "Dunkirk", Year: 2017}) {
			t.Fatalf("Search(%q) = %+v, %v", q, hits, err)
		}
	}
	// Empty answers are cached too; a different kind is a different search.
	for range 2 {
		if hits, err := s.Search(ctx, "nothing  here", KindMovie); err != nil || len(hits) != 0 {
			t.Fatalf("empty search = %+v, %v", hits, err)
		}
	}
	_, _ = s.Search(ctx, "dunkirk", KindSeries)
	if n := f.hits.Load(); n != 3 {
		t.Errorf("upstream calls = %d, want 3 (one per distinct kind+query)", n)
	}
}

func TestUpstreamRateLimit(t *testing.T) {
	s, _, _ := newService(t)
	s.MinInterval = 50 * time.Millisecond
	start := time.Now()
	for range 4 {
		_, _ = s.Get(context.Background(), "tt9999999", KindMovie) // not found: never cached
	}
	if el := time.Since(start); el < 150*time.Millisecond {
		t.Errorf("4 calls took %s; limit not applied", el)
	}
}
