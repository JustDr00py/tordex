//go:build integration

package addon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/debrid"
	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

type fakeDebrid struct {
	mu       sync.Mutex
	keys     []string
	checked  [][]store.InfoHash
	hits     map[store.InfoHash]bool
	resolves atomic.Int32
	lastReq  debrid.ResolveRequest
	fail     bool
}

func (f *fakeDebrid) CheckCached(_ context.Context, hs []store.InfoHash) (map[store.InfoHash]debrid.CacheState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked = append(f.checked, hs)
	out := map[store.InfoHash]debrid.CacheState{}
	for i, h := range hs {
		switch {
		case f.hits[h]:
			out[h] = debrid.CacheHit
		case i == len(hs)-1:
			out[h] = debrid.CacheUnknown // never stored
		default:
			out[h] = debrid.CacheMiss
		}
	}
	return out, nil
}

func (f *fakeDebrid) Resolve(_ context.Context, req debrid.ResolveRequest) (string, error) {
	f.resolves.Add(1)
	time.Sleep(50 * time.Millisecond) // let concurrent requests share it
	f.mu.Lock()
	f.lastReq = req
	f.mu.Unlock()
	if f.fail {
		return "", errors.New("torrent dead")
	}
	return "https://cdn.example/" + req.InfoHash.String(), nil
}

