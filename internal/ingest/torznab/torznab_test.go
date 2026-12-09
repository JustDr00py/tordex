package torznab

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const caps = `<caps><searching>
  <search available="yes" supportedParams="q"/>
  <tv-search available="yes" supportedParams="q,season,ep,imdbid"/>
  <movie-search available="yes" supportedParams="q,imdbid"/>
</searching></caps>`

const capsNoIMDb = `<caps><searching>
  <tv-search available="yes" supportedParams="q,season,ep"/>
  <movie-search available="no" supportedParams="q,imdbid"/>
</searching></caps>`

func item(title, extra string) string {
	return `<item><title>` + title + `</title>` + extra + `</item>`
}

func feedXML(items ...string) string {
	return `<?xml version="1.0"?><rss xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>` + strings.Join(items, "") + `</channel></rss>`
}

type fakeProwlarr struct {
	mu      sync.Mutex
	queries []string
	fail2   atomic.Bool // indexer 2 returns 500
}

func (f *fakeProwlarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("apikey") != "KEY" {
		http.Error(w, "unauthorized", 401)
		return
	}
	q := r.URL.Query()
	switch {
	case r.URL.Path == "/api/v1/indexer":
		fmt.Fprint(w, `[
			{"id":1,"name":"PublicA","enable":true,"protocol":"torrent"},
			{"id":2,"name":"FlakyB","enable":true,"protocol":2},
			{"id":3,"name":"Usenet","enable":true,"protocol":1},
			{"id":4,"name":"Disabled","enable":false,"protocol":"torrent"},
			{"id":5,"name":"NoImdb","enable":true,"protocol":"torrent"}]`)
	case q.Get("t") == "caps":
		if r.URL.Path == "/5/api" {
			fmt.Fprint(w, capsNoIMDb)
		} else {
			fmt.Fprint(w, caps)
		}
	case r.URL.Path == "/1/api":
		f.mu.Lock()
		f.queries = append(f.queries, q.Get("t")+" imdbid="+q.Get("imdbid")+" season="+q.Get("season"))
		f.mu.Unlock()
		fmt.Fprint(w, feedXML(
			item("Dune.2021.1080p.WEB-DL-A", `<size>2000</size><torznab:attr name="seeders" value="40"/><torznab:attr name="peers" value="50"/><torznab:attr name="infohash" value="1111111111111111111111111111111111111111"/>`),
			item("Dune.2021.720p-HEX", `<link>magnet:?xt=urn:btih:2222222222222222222222222222222222222222&amp;dn=x</link><enclosure url="x" length="700"/>`),
			item("Dune.2021.2160p-B32", `<link>magnet:?xt=urn:btih:CIRCEIRCEIRCEIRCEIRCEIRCEIRCEIRC</link>`),
			item("Dune.2021.TorrentFileOnly", `<link>http://prowlarr/1/download?file=x</link>`),
		))
	case r.URL.Path == "/2/api":
		if f.fail2.Load() {
			http.Error(w, "boom", 500)
			return
		}
		fmt.Fprint(w, feedXML(item("Dune.2021.1080p.WEB-DL-A", `<torznab:attr name="infohash" value="1111111111111111111111111111111111111111"/>`)))
	default:
		http.NotFound(w, r)
	}
}

