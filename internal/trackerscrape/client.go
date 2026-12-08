package trackerscrape

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Defaults. BEP 15 suggests 15 s × 2ⁿ retransmits; a scraper that runs
// every 30 minutes gives up sooner instead.
const (
	DefaultTimeout  = 4 * time.Second
	DefaultRetries  = 2
	connIDLifetime  = 50 * time.Second // valid 60 s at the tracker
	DefaultInterval = 250 * time.Millisecond
)

// Tracker scrapes one UDP tracker. Requests are serialised: one socket, one
// request in flight, spaced by Interval.
type Tracker struct {
	URL      string // udp://host:port/announce
	Timeout  time.Duration
	Retries  int
	Interval time.Duration

	mu       sync.Mutex
	conn     *net.UDPConn
	connID   uint64
	connAt   time.Time
	lastSend time.Time
}

// NewTracker checks the URL and returns a Tracker with defaults.
func NewTracker(rawURL string) (*Tracker, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "udp" || u.Port() == "" {
		return nil, fmt.Errorf("not a udp tracker URL: %q", rawURL)
	}
	return &Tracker{URL: rawURL, Timeout: DefaultTimeout, Retries: DefaultRetries, Interval: DefaultInterval}, nil
}

// Host is the tracker's host:port, used as its source_state name.
func (t *Tracker) Host() string {
	u, _ := url.Parse(t.URL)
	return u.Host
}

// Close releases the socket.
func (t *Tracker) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conn != nil {
		t.conn.Close()
		t.conn = nil
	}
}

// Scrape returns stats for hashes, in order, at most MaxPerScrape per
// request. On error the results so far are returned with it.
func (t *Tracker) Scrape(ctx context.Context, hashes [][20]byte) ([]Stats, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Stats, 0, len(hashes))
	for len(hashes) > 0 {
		n := min(len(hashes), MaxPerScrape)
		st, err := t.scrapeBatch(ctx, hashes[:n])
		out = append(out, st...)
		if err != nil {
			return out, err
		}
		if len(st) < n { // tracker answered for fewer; continue from there
			n = max(len(st), 1)
			if len(st) == 0 {
				return out, errShort
			}
		}
		hashes = hashes[n:]
	}
	return out, nil
}

func (t *Tracker) scrapeBatch(ctx context.Context, hashes [][20]byte) ([]Stats, error) {
	for attempt := 0; ; attempt++ {
		connID, err := t.connect(ctx)
		if err == nil {
			tid := newTID()
			var resp []byte
			resp, err = t.roundTrip(ctx, scrapeRequest(connID, tid, hashes), tid)
			if err == nil {
				return parseScrape(resp, tid, len(hashes))
			}
		}
		var te TrackerError
		if errors.As(err, &te) || ctx.Err() != nil || attempt >= t.Retries {
			return nil, err
		}
		t.connAt = time.Time{} // reconnect: the connection id may have expired
	}
}

// connect returns a valid connection id, reusing one younger than 50 s.
func (t *Tracker) connect(ctx context.Context) (uint64, error) {
	if !t.connAt.IsZero() && time.Since(t.connAt) < connIDLifetime {
		return t.connID, nil
	}
	tid := newTID()
	resp, err := t.roundTrip(ctx, connectRequest(tid), tid)
	if err != nil {
		return 0, err
	}
	id, err := parseConnect(resp, tid)
	if err != nil {
		return 0, err
	}
	t.connID, t.connAt = id, time.Now()
	return id, nil
}

// roundTrip sends req and waits for the response with the same tid,
// ignoring stray packets (late answers to earlier requests).
func (t *Tracker) roundTrip(ctx context.Context, req []byte, tid uint32) ([]byte, error) {
	if t.conn == nil {
		u, _ := url.Parse(t.URL)
		addr, err := net.ResolveUDPAddr("udp", u.Host)
		if err != nil {
			return nil, err
		}
		if t.conn, err = net.DialUDP("udp", nil, addr); err != nil {
			return nil, err
		}
	}
	if wait := time.Until(t.lastSend.Add(t.Interval)); wait > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	t.lastSend = time.Now()
	if _, err := t.conn.Write(req); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(t.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = t.conn.SetReadDeadline(deadline)
	buf := make([]byte, 2048)
	for {
		n, err := t.conn.Read(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return nil, fmt.Errorf("%s: timeout", t.Host())
			}
			return nil, err
		}
		if err := header(buf[:n], 0, tid); errors.Is(err, errMismatch) || errors.Is(err, errShort) {
			continue
		}
		return append([]byte(nil), buf[:n]...), nil
	}
}

func newTID() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

// Result is the best stats for a hash across trackers.
type Result struct {
	Stats
	Answered int // trackers that reported this hash
}

// ScrapeAll scrapes every tracker in parallel and keeps, per hash, the
// highest seeder count (and highest leecher count) any tracker reported.
// Hashes no tracker answered for are absent. errs maps tracker host to its
// error, for health reporting.
func ScrapeAll(ctx context.Context, trackers []*Tracker, hashes [][20]byte) (map[[20]byte]Result, map[string]error) {
	type answer struct {
		host  string
		stats []Stats
		err   error
	}
	ch := make(chan answer, len(trackers))
	var wg sync.WaitGroup
	for _, t := range trackers {
		wg.Go(func() {
			st, err := t.Scrape(ctx, hashes)
			ch <- answer{t.Host(), st, err}
		})
	}
	wg.Wait()
	close(ch)
	out := map[[20]byte]Result{}
	errs := map[string]error{}
	for a := range ch {
		errs[a.host] = a.err
		for i, s := range a.stats {
			r := out[hashes[i]]
			r.Seeders = max(r.Seeders, s.Seeders)
			r.Leechers = max(r.Leechers, s.Leechers)
			r.Completed = max(r.Completed, s.Completed)
			r.Answered++
			out[hashes[i]] = r
		}
	}
	return out, errs
}

// Trackers builds Trackers from URLs, skipping non-UDP ones (HTTP scrape is
// not supported).
func Trackers(urls []string) []*Tracker {
	var out []*Tracker
	for _, u := range urls {
		if !strings.HasPrefix(u, "udp://") {
			continue
		}
		if t, err := NewTracker(u); err == nil {
			out = append(out, t)
		}
	}
	return out
}
