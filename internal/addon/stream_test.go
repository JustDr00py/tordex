package addon

import (
	"encoding/json"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestParseID(t *testing.T) {
	i := func(n int) *int { return &n }
	tests := []struct {
		typ, id string
		want    request
		wantErr bool
	}{
		{"movie", "tt0111161", request{imdbID: "tt0111161"}, false},
		{"series", "tt0903747:5:14", request{imdbID: "tt0903747", season: i(5), episode: i(14)}, false},
		{"series", "kitsu:1:26", request{kitsuID: 1, episode: i(26)}, false},
		{"movie", "kitsu:12", request{kitsuID: 12}, false},
		{"movie", "tt0903747:5:14", request{}, true},
		{"series", "tt0903747", request{}, true},
		{"series", "tt09x:1:1", request{}, true},
		{"series", "tt1:a:1", request{}, true},
		{"movie", "tmdb:123", request{}, true},
	}
	for _, tt := range tests {
		got, err := parseID(tt.typ, tt.id)
		if (err != nil) != tt.wantErr {
			t.Errorf("parseID(%s, %s) err = %v", tt.typ, tt.id, err)
			continue
		}
		if err == nil && (got.imdbID != tt.want.imdbID || got.kitsuID != tt.want.kitsuID ||
			fmtp(got.season) != fmtp(tt.want.season) || fmtp(got.episode) != fmtp(tt.want.episode)) {
			t.Errorf("parseID(%s, %s) = %+v", tt.typ, tt.id, got)
		}
	}
}

func fmtp(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

func TestCache(t *testing.T) {
	c := newCache(2)
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }
	entry := func(b string) cacheEntry { return cacheEntry{body: []byte(b), ttl: time.Minute, searchKey: "tt1"} }
	c.put("a", entry("A"))
	if e, ok := c.get("a"); !ok || string(e.body) != "A" || e.ttl != time.Minute || e.searchKey != "tt1" {
		t.Fatal("miss")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.get("a"); ok {
		t.Error("expired entry returned")
	}
	c.put("b", entry("B"))
	c.put("c", entry("C"))
	c.put("d", entry("D"))
	if len(c.data) > 2 {
		t.Errorf("cache grew to %d", len(c.data))
	}
}

// TestStreamFormatGolden pins the stream JSON that Stremio and AIOStreams
// parse. Run with -update after an intended format change.
func TestStreamFormatGolden(t *testing.T) {
	seeders := 412
	h1, _ := store.ParseInfoHash("08ada5a7a6183aae1e09d831df6748d566095a10")
	h2, _ := store.ParseInfoHash("b2c3d4e5f60718293a4b5c6d7e8f901a2b3c4d5e")
	cands := []store.Candidate{
		{InfoHash: h1, FileIdx: -1, Confidence: 1, Name: "Movie.Name.2023.2160p.WEB-DL.DV.HDR.DDP5.1-GRP",
			Size: 19541303296, Seeders: &seeders, Sources: []string{"dmm", "torznab:prowlarr/1337x"},
			Parsed: store.Parsed{Resolution: "2160p", Quality: "WEB-DL", HDR: []string{"DV", "HDR"}, Languages: []string{"en"}, Group: "GRP"}},
		{InfoHash: h2, FileIdx: 3, Confidence: 0.9, Name: "Show.S01.1080p.BluRay.x264-PACK",
			Size: 40 << 30, Sources: []string{"dht"}, FilePath: "Show.S01/Show.S01E04.1080p.BluRay.x264-PACK.mkv", FileSize: 3 << 29,
			Parsed: store.Parsed{Resolution: "1080p", Quality: "BluRay", Languages: []string{"multi", "fr"}}},
		{InfoHash: h2, FileIdx: 0, Name: "Unparsed thing", Sources: nil},
	}
	got, _ := json.MarshalIndent(BuildStreams(cands, []string{"udp://tracker.example:1337/announce"}), "", "  ")
	const golden = "testdata/streams.golden.json"
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update to create)", err)
	}
	if string(append(got, '\n')) != string(want) {
		t.Errorf("stream format changed; diff against %s:\n%s", golden, got)
	}
}

func TestParseIDRejectsBadIMDb(t *testing.T) {
	for _, c := range []struct{ typ, id string }{
		{"movie", "tt"}, {"movie", "tt12a"}, {"movie", "tt../x"}, {"series", "ttx:1:2"}, {"movie", "tt12345678901"},
	} {
		if _, err := parseID(c.typ, c.id); err == nil {
			t.Errorf("parseID(%s, %q) accepted", c.typ, c.id)
		}
	}
	if _, err := parseID("series", "tt0903747:5:3"); err != nil {
		t.Error(err)
	}
}

func TestParseSearchKey(t *testing.T) {
	five := 5
	for _, p := range []SearchPayload{{IMDbID: "tt0111161"}, {IMDbID: "tt0903747", Season: &five}} {
		got, err := ParseSearchKey(SearchKey(p.IMDbID, p.Season))
		if err != nil || got.IMDbID != p.IMDbID || fmtp(got.Season) != fmtp(p.Season) {
			t.Errorf("round trip %+v: %+v, %v", p, got, err)
		}
	}
	for _, bad := range []string{"", "x", "tt1:x", "tt1:-1", "kitsu:1"} {
		if _, err := ParseSearchKey(bad); err == nil {
			t.Errorf("ParseSearchKey(%q) accepted", bad)
		}
	}
}
