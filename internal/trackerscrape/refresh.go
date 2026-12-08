package trackerscrape

import (
	"context"
	"log/slog"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// Refresh defaults (TDD §7: every 30 min, recently requested first).
const (
	DefaultHotAge   = 6 * time.Hour      // requested titles: refresh after
	DefaultColdAge  = 7 * 24 * time.Hour // other matched torrents
	DefaultMaxRun   = 20_000             // torrents per run
	RequestedWindow = 7 * 24 * time.Hour
	chunk           = MaxPerScrape * 10 // hashes per ScrapeAll call (and DB write)
)

// Store is what Refresher needs from store.Store.
type Store interface {
	SeedsDue(ctx context.Context, requestedSince, hotBefore, coldBefore time.Time, limit int) ([]store.InfoHash, error)
	UpdateSeedsBatch(ctx context.Context, counts []store.SeedCount, at time.Time) error
	RecordSource(ctx context.Context, source string, ok bool, at time.Time) error
}

// Refresher updates seeder counts of due torrents from trackers.
type Refresher struct {
	Store    Store
	Trackers []*Tracker
	Log      *slog.Logger
	HotAge   time.Duration
	ColdAge  time.Duration
	MaxRun   int
}

// RunStats counts one Run.
type RunStats struct {
	Due, Updated int
}

// Run refreshes up to MaxRun due torrents.
func (r *Refresher) Run(ctx context.Context) (RunStats, error) {
	var st RunStats
	if len(r.Trackers) == 0 {
		return st, nil
	}
	now := time.Now()
	due, err := r.Store.SeedsDue(ctx, now.Add(-RequestedWindow), now.Add(-r.HotAge), now.Add(-r.ColdAge), r.MaxRun)
	if err != nil {
		return st, err
	}
	st.Due = len(due)
	health := map[string]bool{}
	for len(due) > 0 && ctx.Err() == nil {
		n := min(len(due), chunk)
		hashes := make([][20]byte, n)
		for i, h := range due[:n] {
			hashes[i] = h
		}
		due = due[n:]
		res, errs := ScrapeAll(ctx, r.Trackers, hashes)
		for host, err := range errs {
			if err != nil && ctx.Err() == nil {
				r.Log.Debug("tracker scrape failed", "tracker", host, "err", err)
			}
			health[host] = health[host] || err == nil
		}
		counts := make([]store.SeedCount, 0, len(res))
		for h, s := range res {
			counts = append(counts, store.SeedCount{InfoHash: h, Seeders: s.Seeders, Leechers: s.Leechers})
		}
		if err := r.Store.UpdateSeedsBatch(ctx, counts, time.Now()); err != nil {
			return st, err
		}
		st.Updated += len(counts)
	}
	if ctx.Err() == nil {
		for host, ok := range health {
			if err := r.Store.RecordSource(ctx, "tracker:"+host, ok, time.Now()); err != nil {
				r.Log.Warn("record tracker health", "err", err)
			}
		}
	}
	return st, ctx.Err()
}
