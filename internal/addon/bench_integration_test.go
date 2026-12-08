//go:build integration

package addon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store/storetest"
)

// TestStreamLatency checks the TDD goal: p95 < 50 ms for /stream with 100k
// torrents, response cache off. Opt-in: TORDEX_BENCH=1 make test-integration.
func TestStreamLatency(t *testing.T) {
	if os.Getenv("TORDEX_BENCH") == "" {
		t.Skip("set TORDEX_BENCH=1 to run the latency benchmark")
	}
	ctx := context.Background()
	st := storetest.New(t)

	const torrents, titles = 100_000, 5_000
	start := time.Now()
	// Titles 0-2499 are movies, 2500-4999 series (3 seasons x 7 episodes).
	// The first 2000 torrents are also matched to a hot title, tt0000001.
	seed := []string{
		fmt.Sprintf(`INSERT INTO torrents (infohash, name, size, seeders, sources)
			SELECT decode(lpad(to_hex(i), 40, '0'), 'hex'), 'Title.' || (i %% %[2]d) || '.2020.1080p.WEB-DL.x264-GRP',
			       1000000000 + i, i %% 700, '{dmm}'
			FROM generate_series(1, %[1]d) i`, torrents, titles),
		`INSERT INTO parsed (infohash, title, year, resolution, quality, codec, languages, grp, parser_version, matcher_version)
			SELECT infohash, 'Title', 2020, (ARRAY['2160p','1080p','720p','480p'])[1 + get_byte(infohash, 19) % 4],
			       (ARRAY['REMUX','BluRay','WEB-DL','WEBRip','HDTV','CAM'])[1 + get_byte(infohash, 18) % 6],
			       'AVC', '{en}', 'GRP', 1, 1
			FROM torrents`,
		fmt.Sprintf(`INSERT INTO matches (infohash, file_idx, imdb_id, season, episode, confidence, matcher_version)
			SELECT decode(lpad(to_hex(i), 40, '0'), 'hex'), -1, 'tt' || (1000000 + i %% %[2]d),
			       CASE WHEN i %% %[2]d >= %[2]d / 2 THEN 1 + (i / %[2]d) %% 3 END,
			       CASE WHEN i %% %[2]d >= %[2]d / 2 THEN 1 + (i / (%[2]d * 3)) %% 7 END,
			       0.6 + (i %% 40) / 100.0, 1
			FROM generate_series(1, %[1]d) i`, torrents, titles),
		`INSERT INTO matches (infohash, file_idx, imdb_id, confidence, matcher_version)
			SELECT decode(lpad(to_hex(i), 40, '0'), 'hex'), -1, 'tt0000001', 0.9, 1 FROM generate_series(1, 2000) i`,
		`ANALYZE`,
	}
	for _, q := range seed {
		if _, err := st.Pool.Exec(ctx, q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Logf("seeded %d torrents in %s", torrents, time.Since(start).Round(time.Millisecond))

	var plan strings.Builder
	rows, _ := st.Pool.Query(ctx, `EXPLAIN SELECT 1 FROM matches WHERE imdb_id = 'tt1000042' AND season IS NULL AND episode IS NULL`)
	for rows.Next() {
		var line string
		_ = rows.Scan(&line)
		plan.WriteString(line + "\n")
	}
	if !strings.Contains(plan.String(), "matches_lookup_ordered") {
		t.Errorf("lookup does not use matches_lookup_ordered:\n%s", plan.String())
	}

	s := &Server{PublicURL: "http://x", Version: "dev", Log: slog.New(slog.DiscardHandler), Store: st, Trackers: []string{"udp://t:1/announce"}, noCache: true}
	mux := http.NewServeMux()
	s.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cfg := Config{}.Encode()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 16}}

	url := func(r *rand.Rand) (kind, u string) {
		switch n := r.IntN(10); {
		case n == 0:
			return "hot", "/stream/movie/tt0000001.json" // 2000 matches, capped at 200
		case n < 5:
			return "movie", fmt.Sprintf("/stream/movie/tt%d.json", 1000000+r.IntN(titles/2))
		default:
			return "episode", fmt.Sprintf("/stream/series/tt%d:%d:%d.json", 1000000+titles/2+r.IntN(titles/2), 1+r.IntN(3), 1+r.IntN(7))
		}
	}
	byKind := map[string][]time.Duration{}
	run := func(workers, perWorker int) []time.Duration {
		var mu sync.Mutex
		var lat []time.Duration
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() {
				r := rand.New(rand.NewPCG(uint64(w), 42))
				for range perWorker {
					kind, path := url(r)
					u := srv.URL + "/" + cfg + path
					t0 := time.Now()
					resp, err := client.Get(u)
					if err != nil {
						t.Error(err)
						return
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					d := time.Since(t0)
					if resp.StatusCode != 200 {
						t.Errorf("%s: %d", u, resp.StatusCode)
					}
					mu.Lock()
					lat = append(lat, d)
					byKind[kind] = append(byKind[kind], d)
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		slices.Sort(lat)
		return lat
	}
	pct := func(l []time.Duration, p float64) time.Duration { return l[int(float64(len(l)-1)*p)] }

	run(4, 50) // warm up connections and Postgres buffers
	clear(byKind)
	for _, c := range []struct{ workers, each int }{{1, 1000}, {8, 250}} {
		lat := run(c.workers, c.each)
		p95 := pct(lat, 0.95)
		t.Logf("concurrency %d: n=%d p50=%s p95=%s p99=%s max=%s", c.workers, len(lat),
			pct(lat, 0.5).Round(10*time.Microsecond), p95.Round(10*time.Microsecond),
			pct(lat, 0.99).Round(10*time.Microsecond), lat[len(lat)-1].Round(10*time.Microsecond))
		for _, k := range []string{"movie", "episode", "hot"} {
			l := byKind[k]
			slices.Sort(l)
			t.Logf("    %-8s n=%d p50=%s p95=%s", k, len(l), pct(l, 0.5).Round(10*time.Microsecond), pct(l, 0.95).Round(10*time.Microsecond))
		}
		clear(byKind)
		if p95 > 50*time.Millisecond {
			t.Errorf("concurrency %d: p95 %s exceeds 50ms", c.workers, p95)
		}
	}
}
