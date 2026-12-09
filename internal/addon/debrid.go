package addon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tordex/tordex/internal/debrid"
	"github.com/tordex/tordex/internal/store"
)

// Debrid limits.
const (
	debridCheckBatch    = 100              // hashes per background check (TorBox's and Offcloud's batch size)
	debridCheckTimeout  = 30 * time.Second // one background check
	debridCheckRetry    = 10 * time.Minute // don't re-check a hash sooner (also after failures)
	debridMaxChecks     = 4                // concurrent background checks
	debridMaxResolves   = 16               // concurrent play resolves
	debridResolveTTL    = 15 * time.Minute // per user key + file
	debridPendingTTL    = 30 * time.Second // response cache TTL while a check is running
	debridInflightLimit = 100_000          // bound on remembered recent checks
)

// providerCode is the short tag shown in stream names ("[TB⚡] Tordex").
var providerCode = map[string]string{
	DebridRealDebrid: "RD", DebridTorBox: "TB", DebridAllDebrid: "AD", DebridOffcloud: "OC",
}

// probesCache: providers with a cache check that adds nothing to the
// account. Real-Debrid and AllDebrid have none (their clients answer
// "unknown"), so they are not checked at all. TorBox and Offcloud are.
var probesCache = map[string]bool{DebridTorBox: true, DebridOffcloud: true}

// Debrid checks debrid caches and resolves play links for users' keys. Keys
// come from each request's config and are kept in memory only: never in
// the database, the job queue or logs (TDD §9). That is why cache checks
// run here, triggered by stream requests, instead of in a scheduled job.
type Debrid struct {
	Store   *store.Store
	Log     *slog.Logger
	Metrics *Metrics // optional
	// Checks enables background cache checks (TORDEX_ROLES has "debrid").
	Checks bool
	// NewClient builds a provider client (debrid.New; tests replace it).
	NewClient func(provider, key string) (debrid.Client, error)
	// Options are passed to debrid.New when NewClient is unset.
	Options debrid.Options

	once     sync.Once
	checks   chan struct{}
	resolves chan struct{}

	mu       sync.Mutex
	recent   map[string]time.Time // provider/hash → last check started
	links    map[string]linkEntry // hashed key+file → resolved link
	resolveQ map[string]*resolveCall
	limited  map[string]time.Time // hashed provider+key → no adds until
	full     map[string]time.Time // hashed provider+key → no uncached adds until
}

type linkEntry struct {
	url     string
	expires time.Time
}

type resolveCall struct {
	done chan struct{}
	url  string
	err  error
}

func (d *Debrid) init() {
	d.once.Do(func() {
		d.checks = make(chan struct{}, debridMaxChecks)
		d.resolves = make(chan struct{}, debridMaxResolves)
		d.recent = map[string]time.Time{}
		d.links = map[string]linkEntry{}
		d.resolveQ = map[string]*resolveCall{}
		d.limited = map[string]time.Time{}
		d.full = map[string]time.Time{}
		if d.NewClient == nil {
			opts := d.Options
			d.NewClient = func(p, k string) (debrid.Client, error) { return debrid.New(debrid.Provider(p), k, opts) }
		}
	})
}

// States returns the stored answers for hashes and starts a background
// check (with the user's key) for those without a fresh answer. checking
// reports whether a check was started, so the caller can cache its response
// briefly.
func (d *Debrid) States(ctx context.Context, provider, key string, hashes []store.InfoHash) (states map[store.InfoHash]bool, checking bool) {
	d.init()
	states, err := d.Store.DebridCacheStates(ctx, provider, hashes, time.Now())
	if err != nil {
		d.Log.Warn("debrid cache lookup failed", "provider", provider, "err", err)
		return map[store.InfoHash]bool{}, false
	}
	if !d.Checks || !probesCache[provider] {
		return states, false
	}
	now := time.Now()
	var todo []store.InfoHash
	d.mu.Lock()
	if len(d.recent) > debridInflightLimit {
		for k, t := range d.recent {
			if now.Sub(t) > debridCheckRetry {
				delete(d.recent, k)
			}
		}
	}
	for _, h := range hashes {
		if _, ok := states[h]; ok {
			continue
		}
		k := provider + "/" + h.String()
		if t, ok := d.recent[k]; ok && now.Sub(t) < debridCheckRetry {
			continue
		}
		d.recent[k] = now
		todo = append(todo, h)
		if len(todo) == debridCheckBatch {
			break
		}
	}
	d.mu.Unlock()
	if len(todo) == 0 {
		return states, false
	}
	select {
	case d.checks <- struct{}{}:
	default:
		d.forget(provider, todo) // busy: try again on a later request
		return states, false
	}
	go func() {
		defer func() { <-d.checks }()
		d.check(provider, key, todo)
	}()
	return states, true
}

