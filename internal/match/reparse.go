package match

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

// ReparseOptions controls Reparse.
type ReparseOptions struct {
	All         bool // redo every torrent, not just outdated ones
	BatchSize   int  // default 500
	Concurrency int  // default 4; unhinted torrents call Cinemeta
	// Progress, if set, is called after each batch.
	Progress func(ReparseStats)
}

// ReparseStats counts what Reparse did.
type ReparseStats struct {
	Processed, Matched, Unmatched, Failed int64
	Elapsed                               time.Duration
}

// Reparse re-parses and re-matches torrents whose stored parse or match was
// made by an older parse.Version / match.Version (or all, with All). Each
// torrent's best existing match is reused as its hint. A torrent that fails
// (e.g. metadata upstream down) is logged and skipped; it stays outdated, so
// the next run retries it. Stops early, without error, when ctx ends.
func (s *Service) Reparse(ctx context.Context, opt ReparseOptions) (ReparseStats, error) {
	if opt.BatchSize <= 0 {
		opt.BatchSize = 500
	}
	if opt.Concurrency <= 0 {
		opt.Concurrency = 4
	}
	start := time.Now()
	var processed, matched, unmatched, failed atomic.Int64
	stats := func() ReparseStats {
		return ReparseStats{processed.Load(), matched.Load(), unmatched.Load(), failed.Load(), time.Since(start)}
	}

	var cursor store.InfoHash
	for ctx.Err() == nil {
		batch, err := s.Store.StaleTorrents(ctx, cursor, parse.Version, Version, opt.All, opt.BatchSize)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return stats(), err
		}
		if len(batch) == 0 {
			break
		}
		cursor = batch[len(batch)-1].InfoHash

		work := make(chan store.Stale)
		var wg sync.WaitGroup
		for range opt.Concurrency {
			wg.Go(func() {
				for st := range work {
					res, err := s.MatchTorrent(ctx, st.InfoHash, st.Hint)
					processed.Add(1)
					switch {
					case err != nil:
						failed.Add(1)
						if ctx.Err() == nil {
							s.Log.Warn("reparse failed", "infohash", st.InfoHash.String(), "imdb", st.Hint, "err", err)
						}
					case res.Matches > 0:
						matched.Add(1)
					default:
						unmatched.Add(1)
					}
				}
			})
		}
	feed:
		for _, st := range batch {
			select {
			case work <- st:
			case <-ctx.Done():
				break feed
			}
		}
		close(work)
		wg.Wait()
		if opt.Progress != nil {
			opt.Progress(stats())
		}
	}
	return stats(), nil
}
