package torznab

import (
	"context"
	"log/slog"
	"time"

	"github.com/tordex/tordex/internal/match"
	"github.com/tordex/tordex/internal/store"
)

// Matcher is the part of match.Service ingest uses.
type Matcher interface {
	MatchTorrent(ctx context.Context, h store.InfoHash, hint string) (match.Result, error)
}

// IngestStats counts what Ingest did.
type IngestStats struct {
	Results, New, Matched, Failed int
}

// Ingest stores search results and matches each one, using the searched
// IMDb id as the hint (the indexer claimed it; the matcher checks the name).
// Per-result failures are logged and counted; it never stops early except
// when ctx ends.
func Ingest(ctx context.Context, st *store.Store, m Matcher, log *slog.Logger, results []Result, imdbID string) IngestStats {
	var s IngestStats
	seen := map[store.InfoHash]bool{}
	for _, r := range results {
		if ctx.Err() != nil {
			break
		}
		if seen[r.InfoHash] { // same torrent from two indexers: sources merge below
			if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: r.InfoHash, Name: r.Title, Sources: []string{Source(r.Indexer)}}); err != nil {
				log.Warn("store torrent", "infohash", r.InfoHash.String(), "err", err)
			}
			continue
		}
		seen[r.InfoHash] = true
		s.Results++
		created, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: r.InfoHash, Name: r.Title, Size: r.Size, Sources: []string{Source(r.Indexer)}})
		if err != nil {
			s.Failed++
			log.Warn("store torrent", "infohash", r.InfoHash.String(), "err", err)
			continue
		}
		if created {
			s.New++
		}
		if r.Seeders != nil {
			leech := 0
			if r.Leechers != nil {
				leech = max(*r.Leechers-*r.Seeders, 0)
			}
			if err := st.UpdateSeeds(ctx, r.InfoHash, *r.Seeders, leech, time.Now()); err != nil {
				log.Warn("store seeds", "infohash", r.InfoHash.String(), "err", err)
			}
		}
		res, err := m.MatchTorrent(ctx, r.InfoHash, imdbID)
		if err != nil {
			s.Failed++
			log.Warn("match torrent", "infohash", r.InfoHash.String(), "imdb", imdbID, "err", err)
			continue
		}
		if res.Matches > 0 {
			s.Matched++
		}
	}
	return s
}
