//go:build integration

package torznab

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/tordex/tordex/internal/match"
	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

type fakeMatcher struct{ hints []string }

func (f *fakeMatcher) MatchTorrent(_ context.Context, h store.InfoHash, hint string) (match.Result, error) {
	f.hints = append(f.hints, hint)
	if h.String()[0] == '3' {
		return match.Result{}, errors.New("boom")
	}
	if h.String()[0] == '2' {
		return match.Result{}, nil // no match
	}
	return match.Result{Matches: 1}, nil
}

func TestIngest(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	hash := func(c byte) store.InfoHash {
		h, _ := store.ParseInfoHash(string(slices.Repeat([]byte{c}, 40)))
		return h
	}
	seeds, peers := 40, 50
	results := []Result{
		{Indexer: "A", InfoHash: hash('1'), Title: "Dune.2021.1080p", Size: 2000, Seeders: &seeds, Leechers: &peers},
		{Indexer: "B", InfoHash: hash('1'), Title: "Dune.2021.1080p", Size: 2000},
		{Indexer: "A", InfoHash: hash('2'), Title: "Something.Else"},
		{Indexer: "A", InfoHash: hash('3'), Title: "Broken"},
	}
	m := &fakeMatcher{}
	got := Ingest(ctx, st, m, slog.New(slog.DiscardHandler), results, "tt1160419")
	if got != (IngestStats{Results: 3, New: 3, Matched: 1, Failed: 1}) {
		t.Errorf("stats = %+v", got)
	}
	if len(m.hints) != 3 || m.hints[0] != "tt1160419" {
		t.Errorf("matcher hints = %v", m.hints)
	}
	tor, err := st.GetTorrent(ctx, hash('1'))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(tor.Sources)
	if !slices.Equal(tor.Sources, []string{"torznab:prowlarr/A", "torznab:prowlarr/B"}) {
		t.Errorf("sources = %v", tor.Sources)
	}
	if tor.Seeders == nil || *tor.Seeders != 40 || tor.Leechers == nil || *tor.Leechers != 10 {
		t.Errorf("seeders/leechers = %v/%v, want 40/10", tor.Seeders, tor.Leechers)
	}

	// Re-ingest: nothing new.
	if got := Ingest(ctx, st, m, slog.New(slog.DiscardHandler), results[:1], "tt1160419"); got.New != 0 {
		t.Errorf("re-ingest new = %d", got.New)
	}
}