func (d *Debrid) forget(provider string, hs []store.InfoHash) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, h := range hs {
		delete(d.recent, provider+"/"+h.String())
	}
}

func (d *Debrid) check(provider, key string, hashes []store.InfoHash) {
	ctx, cancel := context.WithTimeout(context.Background(), debridCheckTimeout)
	defer cancel()
	c, err := d.NewClient(provider, key)
	if err != nil {
		d.Log.Warn("debrid client", "provider", provider, "err", err)
		return
	}
	got, err := c.CheckCached(ctx, hashes)
	d.Metrics.check(provider, err)
	if err != nil {
		d.Log.Warn("debrid cache check failed", "provider", provider, "hashes", len(hashes), "err", err)
	}
	definite := map[store.InfoHash]bool{}
	for h, st := range got {
		switch st {
		case debrid.CacheHit:
			definite[h] = true
		case debrid.CacheMiss:
			definite[h] = false
		}
	}
	if err := d.Store.PutDebridCache(ctx, provider, definite, time.Now()); err != nil {
		d.Log.Warn("debrid cache store failed", "err", err)
	}
	d.Log.Debug("debrid cache checked", "provider", provider, "hashes", len(hashes), "answers", len(definite))
}

// ErrBusy means too many resolves are running.
var ErrBusy = errors.New("too many debrid resolves running")

// RateLimitedError means the debrid service rate-limited this account, so
// resolves are refused until Until without calling it again.
type RateLimitedError struct{ Until time.Time }

func (e *RateLimitedError) Error() string {
	return "debrid service rate-limited this account until " + e.Until.UTC().Format(time.RFC3339)
}

// debridFullPause: after the provider queued a torrent (the account's
// active downloads are at the limit), torrents not known to be cached
// aren't added for this long, so a burst of plays or probes doesn't fill
// the account's queue.
const debridFullPause = 10 * time.Minute

const (
	rateLimitDefault  = time.Minute // when the 429 gives no Retry-After
	rateLimitMax      = time.Hour
	rateLimitRetryMax = 10 * time.Second // wait this long, at most, to retry once
)

// rateLimitWait reports whether err is a 429 and how long to wait.
func rateLimitWait(err error) (time.Duration, bool) {
	var apiErr *debrid.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
		return 0, false
	}
	wait := apiErr.RetryAfter
	if wait <= 0 {
		wait = rateLimitDefault
	}
	return min(wait, rateLimitMax), true
}

