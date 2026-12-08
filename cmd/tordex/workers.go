package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tordex/tordex/internal/addon"
	"github.com/tordex/tordex/internal/ingest/torznab"
	"github.com/tordex/tordex/internal/jobs"
	"github.com/tordex/tordex/internal/match"
	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/store"
)

// jobHandlers returns the background job handlers this process runs. tz is
// nil when no Torznab source is configured.
func jobHandlers(db *store.Store, ms *meta.Service, matcher *match.Service, tz *torznab.Client, log *slog.Logger) map[string]jobs.Handler {
	h := map[string]jobs.Handler{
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
