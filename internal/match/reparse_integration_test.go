//go:build integration

package match

import (
	"context"
	"log/slog"
	"testing"

	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

func TestReparse(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	ft := &fakeTitles{titles: map[string]*meta.Title{
		"tt0290978":  series("tt0290978", "The Office", 2001, 6, 6),
		"tt0386676":  series("tt0386676", "The Office", 2005, 6, 22, 23),
		"tt15239678": movie("tt15239678", "Dune: Part Two", 2024),
	}}
	svc := &Service{Store: st, Titles: ft, Log: slog.New(slog.DiscardHandler)}

	hashes := map[string]store.InfoHash{}
	for i, n := range []string{
		"The.Office.US.2005.S03E01.720p.WEB-DL-GRP", // found by search
		"Dune.Part.Two.2024.2160p.WEB-DL-FLUX",      // found by search
		"Some.Unknown.Thing.2019.1080p",             // matches nothing
		"Another.Unknown.2020.1080p",
		"Third.Unknown.2021.1080p",
	} {
		var h store.InfoHash
		h[19] = byte(i + 1)
		hashes[n] = h
		if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: n}); err != nil {
			t.Fatal(err)
		}
	}

	// First run: everything is new. Small batches exercise the cursor.
	var batches int
	s1, err := svc.Reparse(ctx, ReparseOptions{BatchSize: 2, Concurrency: 3, Progress: func(ReparseStats) { batches++ }})
	if err != nil || s1.Processed != 5 || s1.Matched != 2 || s1.Unmatched != 3 || s1.Failed != 0 || batches != 3 {
		t.Fatalf("first run: %+v %v, %d batches", s1, err, batches)
	}

	// Second run: nothing is outdated, including the unmatched torrents.
	if s2, err := svc.Reparse(ctx, ReparseOptions{}); err != nil || s2.Processed != 0 {
		t.Fatalf("second run: %+v %v", s2, err)
	}

	// A matcher version bump (simulated by aging rows) redoes the torrent,
	// reusing its existing match as the hint: no search is needed.
	dune := hashes["Dune.Part.Two.2024.2160p.WEB-DL-FLUX"]
	if _, err := st.Pool.Exec(ctx, `UPDATE parsed SET matcher_version = 0 WHERE infohash = $1`, dune[:]); err != nil {
		t.Fatal(err)
	}
	stale, err := st.StaleTorrents(ctx, store.InfoHash{}, parse.Version, Version, false, 10)
	if err != nil || len(stale) != 1 || stale[0].InfoHash != dune || stale[0].Hint != "tt15239678" {
		t.Fatalf("stale = %+v %v", stale, err)
	}
	if s3, err := svc.Reparse(ctx, ReparseOptions{}); err != nil || s3.Processed != 1 || s3.Matched != 1 {
		t.Fatalf("version bump run: %+v %v", s3, err)
	}

	// -all redoes everything.
	if s4, err := svc.Reparse(ctx, ReparseOptions{All: true}); err != nil || s4.Processed != 5 {
		t.Fatalf("all: %+v %v", s4, err)
	}

	// A cancelled context stops quietly.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.Reparse(cctx, ReparseOptions{All: true}); err != nil {
		t.Errorf("cancelled run returned %v", err)
	}
}
