package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tordex/tordex/internal/addon"
	"github.com/tordex/tordex/internal/jobs"
	"github.com/tordex/tordex/internal/meta"
)

// jobHandlers returns the background job handlers this process runs.
func jobHandlers(ms *meta.Service) map[string]jobs.Handler {
	return map[string]jobs.Handler{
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
}
