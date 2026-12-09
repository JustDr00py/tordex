//go:build integration

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store/storetest"
)

func TestStats(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	if _, err := st.Pool.Exec(ctx, `INSERT INTO jobs (kind) VALUES ('search'), ('search');
		INSERT INTO jobs (kind, locked_until) VALUES ('kitsu', now() + interval '1 minute');
		INSERT INTO jobs (kind, failed_at) VALUES ('kitsu', now())`); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSource(ctx, "dmm", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	s, err := st.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, j := range s.Jobs {
		got[j.Kind+"/"+j.State] = j.Count
	}
	if got["search/pending"] != 2 || got["kitsu/running"] != 1 || got["kitsu/failed"] != 1 {
		t.Errorf("jobs = %v", got)
	}
	if len(s.Sources) != 1 || s.Sources[0].Source != "dmm" || !s.Sources[0].Healthy || s.Sources[0].LastOK == nil {
		t.Errorf("sources = %+v", s.Sources)
	}
}
