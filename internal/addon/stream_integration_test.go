//go:build integration

package addon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/jobs"
	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

func TestStreamEndpoint(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	q := jobs.NewQueue(st.Pool)
	woken := 0
	s := &Server{PublicURL: "http://x", Version: "dev", Log: slog.New(slog.DiscardHandler),
		Store: st, Trackers: []string{"udp://t:1/announce"}, Jobs: q, Wake: func() { woken++ }, SearchEnabled: true}
	mux := http.NewServeMux()
	s.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	add := func(hexh, name string, seeders int, m store.Match, p store.Parsed, files ...store.File) {
		h, _ := store.ParseInfoHash(hexh)
		if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: name, Size: 1 << 30, Sources: []string{"dmm"}, Files: files}); err != nil {
			t.Fatal(err)
		}
		_ = st.UpdateSeeds(ctx, h, seeders, 0, time.Now())
		p.ParserVersion = 1
		if err := st.SaveParsed(ctx, h, p); err != nil {
			t.Fatal(err)
		}
		if err := st.ReplaceMatches(ctx, h, []store.Match{m}); err != nil {
			t.Fatal(err)
		}
	}
	i := func(n int) *int { return &n }
	add("1111111111111111111111111111111111111111", "Dune.2021.1080p.WEB-DL", 50,
		store.Match{FileIdx: -1, IMDbID: "tt1160419", Confidence: 0.95}, store.Parsed{Resolution: "1080p", Quality: "WEB-DL"})
	add("2222222222222222222222222222222222222222", "Dune.2021.2160p.REMUX", 10,
		store.Match{FileIdx: -1, IMDbID: "tt1160419", Confidence: 0.95}, store.Parsed{Resolution: "2160p", Quality: "REMUX"})
	add("3333333333333333333333333333333333333333", "Dune.2021.HDCAM", 900,
		store.Match{FileIdx: -1, IMDbID: "tt1160419", Confidence: 0.95}, store.Parsed{Quality: "CAM"})
	add("4444444444444444444444444444444444444444", "Cowboy.Bebop.S01.1080p", 30,
		store.Match{FileIdx: 1, IMDbID: "tt0213338", Season: i(1), Episode: i(26), Confidence: 0.9}, store.Parsed{Resolution: "1080p"},
		store.File{Idx: 0, Path: "CB/S01E25.mkv", Size: 1 << 29}, store.File{Idx: 1, Path: "CB/S01E26.mkv", Size: 1 << 29})
	eps, _ := json.Marshal([]map[string]int{{"ep": 26, "season": 1, "episode": 26}})
	if err := st.PutKitsuTitle(ctx, store.KitsuTitle{KitsuID: 1, IMDbID: "tt0213338", Title: "Cowboy Bebop", Episodes: eps, FetchedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	get := func(cfg Config, typ, id string) (int, []Stream, string) {
		resp, err := http.Get(srv.URL + "/" + cfg.Encode() + "/stream/" + typ + "/" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct{ Streams []Stream }
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body.Streams, resp.Header.Get("Cache-Control")
	}
	hashes := func(ss []Stream) string {
		out := ""
		for _, s := range ss {
			out += s.InfoHash[:1]
		}
		return out
	}

	code, ss, cc := get(Config{}, "movie", "tt1160419")
	if code != 200 || hashes(ss) != "21" || cc != "public, max-age=600" {
		t.Fatalf("movie: %d %q %q", code, hashes(ss), cc)
	}
	if _, ss, _ := get(Config{ShowCam: true}, "movie", "tt1160419"); hashes(ss) != "213" {
		t.Errorf("show cam: %q", hashes(ss))
	}
	if _, ss, _ := get(Config{Res: []string{"2160p"}}, "movie", "tt1160419"); hashes(ss) != "2" {
		t.Errorf("4k only: %q", hashes(ss))
	}

	// Kitsu: mapped from the DB, file index kept.
	if _, ss, _ := get(Config{}, "series", "kitsu:1:26"); hashes(ss) != "4" || ss[0].FileIdx == nil || *ss[0].FileIdx != 1 {
		t.Errorf("kitsu: %+v", ss)
	}
	if _, ss, _ := get(Config{}, "series", "tt0213338:1:26"); hashes(ss) != "4" {
		t.Errorf("imdb episode: %q", hashes(ss))
	}

	// Misses: empty list, short cache, one job each (deduplicated).
	for range 2 {
		code, ss, cc = get(Config{}, "series", "kitsu:99:1")
		if code != 200 || len(ss) != 0 || cc != "public, max-age=60" {
			t.Errorf("kitsu miss: %d %d %q", code, len(ss), cc)
		}
		get(Config{}, "series", "tt0903747:5:14")
		get(Config{Sort: SortSize}, "series", "tt0903747:5:14") // different config, same search
	}
	jobsByKind := map[string]int{}
	rows, _ := st.Pool.Query(ctx, `SELECT kind, count(*) FROM jobs GROUP BY kind`)
	for rows.Next() {
		var k string
		var n int
		_ = rows.Scan(&k, &n)
		jobsByKind[k] = n
	}
	if jobsByKind[JobKitsu] != 1 || jobsByKind[JobSearch] != 1 || woken != 2 {
		t.Errorf("jobs = %v, woken %d", jobsByKind, woken)
	}

	// Cached: new rows don't show until the TTL passes.
	add("5555555555555555555555555555555555555555", "Dune.2021.720p.HDTV", 5,
		store.Match{FileIdx: -1, IMDbID: "tt1160419", Confidence: 0.95}, store.Parsed{Resolution: "720p", Quality: "HDTV"})
	if _, ss, _ := get(Config{}, "movie", "tt1160419"); hashes(ss) != "21" {
		t.Errorf("cache not used: %q", hashes(ss))
	}

	for _, bad := range []string{"/stream/movie/tt1160419:1:1.json", "/stream/tv/tt1.json", "/stream/movie/nope.json"} {
		resp, _ := http.Get(srv.URL + "/" + Config{}.Encode() + bad)
		if resp.StatusCode != 400 && resp.StatusCode != 404 {
			t.Errorf("%s: %d", bad, resp.StatusCode)
		}
	}
}
