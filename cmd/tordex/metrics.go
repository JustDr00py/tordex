package main

import (
	"context"

	"github.com/tordex/tordex/internal/ingest/torznab"
	"github.com/tordex/tordex/internal/obs"
	"github.com/tordex/tordex/internal/store"
)

// stateCollector reports database and breaker state at scrape time
// (TDD §10): job queue depth, source health, table size estimates and
// Torznab circuit breakers (tz may be nil).
func stateCollector(db *store.Store, tz *torznab.Client) *obs.FuncCollector {
	defs := []obs.GaugeDef{
		{Name: "tordex_jobs", Help: "Jobs by kind and state (pending, running, failed).", Labels: []string{"kind", "state"}},
		{Name: "tordex_source_healthy", Help: "1 if the source's last request succeeded.", Labels: []string{"source"}},
		{Name: "tordex_source_failures", Help: "Consecutive failures of the source.", Labels: []string{"source"}},
		{Name: "tordex_source_last_ok_timestamp_seconds", Help: "Unix time of the source's last success.", Labels: []string{"source"}},
		{Name: "tordex_torrents_estimate", Help: "Stored torrents (planner estimate)."},
		{Name: "tordex_matches_estimate", Help: "Stored matches (planner estimate)."},
		{Name: "tordex_torznab_breaker_open", Help: "1 while an indexer's circuit breaker is open.", Labels: []string{"indexer"}},
	}
	return obs.NewFuncCollector("state", defs, func(ctx context.Context) ([]obs.Sample, error) {
		var out []obs.Sample
		if tz != nil {
			for name, open := range tz.OpenBreakers() {
				out = append(out, obs.Sample{Name: "tordex_torznab_breaker_open", Labels: []string{name}, Value: b2f(open)})
			}
		}
		st, err := db.Stats(ctx)
		if err != nil {
			return out, err
		}
		for _, j := range st.Jobs {
			out = append(out, obs.Sample{Name: "tordex_jobs", Labels: []string{j.Kind, j.State}, Value: float64(j.Count)})
		}
		for _, s := range st.Sources {
			out = append(out,
				obs.Sample{Name: "tordex_source_healthy", Labels: []string{s.Source}, Value: b2f(s.Healthy)},
				obs.Sample{Name: "tordex_source_failures", Labels: []string{s.Source}, Value: float64(s.FailCount)})
			if s.LastOK != nil {
				out = append(out, obs.Sample{Name: "tordex_source_last_ok_timestamp_seconds", Labels: []string{s.Source}, Value: float64(s.LastOK.Unix())})
			}
		}
		out = append(out,
			obs.Sample{Name: "tordex_torrents_estimate", Value: float64(st.Torrents)},
			obs.Sample{Name: "tordex_matches_estimate", Value: float64(st.Matches)})
		return out, nil
	})
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
