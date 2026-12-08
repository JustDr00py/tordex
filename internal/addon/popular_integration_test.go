//go:build integration

package addon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/jobs"
	"github.com/tordex/tordex/internal/store/storetest"
)

func TestRequestCountingAndPopularRefresh(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	q := jobs.NewQueue(st.Pool)
	log := slog.New(slog.DiscardHandler)
	counter := &RequestCounter{Store: st, Log: log}
	s := &Server{PublicURL: "http://x", Version: "dev", Log: log, Store: st, Requests: counter}
	mux := http.NewServeMux()
	s.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	get := func(path string) {
		resp, err := http.Get(srv.URL + "/" + Config{}.Encode() + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}

	// Cache hits count too; episodes of one season share a key.
	for range 3 {
		get("/stream/movie/tt0000001.json")
	}
	get("/stream/series/tt0000002:1:1.json")
	get("/stream/series/tt0000002:1:2.json")
	get("/stream/movie/tt0000003.json")
	get("/stream/movie/ttjunk.json") // rejected, not counted
	if err := counter.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	get("/stream/movie/tt0000003.json") // second flush adds to the same day
	if err := counter.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	rows, _ := st.Pool.Query(ctx, `SELECT key, count FROM title_requests`)
	for rows.Next() {
		var k string
		var n int
		_ = rows.Scan(&k, &n)
		counts[k] = n
	}
	want := map[string]int{"tt0000001": 3, "tt0000002:1": 2, "tt0000003": 2}
	if len(counts) != len(want) {
		t.Fatalf("counts = %v, want %v", counts, want)
	}
	for k, n := range want {
		if counts[k] != n {
			t.Errorf("count[%s] = %d, want %d (all %v)", k, counts[k], n, counts)
		}
	}

	// tt0000003 was searched recently: fresh. An old row gets pruned.
	_ = st.PutSearch(ctx, "tt0000003", time.Now(), 4)
	_ = st.PutSearch(ctx, "tt0000001", time.Now().Add(-13*time.Hour), 4)
	_, _ = st.Pool.Exec(ctx, `INSERT INTO title_requests VALUES ('tt0000009', current_date - 30, 99)`)

	p := &PopularRefresher{Store: st, Jobs: q, Log: log, Top: 2, Window: DefaultRefreshWindow,
		MaxAge: DefaultRefreshMaxAge, Every: time.Hour}
	n, err := p.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Top 2 by requests: tt0000001 (3, stale) and a tie at 2 broken by key:
	// tt0000002:1 (never searched) beats tt0000003. Both are queued.
	if n != 2 {
		t.Fatalf("queued %d, want 2", n)
	}
	var keys []string
	var payloads []SearchPayload
	rows, _ = st.Pool.Query(ctx, `SELECT dedupe_key, payload FROM jobs WHERE kind = 'search' ORDER BY run_at`)
	for rows.Next() {
		var k string
		var raw []byte
		_ = rows.Scan(&k, &raw)
		var sp SearchPayload
		_ = json.Unmarshal(raw, &sp)
		keys, payloads = append(keys, k), append(payloads, sp)
	}
	if !slices.Equal(keys, []string{"tt0000001", "tt0000002:1"}) {
		t.Errorf("queued keys in run order = %v", keys)
	}
	if len(payloads) == 2 && (payloads[1].Season == nil || *payloads[1].Season != 1) {
		t.Errorf("season payload = %+v", payloads[1])
	}
	var old int
	_ = st.Pool.QueryRow(ctx, `SELECT count(*) FROM title_requests WHERE key = 'tt0000009'`).Scan(&old)
	if old != 0 {
		t.Error("old request counts not pruned")
	}
	// Running again queues nothing new (deduplicated).
	if n, _ := p.RunOnce(ctx); n != 0 {
		t.Errorf("second run queued %d", n)
	}
}

func TestRequestCounterBounded(t *testing.T) {
	c := &RequestCounter{}
	for i := range maxCountedKeys + 10 {
		c.Add(SearchKey("tt"+string(rune('0'+i%10))+time.Duration(i).String(), nil))
	}
	c.Add(SearchKey("tt00", nil))
	if len(c.counts) != maxCountedKeys {
		t.Errorf("counter holds %d keys", len(c.counts))
	}
}
