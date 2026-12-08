package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tordex/tordex/internal/addon"
	"github.com/tordex/tordex/internal/ingest/dmm"
	"github.com/tordex/tordex/internal/ingest/torznab"
	"github.com/tordex/tordex/internal/jobs"
	"github.com/tordex/tordex/internal/match"
	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/store"
)

// Job kinds run by the ingest role (the addon's are in package addon).
const (
	JobDMMImport    = "dmm-import"
	JobMatchPending = "match-pending"
)

// jobHandlers returns the background job handlers this process runs. tz is
// nil when no Torznab source is configured, dmmImp when DMM is disabled.
func jobHandlers(db *store.Store, queue *jobs.Queue, ms *meta.Service, matcher *match.Service, tz *torznab.Client, dmmImp *dmm.Importer, log *slog.Logger) map[string]jobs.Handler {
	h := map[string]jobs.Handler{
		// Parse and match torrents stored without matching (DMM, later DHT),
		// and any parsed by an older version.
		JobMatchPending: func(ctx context.Context, _ jobs.Job) error {
			st, err := matcher.Reparse(ctx, match.ReparseOptions{Concurrency: 2})
			log.Info("match backlog pass done", "processed", st.Processed, "matched", st.Matched,
				"unmatched", st.Unmatched, "failed", st.Failed, "elapsed", st.Elapsed.Round(time.Second).String())
			return err
		},
		// Cache the Kitsu → IMDb mapping requested by the addon.
		addon.JobKitsu: func(ctx context.Context, j jobs.Job) error {
			var p struct {
				KitsuID int `json:"kitsu_id"`
			}
			if err := json.Unmarshal(j.Payload, &p); err != nil || p.KitsuID <= 0 {
				return jobs.Permanent(fmt.Errorf("bad payload %s", j.Payload))
			}
			_, err := ms.Kitsu(ctx, p.KitsuID)
			if errors.Is(err, meta.ErrNotFound) {
				return nil // nothing to map; the addon keeps returning no streams
			}
			return err
		},
	}
	if dmmImp != nil {
		// Import new DMM hashlists; their torrents are matched by the backlog job.
		h[JobDMMImport] = func(ctx context.Context, _ jobs.Job) error {
			st, err := dmmImp.Run(ctx, 0)
			log.Info("dmm import done", "lists", st.Lists, "torrents", st.Torrents, "new", st.New,
				"unreadable", st.Bad, "remaining", st.Remaining)
			if st.New > 0 {
				if _, _, qerr := queue.Enqueue(ctx, jobs.NewJob{Kind: JobMatchPending, DedupeKey: "all"}); qerr != nil {
					log.Warn("enqueue match backlog", "err", qerr)
				}
			}
			return err
		}
	}
	if tz != nil {
		// Search Prowlarr for a title, store and match the results.
		h[addon.JobSearch] = func(ctx context.Context, j jobs.Job) error {
			var p addon.SearchPayload
			if err := json.Unmarshal(j.Payload, &p); err != nil || p.IMDbID == "" {
				return jobs.Permanent(fmt.Errorf("bad payload %s", j.Payload))
			}
			q := torznab.Query{IMDbID: p.IMDbID}
			if p.Season != nil {
				q.Season = *p.Season
			}
			results, err := tz.Search(ctx, q)
			if err != nil {
				return err // retried with backoff
			}
			st := torznab.Ingest(ctx, db, matcher, log, results, p.IMDbID)
			log.Info("search done", "imdb", p.IMDbID, "season", q.Season, "results", st.Results,
				"new", st.New, "matched", st.Matched, "failed", st.Failed)
			return db.PutSearch(ctx, addon.SearchKey(p.IMDbID, p.Season), time.Now(), st.Matched)
		}
	}
	return h
}

// every enqueues a deduplicated job now and then every interval until ctx
// ends. Several instances may do this; the queue keeps one job pending.
func every(ctx context.Context, q *jobs.Queue, wake func(), interval time.Duration, j jobs.NewJob, log *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, inserted, err := q.Enqueue(ctx, j); err != nil && ctx.Err() == nil {
			log.Warn("schedule job", "kind", j.Kind, "err", err)
		} else if inserted {
			wake()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
