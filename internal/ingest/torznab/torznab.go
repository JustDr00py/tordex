// Package torznab searches Prowlarr's indexers over the Torznab API.
//
// Each indexer is queried separately (not Prowlarr's aggregate search) so one
// slow or broken site can't stall or fail the others: every indexer has its
// own timeout, rate limit and circuit breaker.
package torznab

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// Defaults (TDD §7).
const (
	DefaultTimeout     = 8 * time.Second
	DefaultMinInterval = 2 * time.Second // per indexer
	breakerThreshold   = 5
	breakerCooldown    = 10 * time.Minute
	indexerCacheTTL    = time.Hour
	maxResponse        = 8 << 20
)

// Query is one search.
type Query struct {
	IMDbID string
	Season int // >0 = series season search (t=tvsearch); 0 = movie (t=movie)
	// Title (and Year, for movies) is used for indexers that can't search by
	// IMDb id but can search by text ("" = skip those indexers). Results are
	// still matched against IMDbID, so other titles are rejected.
	Title string
	Year  int
}

// Result is one torrent from an indexer.
type Result struct {
	Indexer  string
	InfoHash store.InfoHash
	Title    string
	Size     int64
	Seeders  *int
	Leechers *int
}

// SourceHealth records indexer health (store.Store implements it).
type SourceHealth interface {
	RecordSource(ctx context.Context, source string, ok bool, at time.Time) error
}

// Client queries Prowlarr.
type Client struct {
	BaseURL     string // e.g. http://prowlarr:9696
	APIKey      string
	HTTP        *http.Client
	Log         *slog.Logger
	Health      SourceHealth // optional
	Timeout     time.Duration
	MinInterval time.Duration

	mu       sync.Mutex
	indexers []*indexer
	listedAt time.Time
	now      func() time.Time
}

// New returns a Client with defaults.
func New(baseURL, apiKey string, health SourceHealth, log *slog.Logger) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey, HTTP: &http.Client{}, Log: log,
		Health: health, Timeout: DefaultTimeout, MinInterval: DefaultMinInterval, now: time.Now}
}

type indexer struct {
	ID   int
	Name string
	// Search support from t=caps.
	movieIMDb, tvIMDb, tvSeason bool
	movieText, tvText           bool // q supported: text-search fallback

	mu        sync.Mutex // serialises requests: the rate limit
	lastCall  time.Time
	fails     int
	openUntil time.Time
	// openNano mirrors openUntil (UnixNano) for OpenBreakers, which must
	// not wait for mu (held for a whole request).
	openNano atomic.Int64
}

// OpenBreakers reports, per indexer name, whether its circuit breaker is
// open now.
func (c *Client) OpenBreakers() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now().UnixNano()
	out := make(map[string]bool, len(c.indexers))
	for _, ix := range c.indexers {
		out[ix.Name] = now < ix.openNano.Load()
	}
	return out
}

// Source is the torrents.sources / source_state name of an indexer.
func Source(indexerName string) string { return "torznab:prowlarr/" + indexerName }

// ErrNoIndexers means no usable indexer is configured or all are tripped.
var ErrNoIndexers = errors.New("no usable Prowlarr indexers")

// ErrAllFailed means every indexer asked failed (each has its own retry
// via the circuit breaker, so callers shouldn't retry the whole search).
var ErrAllFailed = errors.New("all Prowlarr indexers failed")

// ErrIndexerGone means Prowlarr no longer has the indexer (removed).
var ErrIndexerGone = errors.New("indexer removed from Prowlarr")

// Search queries every capable indexer in parallel. It fails only when no
// indexer answered; partial failures are logged and recorded.
func (c *Client) Search(ctx context.Context, q Query) ([]Result, error) {
	idx, err := c.listIndexers(ctx)
	if err != nil {
		return nil, err
	}
	type answer struct {
		res []Result
		err error
	}
	var wg sync.WaitGroup
	answers := make(chan answer, len(idx))
	asked := 0
	for _, ix := range idx {
		if !ix.canSearch(q) {
			continue
		}
		asked++
		wg.Go(func() {
			res, err := c.searchIndexer(ctx, ix, q)
			answers <- answer{res, err}
		})
	}
	wg.Wait()
	close(answers)
	if asked == 0 {
		return nil, ErrNoIndexers
	}
	var out []Result
	var errs []error
	for a := range answers {
		out = append(out, a.res...)
		if a.err != nil {
			errs = append(errs, a.err)
		}
	}
	if len(errs) == asked {
		return nil, fmt.Errorf("%w (%d): %w", ErrAllFailed, asked, errors.Join(errs...))
	}
	return out, nil
}

var errBreakerOpen = errors.New("circuit breaker open")