func newClient(t *testing.T) (*Client, *fakeProwlarr, *time.Time) {
	f := &fakeProwlarr{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := New(srv.URL+"/", "KEY", nil, slog.New(slog.DiscardHandler))
	c.MinInterval = 0
	now := time.Now()
	c.now = func() time.Time { return now }
	return c, f, &now
}

func TestSearchMovie(t *testing.T) {
	c, f, _ := newClient(t)
	res, err := c.Search(context.Background(), Query{IMDbID: "tt1160419"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res {
		s := r.Indexer + " " + r.InfoHash.String()[:4] + " " + r.Title
		if r.Seeders != nil {
			s += fmt.Sprintf(" s=%d", *r.Seeders)
		}
		got = append(got, s)
	}
	want := map[string]bool{
		"PublicA 1111 Dune.2021.1080p.WEB-DL-A s=40": true,
		"PublicA 2222 Dune.2021.720p-HEX":            true,
		"PublicA 1222 Dune.2021.2160p-B32":           true, // base32 → hex 1222…
		"FlakyB 1111 Dune.2021.1080p.WEB-DL-A":       true,
	}
	if len(got) != len(want) {
		t.Fatalf("results = %v", got)
	}
	for _, g := range got {
		if !want[g] {
			t.Errorf("unexpected result %q (all: %v)", g, got)
		}
	}
	for _, r := range res {
		if strings.HasSuffix(r.Title, "HEX") && r.Size != 700 {
			t.Errorf("size from enclosure = %d", r.Size)
		}
	}
	if f.queries[0] != "movie imdbid=tt1160419 season=" {
		t.Errorf("query = %q", f.queries[0])
	}
}

func TestSearchSeasonAndBreaker(t *testing.T) {
	c, f, now := newClient(t)
	ctx := context.Background()
	if _, err := c.Search(ctx, Query{IMDbID: "tt0903747", Season: 5}); err != nil {
		t.Fatal(err)
	}
	if f.queries[0] != "tvsearch imdbid=tt0903747 season=5" {
		t.Errorf("query = %q", f.queries[0])
	}

	// FlakyB fails 5 times: partial failures still return PublicA's results.
	f.fail2.Store(true)
	for range breakerThreshold {
		res, err := c.Search(ctx, Query{IMDbID: "tt1"})
		if err != nil || len(res) != 3 {
			t.Fatalf("partial failure: %d results, %v", len(res), err)
		}
	}
	ix := c.indexers[1]
	if ix.Name != "FlakyB" || !now.Before(ix.openUntil) {
		t.Fatalf("breaker not open: %+v", ix)
	}
	// While open, FlakyB isn't called even after it recovers.
	f.fail2.Store(false)
	if res, _ := c.Search(ctx, Query{IMDbID: "tt1"}); len(res) != 3 {
		t.Errorf("open breaker still queried: %d results", len(res))
	}
	// After the cooldown it is tried again and closes.
	*now = now.Add(breakerCooldown + time.Second)
	if res, _ := c.Search(ctx, Query{IMDbID: "tt1"}); len(res) != 4 || ix.fails != 0 {
		t.Errorf("half-open retry: %d results, fails %d", len(res), ix.fails)
	}
}

func TestAllFailAndNoIndexers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/indexer" {
			fmt.Fprint(w, `[{"id":7,"name":"Only","enable":true,"protocol":"torrent"}]`)
			return
		}
		if r.URL.Query().Get("t") == "caps" {
			fmt.Fprint(w, caps)
			return
		}
		fmt.Fprint(w, `<?xml version="1.0"?><error code="900" description="indexer down"/>`)
	}))
	defer srv.Close()
	c := New(srv.URL, "SECRET", nil, slog.New(slog.DiscardHandler))
	c.MinInterval = 0
	_, err := c.Search(context.Background(), Query{IMDbID: "tt1"})
	if !errors.Is(err, ErrAllFailed) || !strings.Contains(err.Error(), "indexer down") {
		t.Errorf("all failed: %v", err)
	}

	bad := New("http://127.0.0.1:1", "SECRET", nil, slog.New(slog.DiscardHandler))
	_, err = bad.Search(context.Background(), Query{IMDbID: "tt1"})
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("unreachable Prowlarr: %v (API key must be redacted)", err)
	}

	c2, _, _ := newClient(t)
	c2.indexers = []*indexer{{ID: 5, Name: "NoImdb"}}
	c2.listedAt = c2.now()
	if _, err := c2.Search(context.Background(), Query{IMDbID: "tt1"}); !errors.Is(err, ErrNoIndexers) {
		t.Errorf("no capable indexer: %v", err)
	}
}

