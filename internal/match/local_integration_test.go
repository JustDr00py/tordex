//go:build integration

package match

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

func TestParsePendingAndMatchTitle(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	dune2 := movie("tt15239678", "Dune: Part Two", 2024)
	dune2.Aliases = []string{"Dune: Deuxième partie"}
	ft := &fakeTitles{titles: map[string]*meta.Title{
		"tt15239678": dune2,
		"tt0386676":  series("tt0386676", "The Office", 2005, 6, 22, 23),
	}}
	svc := &Service{Store: st, Titles: ft, Log: slog.New(slog.DiscardHandler)}

	n := 0
	put := func(name string, files ...store.File) store.InfoHash {
		n++
		h := store.InfoHash{byte(n)}
		if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: name, Sources: []string{"dmm"}, Files: files}); err != nil {
			t.Fatal(err)
		}
		return h
	}
	exact := put("Dune.Part.Two.2024.2160p.WEB-DL.DV.HDR-GRP")
	alias := put("Dune.Deuxieme.Partie.2024.FRENCH.1080p.WEB")
	fuzzy := put("Dune Part 2 2024 1080p BluRay x264") // "part 2" vs "part two": not similar enough to score
	wrongYear := put("Dune.Part.Two.1999.720p")        // trigram finds it; the year rejects it
	other := put("Oppenheimer.2023.1080p.BluRay")
	officePack := put("The.Office.US.S02.1080p.WEB-DL",
		store.File{Idx: 0, Path: "The.Office.US.S02/The.Office.US.S02E01.mkv", Size: 500 << 20},
		store.File{Idx: 1, Path: "The.Office.US.S02/The.Office.US.S02E02.mkv", Size: 500 << 20})
	// Already matched by this matcher version (e.g. hinted by Torznab): untouched.
	hinted := put("Dune.Part.Two.2024.720p.HDTV")
	_ = st.SaveParsed(ctx, hinted, ToStore(parse.Parse("Dune.Part.Two.2024.720p.HDTV")))
	_ = st.ReplaceMatches(ctx, hinted, []store.Match{{FileIdx: -1, IMDbID: "tt9999999", Confidence: 0.9}})
	_ = st.MarkMatched(ctx, hinted, Version)

	parsed, err := svc.ParsePending(ctx, 3) // small batches: paging works
	if err != nil || parsed != 6 {
		t.Fatalf("ParsePending = %d, %v", parsed, err)
	}
	if again, _ := svc.ParsePending(ctx, 3); again != 0 {
		t.Errorf("second ParsePending parsed %d", again)
	}

	ts, err := svc.MatchTitle(ctx, "tt15239678")
	if err != nil {
		t.Fatal(err)
	}
	if ts.Matched != 2 || ts.Candidates < 3 {
		t.Errorf("Dune stats = %+v", ts)
	}
	ids := func(h store.InfoHash) string {
		var out []string
		rows, _ := st.Pool.Query(ctx, `SELECT imdb_id FROM matches WHERE infohash = $1`, h[:])
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return strings.Join(out, ",")
	}
	for h, want := range map[store.InfoHash]string{exact: "tt15239678", alias: "tt15239678", fuzzy: "", wrongYear: "", other: "", hinted: "tt9999999"} {
		if got := ids(h); got != want {
			t.Errorf("torrent %d matched %q, want %q", h[0], got, want)
		}
	}
	// Unmatched candidates stay in the background backlog.
	stale, _ := st.StaleTorrents(ctx, store.InfoHash{}, 1, Version, false, 100)
	if len(stale) != 4 {
		t.Errorf("backlog = %d torrents, want 4 (fuzzy, wrong year, other, office)", len(stale))
	}

	// A series pack matches per episode file.
	if ts, _ := svc.MatchTitle(ctx, "tt0386676"); ts.Matched != 1 {
		t.Errorf("Office stats = %+v", ts)
	}
	var eps int
	_ = st.Pool.QueryRow(ctx, `SELECT count(*) FROM matches WHERE infohash = $1 AND episode IS NOT NULL`, officePack[:]).Scan(&eps)
	if eps != 2 {
		t.Errorf("office pack episode rows = %d", eps)
	}
	// Unknown titles are not an error.
	if ts, err := svc.MatchTitle(ctx, "tt0000000"); err != nil || ts.Candidates != 0 {
		t.Errorf("unknown title: %+v %v", ts, err)
	}
}
