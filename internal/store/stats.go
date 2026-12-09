package store

import (
	"context"
	"fmt"
	"time"
)

// JobCount is the number of jobs of a kind in a state.
type JobCount struct {
	Kind, State string // State: pending (due or scheduled), running, failed
	Count       int
}

// SourceHealth is one source_state row.
type SourceHealth struct {
	Source    string
	Healthy   bool
	FailCount int
	LastOK    *time.Time
}

// Stats are cheap database gauges for /metrics.
type Stats struct {
	Jobs     []JobCount
	Sources  []SourceHealth
	Torrents int64 // planner estimate (no count(*) on a big table)
	Matches  int64 // planner estimate
}

// Stats reads the gauges.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	rows, err := s.Pool.Query(ctx, `
		SELECT kind,
		       CASE WHEN failed_at IS NOT NULL THEN 'failed'
		            WHEN locked_until > now() THEN 'running'
		            ELSE 'pending' END AS state,
		       count(*)
		FROM jobs GROUP BY 1, 2`)
	if err != nil {
		return st, fmt.Errorf("job stats: %w", err)
	}
	for rows.Next() {
		var j JobCount
		if err := rows.Scan(&j.Kind, &j.State, &j.Count); err != nil {
			rows.Close()
			return st, err
		}
		st.Jobs = append(st.Jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	rows, err = s.Pool.Query(ctx, `SELECT source, healthy, fail_count, last_ok FROM source_state`)
	if err != nil {
		return st, fmt.Errorf("source stats: %w", err)
	}
	for rows.Next() {
		var h SourceHealth
		if err := rows.Scan(&h.Source, &h.Healthy, &h.FailCount, &h.LastOK); err != nil {
			rows.Close()
			return st, err
		}
		st.Sources = append(st.Sources, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	err = s.Pool.QueryRow(ctx, `
		SELECT coalesce(max(reltuples) FILTER (WHERE relname = 'torrents'), 0)::bigint,
		       coalesce(max(reltuples) FILTER (WHERE relname = 'matches'), 0)::bigint
		FROM pg_class WHERE relname IN ('torrents', 'matches') AND relkind = 'r'`).Scan(&st.Torrents, &st.Matches)
	if err != nil {
		return st, fmt.Errorf("table estimates: %w", err)
	}
	return st, nil
}
