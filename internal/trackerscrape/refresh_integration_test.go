//go:build integration

package trackerscrape

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

func TestRefresh(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	now := time.Now()
	add := func(b byte, imdb string, seedsAt *time.Time) store.InfoHash {
		h := store.InfoHash{b}
		_, _ = st.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: "x", Sources: []string{"dmm"}})
		if imdb != "" {
			_ = st.ReplaceMatches(ctx, h, []store.Match{{FileIdx: -1, IMDbID: imdb, Confidence: 0.9}})
		}
		if seedsAt != nil {
			_ = st.UpdateSeeds(ctx, h, 1, 1, *seedsAt)
		}
		return h
	}
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	hotStale := add(10, "tt1", ago(7*time.Hour))
	hotFresh := add(11, "tt1", ago(time.Hour))
	coldNever := add(20, "tt2", nil)
	coldOld := add(21, "tt2", ago(8*24*time.Hour))
	add(22, "tt2", ago(2*24*time.Hour)) // cold but recent: not due
	add(30, "", nil)                    // unmatched: never scraped
	_ = st.AddRequests(ctx, now, map[string]int{"tt1": 4})

	due, err := st.SeedsDue(ctx, now.Add(-RequestedWindow), now.Add(-DefaultHotAge), now.Add(-DefaultColdAge), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.InfoHash{hotStale, coldNever, coldOld}
	if len(due) != len(want) {
		t.Fatalf("due = %v", due)
	}
	for i := range want {
		if due[i] != want[i] {
			t.Errorf("due[%d] = %x, want %x", i, due[i][:1], want[i][:1])
		}
	}
	_ = hotFresh

	f := newFake(t)
	tr, _ := NewTracker(f.url())
	tr.Interval = 0
	defer tr.Close()
	r := &Refresher{Store: st, Trackers: []*Tracker{tr}, Log: slog.New(slog.DiscardHandler),
		HotAge: DefaultHotAge, ColdAge: DefaultColdAge, MaxRun: 2}
	rs, err := r.Run(ctx)
	if err != nil || rs != (RunStats{Due: 2, Updated: 2}) {
		t.Fatalf("run = %+v, %v", rs, err)
	}
	got, _ := st.GetTorrent(ctx, hotStale)
	if got.Seeders == nil || *got.Seeders != 10 || got.Leechers == nil || *got.Leechers != 2 || time.Since(*got.SeedsAt) > time.Minute {
		t.Errorf("hot torrent after refresh: %+v", got)
	}
	// The rest is picked up by the next run.
	if rs, _ := r.Run(ctx); rs.Updated != 1 {
		t.Errorf("second run = %+v", rs)
	}
	var healthy bool
	_ = st.Pool.QueryRow(ctx, `SELECT healthy FROM source_state WHERE source = $1`, "tracker:"+tr.Host()).Scan(&healthy)
	if !healthy {
		t.Error("tracker health not recorded")
	}
}
