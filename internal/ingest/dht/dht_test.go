package dht

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/tordex/tordex/internal/metafetch"
	"github.com/tordex/tordex/internal/store"
)

func TestKeep(t *testing.T) {
	mb := int64(1 << 20)
	f := func(p string, size int64) store.File { return store.File{Path: p, Size: size} }
	for _, c := range []struct {
		name   string
		files  []store.File
		reason string
	}{
		{"Movie.2020.1080p.BluRay.x264-GRP", []store.File{f("Movie.2020.1080p.mkv", 2000*mb)}, ""},
		{"Show.S01E02.720p.HDTV", []store.File{f("Show.S01E02.720p.mp4", 80*mb)}, ""}, // episodes: ≥ 50 MB
		{"Movie.2020.1080p", []store.File{f("Movie.2020.mp4", 80*mb)}, "small_video"},
		{"Movie.2020.1080p", []store.File{f("Movie.2020.mkv", 900*mb), f("Sample/sample.mkv", 2000*mb)}, ""},
		{"Movie.2020", []store.File{f("Sample/Movie.sample.mkv", 2000*mb)}, "no_video"},
		{"Album - Artist (2020) FLAC", []store.File{f("01.flac", 40*mb), f("cover.jpg", mb)}, "no_video"},
		{"Game.v1.2-CODEX", []store.File{f("setup.exe", 9000*mb), f("trailer.mp4", 300*mb)}, "software_or_archive"},
		{"Ubuntu 24.04 Desktop", []store.File{f("ubuntu-24.04.iso", 5000*mb)}, "software_or_archive"},
		{"1080p", []store.File{f("x.mkv", 2000*mb)}, "no_title"},
	} {
		ok, reason := Keep(c.name, c.files)
		if ok != (c.reason == "") || reason != c.reason {
			t.Errorf("Keep(%q) = %v %q, want %q", c.name, ok, reason, c.reason)
		}
	}
	many := make([]store.File, MaxFiles+1)
	for i := range many {
		many[i] = f("e.mkv", 200*mb)
	}
	if _, r := Keep("Show.Complete.Series", many); r != "too_many_files" {
		t.Errorf("many files: %q", r)
	}
}

func nodeAddr(a *net.UDPAddr) (n krpc.NodeAddr) {
	n.FromUDPAddr(a)
	return n
}

func udp(ip string, port int) *net.UDPAddr { return &net.UDPAddr{IP: net.ParseIP(ip), Port: port} }

func TestFrontierAndSeen(t *testing.T) {
	fr := newFrontier(3)
	for _, a := range []*net.UDPAddr{udp("1.1.1.1", 1), udp("1.1.1.1", 1), udp("10.0.0.1", 5), udp("127.0.0.1", 5), udp("2.2.2.2", 0), udp("2.2.2.2", 2), udp("3.3.3.3", 3), udp("4.4.4.4", 4)} {
		fr.add(a)
	}
	if fr.len() != 3 {
		t.Fatalf("frontier = %d nodes (private, loopback, port 0, duplicates and overflow must be skipped)", fr.len())
	}
	now := time.Now()
	got := map[string]bool{}
	for range 3 {
		got[fr.next(now, time.Minute).String()] = true
	}
	if len(got) != 3 || fr.next(now, time.Minute) != nil {
		t.Errorf("round robin = %v; reserved nodes must not be handed out again", got)
	}
	fr.schedule(udp("1.1.1.1", 1), now.Add(time.Hour))
	fr.drop(udp("2.2.2.2", 2))
	if a := fr.next(now.Add(2*time.Minute), time.Minute); a == nil || a.String() != "3.3.3.3:3" {
		t.Errorf("after schedule/drop: %v", a)
	}

	s := newSeenSet(2)
	h := func(b byte) [20]byte { return [20]byte{b} }
	if !s.add(h(1)) || s.add(h(1)) || !s.add(h(2)) || !s.add(h(3)) {
		t.Error("seen set basic")
	}
	if s.add(h(2)) { // in the previous generation: still seen
		t.Error("previous generation forgotten")
	}
}

// fakeDHT answers sample_infohashes from a table of nodes.
type fakeDHT struct {
	mu      sync.Mutex
	queries map[string]int
	answers map[string]krpc.Return // by node address; missing = no answer
}

func (f *fakeDHT) Query(_ context.Context, addr dht.Addr, q string, in dht.QueryInput) dht.QueryResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := addr.String()
	f.queries[k]++
	if q != "sample_infohashes" {
		return dht.QueryResult{Err: context.Canceled}
	}
	r, ok := f.answers[k]
	if !ok {
		return dht.QueryResult{Err: context.DeadlineExceeded}
	}
	return dht.QueryResult{Reply: krpc.Msg{R: &r}}
}

