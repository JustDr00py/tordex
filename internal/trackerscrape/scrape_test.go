package trackerscrape

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPacketEncoding(t *testing.T) {
	got := hex.EncodeToString(connectRequest(0xdeadbeef))
	if want := "0000041727101980" + "00000000" + "deadbeef"; got != want {
		t.Errorf("connect = %s, want %s", got, want)
	}
	h1, h2 := [20]byte{0: 0xaa, 19: 0x01}, [20]byte{0: 0xbb}
	req := scrapeRequest(0x0102030405060708, 7, [][20]byte{h1, h2})
	if len(req) != 16+40 || !bytes.Equal(req[:16], []byte{1, 2, 3, 4, 5, 6, 7, 8, 0, 0, 0, 2, 0, 0, 0, 7}) ||
		!bytes.Equal(req[16:36], h1[:]) || !bytes.Equal(req[36:], h2[:]) {
		t.Errorf("scrape = %x", req)
	}
}

func be(vals ...uint32) []byte {
	b := make([]byte, 4*len(vals))
	for i, v := range vals {
		binary.BigEndian.PutUint32(b[4*i:], v)
	}
	return b
}

func TestParseResponses(t *testing.T) {
	conn := append(be(0, 9), 0, 0, 0, 0, 0, 0, 0, 42)
	if id, err := parseConnect(conn, 9); err != nil || id != 42 {
		t.Errorf("connect: %d %v", id, err)
	}
	if _, err := parseConnect(conn, 8); !errors.Is(err, errMismatch) {
		t.Errorf("wrong tid: %v", err)
	}
	if _, err := parseConnect(be(0, 9), 9); !errors.Is(err, errShort) {
		t.Errorf("short: %v", err)
	}
	st, err := parseScrape(be(2, 5, 10, 100, 3, 0, 1, 0), 5, 3)
	if err != nil || len(st) != 2 || st[0] != (Stats{10, 100, 3}) || st[1] != (Stats{0, 1, 0}) {
		t.Errorf("scrape (2 of 3 answered) = %+v %v", st, err)
	}
	st, _ = parseScrape(be(2, 5, 10, 0, 3, 0xffffffff, 0, 0), 5, 2)
	if len(st) != 1 {
		t.Errorf("negative count kept: %+v", st)
	}
	_, err = parseScrape(append(be(3, 5), "torrent not allowed"...), 5, 1)
	var te TrackerError
	if !errors.As(err, &te) || string(te) != "torrent not allowed" {
		t.Errorf("error action: %v", err)
	}
}

// fakeTracker is a BEP 15 tracker on loopback. Seeders = first byte of the
// hash; it drops the first packet when drop is set, and answers each
// scrape for at most limit hashes when limit > 0.
type fakeTracker struct {
	conn     *net.UDPConn
	drop     atomic.Bool
	connects atomic.Int32
	scrapes  atomic.Int32
	limit    int
	mu       sync.Mutex
	ids      map[uint64]bool
}

func newFake(t *testing.T) *fakeTracker {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeTracker{conn: c, ids: map[uint64]bool{}}
	t.Cleanup(func() { c.Close() })
	go f.serve()
	return f
}

func (f *fakeTracker) url() string {
	return "udp://127.0.0.1:" + strconv.Itoa(f.conn.LocalAddr().(*net.UDPAddr).Port) + "/announce"
}

func (f *fakeTracker) serve() {
	buf := make([]byte, 2048)
	for {
		n, from, err := f.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if f.drop.CompareAndSwap(true, false) {
			continue
		}
		p := buf[:n]
		action, tid := binary.BigEndian.Uint32(p[8:]), binary.BigEndian.Uint32(p[12:])
		switch action {
		case actionConnect:
			f.connects.Add(1)
			id := uint64(1000 + f.connects.Load())
			f.mu.Lock()
			f.ids[id] = true
			f.mu.Unlock()
			// A stray packet first (wrong tid): the client must skip it.
			_, _ = f.conn.WriteToUDP(be(0, tid+1, 0, 0), from)
			_, _ = f.conn.WriteToUDP(append(be(0, tid), binary.BigEndian.AppendUint64(nil, id)...), from)
		case actionScrape:
			f.scrapes.Add(1)
			f.mu.Lock()
			ok := f.ids[binary.BigEndian.Uint64(p)]
			f.mu.Unlock()
			if !ok {
				_, _ = f.conn.WriteToUDP(append(be(3, tid), "bad connection id"...), from)
				continue
			}
			resp := be(2, tid)
			hashes := (n - 16) / 20
			if f.limit > 0 {
				hashes = min(hashes, f.limit)
			}
			for i := range hashes {
				resp = append(resp, be(uint32(p[16+20*i]), 7, 2)...)
			}
			_, _ = f.conn.WriteToUDP(resp, from)
		}
	}
}

func hashes(n int) [][20]byte {
	out := make([][20]byte, n)
	for i := range out {
		out[i][0] = byte(i % 200)
		out[i][1] = byte(i / 200)
	}
	return out
}

func TestScrapeBatchesRetriesAndPartialAnswers(t *testing.T) {
	f := newFake(t)
	f.limit = 50 // answers only 50 of each 70
	tr, err := NewTracker(f.url())
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	tr.Interval, tr.Timeout = 0, 300*time.Millisecond
	f.drop.Store(true) // first packet lost: retried
	st, err := tr.Scrape(context.Background(), hashes(150))
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != 150 || st[149].Seeders != 149 || st[0].Leechers != 2 {
		t.Fatalf("got %d stats, last %+v", len(st), st[len(st)-1])
	}
	// 150 hashes at 50 answered per request: 3 scrapes, one connect reused.
	if f.scrapes.Load() != 3 || f.connects.Load() != 1 {
		t.Errorf("scrapes %d connects %d", f.scrapes.Load(), f.connects.Load())
	}
	if tr.Host() != f.conn.LocalAddr().String() {
		t.Errorf("host = %s", tr.Host())
	}
}

func TestScrapeAllTakesMaxAndReportsErrors(t *testing.T) {
	a, b := newFake(t), newFake(t)
	ta, _ := NewTracker(a.url())
	tb, _ := NewTracker(b.url())
	dead, _ := NewTracker("udp://127.0.0.1:9/announce") // discard port: no answer
	for _, tr := range []*Tracker{ta, tb, dead} {
		tr.Interval, tr.Timeout, tr.Retries = 0, 200*time.Millisecond, 0
		defer tr.Close()
	}
	b.limit = 1 // answers one hash per request: the client asks again for the rest
	hs := hashes(3)
	res, errs := ScrapeAll(context.Background(), []*Tracker{ta, tb, dead}, hs)
	if len(res) != 3 || res[hs[2]].Seeders != 2 || res[hs[0]].Answered != 2 || res[hs[1]].Answered != 2 {
		t.Errorf("results = %+v", res)
	}
	if errs[ta.Host()] != nil || errs[dead.Host()] == nil {
		t.Errorf("errs = %v", errs)
	}
	if got := Trackers([]string{"udp://a:1/announce", "http://b/announce", "udp://nope"}); len(got) != 1 {
		t.Errorf("Trackers kept %d", len(got))
	}
}