func (c *Client) searchIndexer(ctx context.Context, ix *indexer, q Query) ([]Result, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	now := c.now()
	if now.Before(ix.openUntil) {
		return nil, fmt.Errorf("%s: %w", ix.Name, errBreakerOpen)
	}
	if wait := ix.lastCall.Add(c.MinInterval).Sub(now); wait > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	ix.lastCall = c.now()

	params := ix.params(q)
	rctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	res, err := c.torznab(rctx, ix, params)
	ok := err == nil
	if ok {
		ix.fails = 0
	} else if ctx.Err() == nil { // our own shutdown isn't the indexer's fault
		ix.fails++
		if ix.fails >= breakerThreshold {
			ix.openUntil = c.now().Add(breakerCooldown)
			ix.openNano.Store(ix.openUntil.UnixNano())
			c.Log.Warn("indexer circuit breaker opened", "indexer", ix.Name, "for", breakerCooldown.String())
		}
	}
	if c.Health != nil && ctx.Err() == nil {
		if herr := c.Health.RecordSource(ctx, Source(ix.Name), ok, c.now()); herr != nil {
			c.Log.Warn("record indexer health", "err", herr)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ix.Name, err)
	}
	return res, nil
}

// --- Prowlarr API ----------------------------------------------------------------

func (c *Client) get(ctx context.Context, path string, params url.Values) ([]byte, error) {
	if params == nil {
		params = url.Values{}
	}
	params.Set("apikey", c.APIKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", c.APIKey)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, c.redact(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, c.redact(err)
	}
	if resp.StatusCode == http.StatusNotFound && strings.HasSuffix(path, "/api") {
		// The indexer was removed in Prowlarr: reload the list next search.
		c.mu.Lock()
		c.indexers = nil
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: %w", path, ErrIndexerGone)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: http %d: %s", path, resp.StatusCode, snippet(body))
	}
	return body, nil
}

