package addon

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tordex/tordex/internal/jobs"
)

// maxCountedKeys bounds the in-memory request counts between flushes, so a
// client requesting endless random ids can't grow memory without limit.
const maxCountedKeys = 50_000

// RequestStore is the part of store.Store the request counter and the
// popular-title refresher use.
type RequestStore interface {
	AddRequests(ctx context.Context, day time.Time, counts map[string]int) error
	PopularStale(ctx context.Context, since, staleBefore time.Time, top int) ([]string, error)
	PruneRequests(ctx context.Context, before time.Time) (int64, error)
}

// RequestCounter counts stream requests per title in memory and writes them
// to the database periodically, so the stream handler adds no DB write.
type RequestCounter struct {
	Store RequestStore
	Log   *slog.Logger

	mu     sync.Mutex
	counts map[string]int
}

// Add counts one request for a search key.
func (c *RequestCounter) Add(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	if _, ok := c.counts[key]; ok || len(c.counts) < maxCountedKeys {
		c.counts[key]++
	}
}

// Flush writes the counts so far. On failure they are kept for the next try.
func (c *RequestCounter) Flush(ctx context.Context) error {
	c.mu.Lock()
	counts := c.counts
	c.counts = nil
	c.mu.Unlock()
	if len(counts) == 0 {
		return nil
	}
	if err := c.Store.AddRequests(ctx, time.Now(), counts); err != nil {
		c.mu.Lock()
		for k, n := range counts {
			if _, ok := c.counts[k]; ok || len(c.counts) < maxCountedKeys {
				if c.counts == nil {
					c.counts = map[string]int{}
				}
				c.counts[k] += n
			}
		}
		c.mu.Unlock()
		return err
	}
	return nil
}

// Run flushes every interval until ctx ends, then flushes once more.
func (c *RequestCounter) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := c.Flush(fctx); err != nil {
				c.Log.Warn("final request-count flush failed", "err", err)
			}
			return
		case <-t.C:
			if err := c.Flush(ctx); err != nil {
				c.Log.Warn("request-count flush failed", "err", err)
			}
		}
	}
}

// PopularRefresher keeps the most requested titles' search results fresh,
// so popular titles are re-searched before a user ever sees stale results.
type PopularRefresher struct {
	Store  RequestStore
	Jobs   Enqueuer
	Wake   func()
	Log    *slog.Logger
	Top    int           // how many of the most requested titles to keep fresh
	Window time.Duration // what "recently requested" means
	MaxAge time.Duration // re-search when the last search is older than this
	Every  time.Duration // how often to run; queued searches are spread over it
}

// Refresher defaults (TDD §7: "the most requested in the last 7 days").
const (
	DefaultRefreshTop    = 200
	DefaultRefreshWindow = 7 * 24 * time.Hour
	DefaultRefreshMaxAge = 12 * time.Hour // half of SearchTTL: users never hit stale
	DefaultRefreshEvery  = time.Hour
)

// RunOnce queues searches for popular titles whose results are older than
// MaxAge and prunes old request counts. Searches are staggered across Every
// so they don't burst the indexers, and searches users trigger (run now)
// go first.
func (p *PopularRefresher) RunOnce(ctx context.Context) (queued int, err error) {
	now := time.Now()
	keys, err := p.Store.PopularStale(ctx, now.Add(-p.Window), now.Add(-p.MaxAge), p.Top)
	if err != nil {
		return 0, err
	}
	step := p.Every / time.Duration(max(len(keys), 1))
	for i, key := range keys {
		payload, err := ParseSearchKey(key)
		if err != nil {
			p.Log.Warn("bad search key in title_requests", "key", key, "err", err)
			continue
		}
		_, inserted, err := p.Jobs.Enqueue(ctx, jobs.NewJob{Kind: JobSearch, DedupeKey: key, Payload: payload,
			RunAt: now.Add(time.Duration(i) * step)})
		if err != nil {
			return queued, err
		}
		if inserted {
			queued++
		}
	}
	if queued > 0 && p.Wake != nil {
		p.Wake()
	}
	if _, err := p.Store.PruneRequests(ctx, now.Add(-p.Window-24*time.Hour)); err != nil {
		p.Log.Warn("prune request counts", "err", err)
	}
	return queued, nil
}

// Run calls RunOnce every Every until ctx ends.
func (p *PopularRefresher) Run(ctx context.Context) {
	t := time.NewTicker(p.Every)
	defer t.Stop()
	for {
		if n, err := p.RunOnce(ctx); err != nil && ctx.Err() == nil {
			p.Log.Warn("popular-title refresh failed", "err", err)
		} else if n > 0 {
			p.Log.Info("popular-title refresh queued searches", "searches", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ParseSearchKey is the inverse of SearchKey.
func ParseSearchKey(key string) (SearchPayload, error) {
	id, season, hasSeason := strings.Cut(key, ":")
	if !imdbRe.MatchString(id) {
		return SearchPayload{}, fmt.Errorf("bad imdb id %q", id)
	}
	p := SearchPayload{IMDbID: id}
	if hasSeason {
		n, err := strconv.Atoi(season)
		if err != nil || n < 0 {
			return SearchPayload{}, fmt.Errorf("bad season %q", season)
		}
		p.Season = &n
	}
	return p, nil
}
