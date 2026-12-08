//go:build integration

package match

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

type fakeTitles struct {
	titles map[string]*meta.Title
	gets   int
}

func (f *fakeTitles) Get(_ context.Context, id, _ string) (*meta.Title, error) {
	f.gets++
	if t, ok := f.titles[id]; ok {
		return t, nil
	}
	return nil, meta.ErrNotFound
}

func (f *fakeTitles) Search(_ context.Context, q, kind string) ([]meta.Hit, error) {
	var out []meta.Hit // map order is random; tests must not depend on it
	for _, id := range []string{"tt0290978", "tt0386676", "tt15239678"} {
		t := f.titles[id]
		// Like Cinemeta, extra words in the query ("The Office US") still find the title.
		if n := Normalize(t.Name); t.Kind == kind && (n == Normalize(q) || strings.HasPrefix(Normalize(q), n+" ")) {
			out = append(out, meta.Hit{IMDbID: id, Kind: kind, Name: t.Name, Year: t.Year})
		}
	}
	return out, nil
}

func TestMatchTorrent(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	ft := &fakeTitles{titles: map[string]*meta.Title{
		"tt0290978":  series("tt0290978", "The Office", 2001, 6, 6), // UK, listed first like a popular hit
		"tt0386676":  series("tt0386676", "The Office", 2005, 6, 22, 23),
		"tt15239678": movie("tt15239678", "Dune: Part Two", 2024),
	}}
	svc := &Service{Store: st, Titles: ft, Log: slog.New(slog.DiscardHandler)}

	put := func(hex, name string, files ...store.File) store.InfoHash {
		h, _ := store.ParseInfoHash(hex)
		if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: name, Files: files}); err != nil {
			t.Fatal(err)
		}
		return h
	}

	// Year picks the US Office over the UK one listed first.
	us := put("1111111111111111111111111111111111111111", "The.Office.US.2005.S03E01.720p.WEB-DL-GRP")
	res, err := svc.MatchTorrent(ctx, us, "")
	if err != nil || res.IMDbID != "tt0386676" || res.Matches != 1 {
		t.Fatalf("US office: %+v %v", res, err)
	}
	got, _ := st.MatchesFor(ctx, "tt0386676", ptr(3), ptr(1), 10)
	if len(got) != 1 || got[0].InfoHash != us {
		t.Errorf("stored match = %+v", got)
	}
	p, err := st.GetParsed(ctx, us)
	if err != nil || p.Title != "The Office US" || p.Group != "GRP" {
		t.Errorf("parsed row = %+v %v", p, err)
	}

	// Hinted movie.
	dune := put("2222222222222222222222222222222222222222", "Dune.Part.Two.2024.2160p.WEB-DL-FLUX")
	if res, err := svc.MatchTorrent(ctx, dune, "tt15239678"); err != nil || res.Matches != 1 {
		t.Fatalf("dune: %+v %v", res, err)
	}

	// A wrong hint replaces the earlier (right) matches with nothing.
	if res, err := svc.MatchTorrent(ctx, dune, "tt0386676"); err != nil || res.Matches != 0 {
		t.Fatalf("wrong hint: %+v %v", res, err)
	}
	if got, _ := st.MatchesFor(ctx, "tt15239678", nil, nil, 10); len(got) != 0 {
		t.Errorf("old matches not replaced: %+v", got)
	}

	// Unknown hint and unsearchable names match nothing, without error.
	if res, err := svc.MatchTorrent(ctx, dune, "tt0000000"); err != nil || res.Matches != 0 {
		t.Errorf("unknown hint: %+v %v", res, err)
	}
	junk := put("3333333333333333333333333333333333333333", "1080p.x264-GRP")
	before := ft.gets
	if res, err := svc.MatchTorrent(ctx, junk, ""); err != nil || res.Matches != 0 || ft.gets != before {
		t.Errorf("junk: %+v %v (gets %d→%d)", res, err, before, ft.gets)
	}
}

func ptr[T any](v T) *T { return &v }