func (f *fakeDHT) Nodes() []krpc.NodeInfo {
	return []krpc.NodeInfo{{Addr: nodeAddr(udp("1.1.1.1", 1))}}
}

type fakeFetcher map[[20]byte]metafetch.Metadata

func (f fakeFetcher) Fetch(_ context.Context, h store.InfoHash) (metafetch.Metadata, error) {
	if md, ok := f[h]; ok {
		return md, nil
	}
	return metafetch.Metadata{}, metafetch.ErrTimeout
}

type fakeStore struct {
	mu     sync.Mutex
	known  map[[20]byte]bool
	stored []store.Torrent
}

func (s *fakeStore) KnownInfoHashes(_ context.Context, hs [][20]byte) (map[[20]byte]bool, error) {
	out := map[[20]byte]bool{}
	for _, h := range hs {
		if s.known[h] {
			out[h] = true
		}
	}
	return out, nil
}

func (s *fakeStore) UpsertTorrent(_ context.Context, t store.Torrent) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored = append(s.stored, t)
	return true, nil
}

func TestCrawler(t *testing.T) {
	h := func(b byte) [20]byte { return [20]byte{b} }
	interval := int64(3600)
	samples := krpc.CompactInfohashes{h(1), h(2), h(3), h(4)}
	fd := &fakeDHT{queries: map[string]int{}, answers: map[string]krpc.Return{
		// Seed node: supports BEP 51, points to two more nodes.
		"1.1.1.1:1": {Bep51Return: krpc.Bep51Return{Interval: &interval, Samples: &samples},
			Nodes: krpc.CompactIPv4NodeInfo{
				{Addr: nodeAddr(udp("2.2.2.2", 2))},
				{Addr: nodeAddr(udp("3.3.3.3", 3))}}},
		"2.2.2.2:2": {}, // no BEP 51 (no samples field)
		// 3.3.3.3 never answers.
	}}
	mb := int64(1 << 20)
	ff := fakeFetcher{
		h(1): {Name: "Movie.2020.1080p.WEB-DL", Files: []store.File{{Path: "Movie.2020.1080p.mkv", Size: 3000 * mb}}},
		h(2): {Name: "Some.Game-CODEX", Files: []store.File{{Path: "setup.exe", Size: 3000 * mb}}},
		// h(3): times out. h(4): already known.
	}
	fs := &fakeStore{known: map[[20]byte]bool{h(4): true}}
	reg := prometheus.NewRegistry()
	c := &Crawler{DHT: fd, Fetcher: ff, Store: fs, Log: slog.New(slog.DiscardHandler),
		QueryRate: 200, MetadataConcurrency: 2, Metrics: NewMetrics(reg)}
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	_ = c.Run(ctx)

	if len(fs.stored) != 1 || fs.stored[0].InfoHash != h(1) || fs.stored[0].Sources[0] != "dht" || len(fs.stored[0].Files) != 1 {
		t.Errorf("stored = %+v", fs.stored)
	}
	m := c.Metrics
	for name, got := range map[string]float64{
		"samples":           testutil.ToFloat64(m.samples),
		"known":             testutil.ToFloat64(m.known),
		"kept":              testutil.ToFloat64(m.kept),
		"metadata ok":       testutil.ToFloat64(m.metadata.WithLabelValues("ok")),
		"metadata timeout":  testutil.ToFloat64(m.metadata.WithLabelValues("timeout")),
		"rejected software": testutil.ToFloat64(m.rejected.WithLabelValues("software_or_archive")),
		"queries ok":        testutil.ToFloat64(m.queries.WithLabelValues("ok")),
		"queries unsupp":    testutil.ToFloat64(m.queries.WithLabelValues("unsupported")),
	} {
		want := map[string]float64{"samples": 4, "known": 1, "kept": 1, "metadata ok": 2, "metadata timeout": 1,
			"rejected software": 1, "queries ok": 1, "queries unsupp": 1}[name]
		if got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	// The interval is respected: the seed node was asked once in the run,
	// the unsupported one once; the silent one was dropped.
	if fd.queries["1.1.1.1:1"] != 1 || fd.queries["2.2.2.2:2"] != 1 || fd.queries["3.3.3.3:3"] != 1 {
		t.Errorf("queries per node = %v", fd.queries)
	}
	if n, _ := testutil.GatherAndCount(reg, "tordex_dht_kept_total"); n != 1 {
		t.Errorf("metric not registered")
	}
}