func TestRateLimit(t *testing.T) {
	c, f, _ := newClient(t)
	c.now = time.Now
	c.MinInterval = 150 * time.Millisecond
	start := time.Now()
	for range 3 {
		if _, err := c.Search(context.Background(), Query{IMDbID: "tt1"}); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 300*time.Millisecond {
		t.Errorf("3 searches took %s; rate limit not applied", el)
	}
	if len(f.queries) != 3 {
		t.Errorf("queries = %d", len(f.queries))
	}
}

func TestMagnetHash(t *testing.T) {
	for in, want := range map[string]string{
		"magnet:?xt=urn:btih:ABCDEFABCDEFABCDEFABCDEFABCDEFABCDEFABCD&dn=x": "abcdefabcdefabcdefabcdefabcdefabcdefabcd",
		"magnet:?dn=x&xt=urn:btih:CIRCEIRCEIRCEIRCEIRCEIRCEIRCEIRC":         "1222222222222222222222222222222222222222",
		"magnet:?xt=urn:btmh:1220abc":                                       "",
		"http://example.com/file.torrent":                                   "",
	} {
		if got := magnetHash(in); got != want {
			t.Errorf("magnetHash(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTextSearchFallback(t *testing.T) {
	imdbIx := &indexer{movieIMDb: true, tvIMDb: true, tvSeason: true, movieText: true, tvText: true}
	textIx := &indexer{tvSeason: true, movieText: true, tvText: true} // like TorrentLeech's TV caps
	noneIx := &indexer{}
	for _, c := range []struct {
		ix   *indexer
		q    Query
		ok   bool
		want string
	}{
		{imdbIx, Query{IMDbID: "tt1", Title: "Dune", Year: 2021}, true, "imdbid=tt1&t=movie"},
		{imdbIx, Query{IMDbID: "tt2", Season: 3, Title: "Show"}, true, "imdbid=tt2&season=3&t=tvsearch"},
		{textIx, Query{IMDbID: "tt1", Title: "Dune", Year: 2021}, true, "q=Dune+2021&t=movie"},
		{textIx, Query{IMDbID: "tt2", Season: 3, Title: "The Office"}, true, "q=The+Office&season=3&t=tvsearch"},
		{textIx, Query{IMDbID: "tt2", Season: 3}, false, ""}, // no title: skipped
		{noneIx, Query{IMDbID: "tt1", Title: "Dune"}, false, ""},
	} {
		if got := c.ix.canSearch(c.q); got != c.ok {
			t.Errorf("canSearch(%+v) = %v", c.q, got)
			continue
		}
		if c.ok {
			if got := c.ix.params(c.q).Encode(); got != c.want {
				t.Errorf("params(%+v) = %s, want %s", c.q, got, c.want)
			}
		}
	}
}

func TestRemovedIndexerReloadsList(t *testing.T) {
	var lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/indexer":
			lists.Add(1)
			fmt.Fprint(w, `[{"id":1,"name":"Gone","enable":true,"protocol":"torrent"}]`)
		case r.URL.Query().Get("t") == "caps":
			fmt.Fprint(w, caps)
		default:
			http.Error(w, `{"message":"IndexerDefinition with ID 1 does not exist"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "k", nil, slog.New(slog.DiscardHandler))
	c.MinInterval = 0
	_, err := c.Search(context.Background(), Query{IMDbID: "tt1"})
	if !errors.Is(err, ErrAllFailed) || !errors.Is(err, ErrIndexerGone) {
		t.Fatalf("err = %v", err)
	}
	_, _ = c.Search(context.Background(), Query{IMDbID: "tt1"})
	if n := lists.Load(); n != 2 {
		t.Errorf("indexer list fetched %d times, want 2 (reload after a removed indexer)", n)
	}
}
