//go:build integration

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

func TestTorrentsNeedingFiles(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	hash := func(b byte) store.InfoHash { return store.InfoHash{b} }
	two, three := 2, 3
	add := func(b byte, seeds int, m store.Match) {
		h := hash(b)
		if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: "x", Sources: []string{"dmm"}}); err != nil {
			t.Fatal(err)
		}
		_ = st.UpdateSeeds(ctx, h, seeds, 0, time.Now())
		_ = st.SaveParsed(ctx, h, store.Parsed{ParserVersion: 1})
		if err := st.ReplaceMatches(ctx, h, []store.Match{m}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, 5, store.Match{FileIdx: -1, IMDbID: "tt1", Season: &two, Confidence: 0.8})    // pack
	add(2, 50, store.Match{FileIdx: -1, IMDbID: "tt2", Season: &three, Confidence: 0.8}) // pack, more seeds
	add(3, 99, store.Match{FileIdx: -1, IMDbID: "tt3", Confidence: 0.9})                 // movie: not needed
	add(4, 99, store.Match{FileIdx: -1, IMDbID: "tt4", Season: &two, Episode: &two, Confidence: 0.9})
	_ = st.AddRequests(ctx, time.Now(), map[string]int{"tt1:2": 3}) // requested season first

	now := time.Now()
	got, err := st.TorrentsNeedingFiles(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].InfoHash != hash(1) || got[0].Hint != "tt1" || got[1].InfoHash != hash(2) {
		t.Fatalf("needing files = %+v", got)
	}

	// A failure waits 6 h, then 12 h; after the max attempts it's dropped.
	_ = st.FileFetchFailed(ctx, hash(2), now, "timeout")
	if got, _ := st.TorrentsNeedingFiles(ctx, now.Add(5*time.Hour), 10); len(got) != 1 {
		t.Errorf("after failure: %+v", got)
	}
	if got, _ := st.TorrentsNeedingFiles(ctx, now.Add(7*time.Hour), 10); len(got) != 2 {
		t.Errorf("after 6 h: %+v", got)
	}
	_ = st.FileFetchFailed(ctx, hash(2), now, "timeout")
	if got, _ := st.TorrentsNeedingFiles(ctx, now.Add(7*time.Hour), 10); len(got) != 1 {
		t.Errorf("second backoff not applied: %+v", got)
	}
	for range store.FileFetchMaxAttempts {
		_ = st.FileFetchFailed(ctx, hash(2), now, "timeout")
	}
	if got, _ := st.TorrentsNeedingFiles(ctx, now.Add(1000*time.Hour), 10); len(got) != 1 {
		t.Errorf("not given up: %+v", got)
	}

	// Storing files removes it from the list and its attempts.
	if err := st.SetFiles(ctx, hash(1), []store.File{{Idx: 0, Path: "x/S02E01.mkv", Size: 1}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.TorrentsNeedingFiles(ctx, now, 10); len(got) != 0 {
		t.Errorf("after SetFiles: %+v", got)
	}
	tor, _ := st.GetTorrent(ctx, hash(1))
	if len(tor.Files) != 1 || tor.Name != "x" {
		t.Errorf("stored = %+v", tor)
	}
}