func TestDebridStreamsAndPlay(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	h := func(c string) store.InfoHash { x, _ := store.ParseInfoHash(strings.Repeat(c, 40)); return x }
	add := func(hh store.InfoHash, name, res string, seeders int, idx int, files ...store.File) {
		if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: hh, Name: name, Size: 4 << 30, Sources: []string{"dmm"}, Files: files}); err != nil {
			t.Fatal(err)
		}
		_ = st.UpdateSeeds(ctx, hh, seeders, 0, time.Now())
		if err := st.SaveParsed(ctx, hh, store.Parsed{ParserVersion: 1, Resolution: res}); err != nil {
			t.Fatal(err)
		}
		if err := st.ReplaceMatches(ctx, hh, []store.Match{{FileIdx: idx, IMDbID: "tt1160419", Confidence: 0.95}}); err != nil {
			t.Fatal(err)
		}
	}
	add(h("a"), "Dune.2021.2160p", "2160p", 10, -1)
	add(h("b"), "Dune.2021.1080p", "1080p", 50, -1)
	add(h("c"), "Dune.2021.720p.Pack", "720p", 5, 1,
		store.File{Idx: 0, Path: "Pack/extras.mkv", Size: 1 << 20}, store.File{Idx: 1, Path: "Pack/Dune.mkv", Size: 3 << 30})

	fake := &fakeDebrid{hits: map[store.InfoHash]bool{h("b"): true}}
	deb := &Debrid{Store: st, Log: slog.New(slog.DiscardHandler), Checks: true,
		NewClient: func(p, k string) (debrid.Client, error) {
			fake.mu.Lock()
			fake.keys = append(fake.keys, p+":"+k)
			fake.mu.Unlock()
			return fake, nil
		}}
	s := &Server{PublicURL: "http://x", Version: "dev", Log: slog.New(slog.DiscardHandler), Store: st, Debrid: deb, noCache: true}
	mux := http.NewServeMux()
	s.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	get := func(cfg Config) ([]Stream, string) {
		resp, err := http.Get(srv.URL + "/" + cfg.Encode() + "/stream/movie/tt1160419.json")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct{ Streams []Stream }
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return body.Streams, resp.Header.Get("Cache-Control")
	}
	names := func(ss []Stream) string {
		var out []string
		for _, s := range ss {
			out = append(out, strings.SplitN(s.Name, "\n", 2)[0]+"/"+s.URL[strings.LastIndex(s.URL, "/play/")+6:][:1])
		}
		return strings.Join(out, " ")
	}

	tb := Config{Debrid: DebridTorBox, DebridKey: "secret-key"}
	tb.Normalize()
	// First request: nothing known yet, rank order, a check starts and
	// the response is cached only briefly.
	ss, cc := get(tb)
	if names(ss) != "[TB download] Tordex/a [TB download] Tordex/b [TB download] Tordex/c" || cc != "public, max-age=30" {
		t.Fatalf("first: %q %q", names(ss), cc)
	}
	if ss[0].InfoHash != "" || ss[0].Sources != nil || !strings.HasPrefix(ss[0].URL, "http://x/"+tb.Encode()+"/play/") {
		t.Errorf("debrid stream must be a play URL: %+v", ss[0])
	}
	time.Sleep(200 * time.Millisecond)
	// Second: the cached one (b) comes first with ⚡; no re-check of
	// answered hashes, and the unknown one isn't re-checked within the retry window.
	ss, cc = get(tb)
	if names(ss) != "[TB⚡] Tordex/b [TB download] Tordex/a [TB download] Tordex/c" || cc != "public, max-age=600" {
		t.Errorf("second: %q %q", names(ss), cc)
	}
	fake.mu.Lock()
	if len(fake.checked) != 1 || len(fake.checked[0]) != 3 || fake.keys[0] != "torbox:secret-key" {
		t.Errorf("checks = %v keys = %v", fake.checked, fake.keys)
	}
	fake.mu.Unlock()
	if got, _ := st.DebridCacheStates(ctx, DebridTorBox, []store.InfoHash{h("a"), h("b"), h("c")}, time.Now()); len(got) != 2 || !got[h("b")] || got[h("a")] {
		t.Errorf("stored = %v (unknown must not be stored)", got)
	}
	// TTLs: a miss expires after 6 h, a hit after 24 h.
	if got, _ := st.DebridCacheStates(ctx, DebridTorBox, []store.InfoHash{h("a"), h("b")}, time.Now().Add(7*time.Hour)); len(got) != 1 {
		t.Errorf("after 7 h = %v", got)
	}

	// Real-Debrid has no cache probe: no checks, no ⚡, still play URLs.
	rd := Config{Debrid: DebridRealDebrid, DebridKey: "rd"}
	rd.Normalize()
	ss, _ = get(rd)
	if names(ss) != "[RD] Tordex/a [RD] Tordex/b [RD] Tordex/c" {
		t.Errorf("rd: %q", names(ss))
	}
	// P2P config is unchanged.
	if ss, _ := get(Config{}); ss[0].InfoHash == "" || ss[0].URL != "" {
		t.Errorf("p2p: %+v", ss[0])
	}

	// Play: concurrent requests share one resolve; the link is cached.
	play := func(cfg Config, hash string, idx string) *http.Response {
		resp, err := noRedirect.Get(srv.URL + "/" + cfg.Encode() + "/play/" + hash + "/" + idx)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if r := play(tb, h("c").String(), "1"); r.StatusCode != http.StatusFound || r.Header.Get("Location") != "https://cdn.example/"+h("c").String() {
				t.Errorf("play: %d %q", r.StatusCode, r.Header.Get("Location"))
			}
		})
	}
	wg.Wait()
	play(tb, h("c").String(), "1")
	if n := fake.resolves.Load(); n != 1 {
		t.Errorf("resolves = %d, want 1 (shared + cached)", n)
	}
	if fake.lastReq.FilePath != "Pack/Dune.mkv" || fake.lastReq.FileSize != 3<<30 || fake.lastReq.FileIdx != 1 {
		t.Errorf("resolve request = %+v", fake.lastReq)
	}
	// Another user's key doesn't get the first user's link.
	tb2 := Config{Debrid: DebridTorBox, DebridKey: "other"}
	tb2.Normalize()
	play(tb2, h("c").String(), "1")
	if n := fake.resolves.Load(); n != 2 {
		t.Errorf("resolves after second key = %d", n)
	}
	// A successful resolve marks the torrent cached.
	if got, _ := st.DebridCacheStates(ctx, DebridTorBox, []store.InfoHash{h("c")}, time.Now()); !got[h("c")] {
		t.Error("resolved torrent not marked cached")
	}
	// Failures are 502 and not cached.
	fake.fail = true
	if r := play(tb, h("a").String(), "-1"); r.StatusCode != http.StatusBadGateway {
		t.Errorf("failed play = %d", r.StatusCode)
	}
	// Bad input and P2P configs.
	if r := play(tb, "nothex", "1"); r.StatusCode != http.StatusBadRequest {
		t.Errorf("bad hash = %d", r.StatusCode)
	}
	if r := play(tb, h("a").String(), "-2"); r.StatusCode != http.StatusBadRequest {
		t.Errorf("bad idx = %d", r.StatusCode)
	}
	if r := play(Config{}, h("a").String(), "0"); r.StatusCode != http.StatusNotFound {
		t.Errorf("p2p play = %d", r.StatusCode)
	}
}