// Resolve returns a playable link for one file, cached per user key and
// file; concurrent requests for the same key and file share one resolve.
func (d *Debrid) Resolve(ctx context.Context, provider, key string, req debrid.ResolveRequest) (string, error) {
	d.init()
	sum := sha256.Sum256([]byte(provider + "\x00" + key + "\x00" + req.InfoHash.String() + "\x00" + strconv.Itoa(req.FileIdx)))
	lk := hex.EncodeToString(sum[:])

	d.mu.Lock()
	now := time.Now()
	if e, ok := d.links[lk]; ok && now.Before(e.expires) {
		d.mu.Unlock()
		d.Metrics.resolve(provider, "cached")
		return e.url, nil
	}
	call, running := d.resolveQ[lk]
	if !running {
		call = &resolveCall{done: make(chan struct{})}
		d.resolveQ[lk] = call
	}
	d.mu.Unlock()

	if !running {
		go d.runResolve(lk, call, provider, key, req)
	}
	select {
	case <-call.done:
		return call.url, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// runResolve isn't tied to one request: Stremio often retries or sends a
// second request, and an abandoned resolve would waste the user's slot.
func (d *Debrid) runResolve(lk string, call *resolveCall, provider, key string, req debrid.ResolveRequest) {
	defer func() {
		d.mu.Lock()
		delete(d.resolveQ, lk)
		if call.err == nil {
			now := time.Now()
			for k, e := range d.links {
				if now.After(e.expires) {
					delete(d.links, k)
				}
			}
			d.links[lk] = linkEntry{url: call.url, expires: now.Add(debridResolveTTL)}
		}
		d.mu.Unlock()
		close(call.done)
	}()
	select {
	case d.resolves <- struct{}{}:
		defer func() { <-d.resolves }()
	default:
		call.err = ErrBusy
		d.Metrics.resolve(provider, "busy")
		return
	}
	acct := accountID(provider, key)
	d.mu.Lock()
	until := d.limited[acct]
	d.mu.Unlock()
	if time.Now().Before(until) {
		call.err = &RateLimitedError{Until: until}
		d.Metrics.resolve(provider, "rate_limited")
		return
	}
	d.mu.Lock()
	fullUntil := d.full[acct]
	d.mu.Unlock()
	if time.Now().Before(fullUntil) && !d.knownCached(provider, req.InfoHash) {
		call.err = debrid.ErrQueued
		d.Metrics.resolve(provider, "queued")
		return
	}
	c, err := d.NewClient(provider, key)
	if err != nil {
		call.err = err
		return
	}
	call.url, call.err = c.Resolve(context.Background(), req)
	if wait, ok := rateLimitWait(call.err); ok && wait <= rateLimitRetryMax {
		time.Sleep(wait)
		call.url, call.err = c.Resolve(context.Background(), req)
	}
	if errors.Is(call.err, debrid.ErrQueued) {
		d.mu.Lock()
		d.full[acct] = time.Now().Add(debridFullPause)
		d.mu.Unlock()
		d.Metrics.resolve(provider, "queued")
		return
	}
	if wait, ok := rateLimitWait(call.err); ok {
		until := time.Now().Add(wait)
		d.mu.Lock()
		d.limited[acct] = until
		d.mu.Unlock()
		call.err = &RateLimitedError{Until: until}
		d.Metrics.resolve(provider, "rate_limited")
		return
	}
	d.Metrics.resolve(provider, okOr(call.err, "error"))
	if call.err == nil {
		// It is in the user's account now, so it is cached there.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = d.Store.PutDebridCache(ctx, provider, map[store.InfoHash]bool{req.InfoHash: true}, time.Now())
	}
}

// resolveRequest fills in the stored path and size for a file, so the
// provider's file can be found by path (TDD §3.2). For idx -1 (files were
// unknown when the stream was listed) it picks the largest video file.
func resolveRequest(t *store.Torrent, h store.InfoHash, idx int) debrid.ResolveRequest {
	req := debrid.ResolveRequest{InfoHash: h, FileIdx: idx}
	if t == nil {
		return req
	}
	var best *store.File
	for i := range t.Files {
		f := &t.Files[i]
		if idx >= 0 && f.Idx == idx {
			best = f
			break
		}
		if idx < 0 && isVideo(f.Path) && (best == nil || f.Size > best.Size) {
			best = f
		}
	}
	if best != nil {
		req.FileIdx, req.FilePath, req.FileSize = best.Idx, best.Path, best.Size
	}
	return req
}

var videoExts = map[string]bool{".mkv": true, ".mp4": true, ".avi": true, ".m4v": true, ".ts": true,
	".m2ts": true, ".wmv": true, ".mov": true, ".webm": true, ".mpg": true, ".mpeg": true}

func isVideo(p string) bool { return videoExts[strings.ToLower(path.Ext(p))] }

// PruneLoop deletes expired debrid_cache rows daily until ctx ends.
func (d *Debrid) PruneLoop(ctx context.Context) {
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		if n, err := d.Store.PruneDebridCache(ctx, time.Now()); err != nil && ctx.Err() == nil {
			d.Log.Warn("debrid cache prune failed", "err", err)
		} else if n > 0 {
			d.Log.Info("debrid cache pruned", "rows", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// accountID keys per-account state without keeping the key itself.
func accountID(provider, key string) string {
	sum := sha256.Sum256([]byte(provider + "\x00" + key))
	return hex.EncodeToString(sum[:])
}

// knownCached reports whether the stored check says h is cached for provider.
func (d *Debrid) knownCached(provider string, h store.InfoHash) bool {
	if d.Store == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	states, err := d.Store.DebridCacheStates(ctx, provider, []store.InfoHash{h}, time.Now())
	return err == nil && states[h]
}