func (c *Client) redact(err error) error {
	if c.APIKey == "" || !strings.Contains(err.Error(), c.APIKey) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), c.APIKey, "REDACTED"))
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// listIndexers returns enabled torrent indexers with their search
// capabilities, cached for an hour. Breaker state survives refreshes.
func (c *Client) listIndexers(ctx context.Context) ([]*indexer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.indexers != nil && c.now().Sub(c.listedAt) < indexerCacheTTL {
		return c.indexers, nil
	}
	body, err := c.get(ctx, "/api/v1/indexer", nil)
	if err != nil {
		if c.indexers != nil {
			c.Log.Warn("listing Prowlarr indexers failed; using the previous list", "err", err)
			return c.indexers, nil
		}
		return nil, fmt.Errorf("list indexers: %w", err)
	}
	var raw []struct {
		ID       int             `json:"id"`
		Name     string          `json:"name"`
		Enable   bool            `json:"enable"`
		Protocol json.RawMessage `json:"protocol"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("list indexers: %w", err)
	}
	old := map[int]*indexer{}
	for _, ix := range c.indexers {
		old[ix.ID] = ix
	}
	var out []*indexer
	for _, r := range raw {
		if !r.Enable || !isTorrent(r.Protocol) {
			continue
		}
		ix := old[r.ID]
		if ix == nil {
			ix = &indexer{ID: r.ID}
		}
		ix.Name = r.Name
		if err := c.loadCaps(ctx, ix); err != nil {
			c.Log.Warn("indexer caps failed; skipping it", "indexer", r.Name, "err", err)
			continue
		}
		out = append(out, ix)
	}
	c.indexers, c.listedAt = out, c.now()
	c.Log.Info("Prowlarr indexers loaded", "usable", len(out), "listed", len(raw))
	return out, nil
}

// isTorrent accepts the protocol as a string ("torrent") or Prowlarr's enum
// number (Torrent = 2), since the JSON enum format isn't documented.
func isTorrent(raw json.RawMessage) bool {
	s := strings.Trim(strings.ToLower(string(raw)), `"`)
	return s == "torrent" || s == "2"
}

type capsDoc struct {
	Searching struct {
		Movie struct {
			Available string `xml:"available,attr"`
			Params    string `xml:"supportedParams,attr"`
		} `xml:"movie-search"`
		TV struct {
			Available string `xml:"available,attr"`
			Params    string `xml:"supportedParams,attr"`
		} `xml:"tv-search"`
	} `xml:"searching"`
}

func (c *Client) loadCaps(ctx context.Context, ix *indexer) error {
	cctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	body, err := c.get(cctx, "/"+strconv.Itoa(ix.ID)+"/api", url.Values{"t": {"caps"}})
	if err != nil {
		return err
	}
	var caps capsDoc
	if err := xml.Unmarshal(body, &caps); err != nil {
		return fmt.Errorf("caps: %w", err)
	}
	has := func(avail, params, p string) bool {
		if avail != "yes" {
			return false
		}
		for _, x := range strings.Split(strings.ToLower(params), ",") {
			if strings.TrimSpace(x) == p {
				return true
			}
		}
		return false
	}
	m, tv := caps.Searching.Movie, caps.Searching.TV
	ix.movieIMDb = has(m.Available, m.Params, "imdbid")
	ix.tvIMDb = has(tv.Available, tv.Params, "imdbid")
	ix.tvSeason = has(tv.Available, tv.Params, "season")
	ix.movieText = has(m.Available, m.Params, "q")
	ix.tvText = has(tv.Available, tv.Params, "q")
	return nil
}

// canSearch reports whether the indexer can answer q: by IMDb id, or by
// title when it only supports text search.
func (ix *indexer) canSearch(q Query) bool {
	if q.Season > 0 {
		return ix.tvIMDb || (ix.tvText && q.Title != "")
	}
	return ix.movieIMDb || (ix.movieText && q.Title != "")
}

// params builds the search: by IMDb id when supported, else by text
// ("Title" + season param for series, "Title Year" for movies).
func (ix *indexer) params(q Query) url.Values {
	params := url.Values{}
	if q.Season > 0 {
		params.Set("t", "tvsearch")
		if ix.tvIMDb {
			params.Set("imdbid", q.IMDbID)
		} else {
			params.Set("q", q.Title)
		}
		if ix.tvSeason {
			params.Set("season", strconv.Itoa(q.Season))
		}
		return params
	}
	params.Set("t", "movie")
	if ix.movieIMDb {
		params.Set("imdbid", q.IMDbID)
	} else if q.Year > 0 {
		params.Set("q", q.Title+" "+strconv.Itoa(q.Year))
	} else {
		params.Set("q", q.Title)
	}
	return params
}

// --- Torznab feed ------------------------------------------------------------------

// feed is a Torznab response: an RSS document, or a root <error> element.
type feed struct {
	XMLName     xml.Name
	Code        string `xml:"code,attr"`
	Description string `xml:"description,attr"`
	Items       []struct {
		Title     string `xml:"title"`
		Link      string `xml:"link"`
		Size      int64  `xml:"size"`
		Enclosure struct {
			URL    string `xml:"url,attr"`
			Length int64  `xml:"length,attr"`
		} `xml:"enclosure"`
		Attrs []struct {
			Name  string `xml:"name,attr"`
			Value string `xml:"value,attr"`
		} `xml:"http://torznab.com/schemas/2015/feed attr"`
	} `xml:"channel>item"`
}

func (c *Client) torznab(ctx context.Context, ix *indexer, params url.Values) ([]Result, error) {
	body, err := c.get(ctx, "/"+strconv.Itoa(ix.ID)+"/api", params)
	if err != nil {
		return nil, err
	}
	var f feed
	if err := xml.Unmarshal(body, &f); err != nil {
		return nil, fmt.Errorf("torznab feed: %w", err)
	}
	if f.XMLName.Local == "error" {
		return nil, fmt.Errorf("torznab error %s: %s", f.Code, f.Description)
	}
	var out []Result
	skipped := 0
	for _, it := range f.Items {
		r := Result{Indexer: ix.Name, Title: strings.TrimSpace(it.Title), Size: it.Size}
		if r.Size == 0 {
			r.Size = it.Enclosure.Length
		}
		hash := ""
		for _, a := range it.Attrs {
			switch strings.ToLower(a.Name) {
			case "infohash":
				hash = a.Value
			case "seeders":
				if n, err := strconv.Atoi(a.Value); err == nil {
					r.Seeders = &n
				}
			case "peers":
				if n, err := strconv.Atoi(a.Value); err == nil {
					r.Leechers = &n // peers includes seeders; refined by tracker scrape (Phase 4)
				}
			}
		}
		if hash == "" {
			hash = magnetHash(it.Link)
		}
		if hash == "" {
			hash = magnetHash(it.Enclosure.URL)
		}
		h, err := store.ParseInfoHash(hash)
		if err != nil || r.Title == "" {
			skipped++ // e.g. only a .torrent download link; needs a fetch (not supported yet)
			continue
		}
		r.InfoHash = h
		out = append(out, r)
	}
	if skipped > 0 {
		c.Log.Debug("torznab items without infohash skipped", "indexer", ix.Name, "skipped", skipped)
	}
	return out, nil
}

// magnetHash extracts a hex v1 infohash from a magnet link ("" if none).
// Base32 hashes (32 chars) are converted to hex.
func magnetHash(link string) string {
	if !strings.HasPrefix(link, "magnet:") {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	for _, xt := range u.Query()["xt"] {
		v, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:")
		if !ok {
			continue
		}
		if len(v) == 40 {
			return v
		}
		if len(v) == 32 {
			if b, err := base32Decode(v); err == nil && len(b) == 20 {
				return fmt.Sprintf("%x", b)
			}
		}
	}
	return ""
}
