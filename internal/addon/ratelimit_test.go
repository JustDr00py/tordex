package addon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/debrid"
	"github.com/tordex/tordex/internal/store"
)

type limitedClient struct {
	calls atomic.Int32
	retry time.Duration
}

func (c *limitedClient) CheckCached(context.Context, []store.InfoHash) (map[store.InfoHash]debrid.CacheState, error) {
	return nil, nil
}

func (c *limitedClient) Resolve(context.Context, debrid.ResolveRequest) (string, error) {
	c.calls.Add(1)
	return "", &debrid.APIError{Provider: debrid.TorBox, Operation: "create torrent", Status: http.StatusTooManyRequests, RetryAfter: c.retry}
}

func TestResolveBacksOffAfterRateLimit(t *testing.T) {
	for _, tc := range []struct {
		retry time.Duration
		calls int32 // a short Retry-After is waited out and retried once
	}{{30 * time.Second, 1}, {10 * time.Millisecond, 2}} {
		fake := &limitedClient{retry: tc.retry}
		d := &Debrid{Log: slog.New(slog.DiscardHandler), NewClient: func(string, string) (debrid.Client, error) { return fake, nil }}
		req := debrid.ResolveRequest{InfoHash: store.InfoHash{1}, FileIdx: -1}
		var limited *RateLimitedError
		if _, err := d.Resolve(context.Background(), DebridTorBox, "k", req); !errors.As(err, &limited) || time.Until(limited.Until) <= 0 {
			t.Fatalf("retry %v: err %v", tc.retry, err)
		}
		// Another file on the same account isn't sent while limited; another
		// account is.
		req.FileIdx = 2
		if _, err := d.Resolve(context.Background(), DebridTorBox, "k", req); !errors.As(err, &limited) {
			t.Fatalf("second: %v", err)
		}
		if got := fake.calls.Load(); got != tc.calls {
			t.Errorf("retry %v: calls %d, want %d", tc.retry, got, tc.calls)
		}
		if tc.retry > rateLimitRetryMax {
			_, _ = d.Resolve(context.Background(), DebridTorBox, "other", req)
			if fake.calls.Load() != tc.calls+1 {
				t.Error("another account was blocked")
			}
		}
	}
}

type queuingClient struct{ calls atomic.Int32 }

func (c *queuingClient) CheckCached(context.Context, []store.InfoHash) (map[store.InfoHash]debrid.CacheState, error) {
	return nil, nil
}

func (c *queuingClient) Resolve(context.Context, debrid.ResolveRequest) (string, error) {
	c.calls.Add(1)
	return "", debrid.ErrQueued
}

func TestResolvePausesUncachedAddsWhenAccountFull(t *testing.T) {
	fake := &queuingClient{}
	d := &Debrid{Log: slog.New(slog.DiscardHandler), NewClient: func(string, string) (debrid.Client, error) { return fake, nil }}
	for i := range 3 { // three different torrents
		req := debrid.ResolveRequest{InfoHash: store.InfoHash{byte(i + 1)}, FileIdx: -1}
		if _, err := d.Resolve(context.Background(), DebridTorBox, "k", req); !errors.Is(err, debrid.ErrQueued) {
			t.Fatalf("%d: err %v", i, err)
		}
	}
	if fake.calls.Load() != 1 {
		t.Errorf("provider called %d times; only the first add should reach it", fake.calls.Load())
	}
	// Another account isn't paused.
	_, _ = d.Resolve(context.Background(), DebridTorBox, "other", debrid.ResolveRequest{InfoHash: store.InfoHash{9}, FileIdx: -1})
	if fake.calls.Load() != 2 {
		t.Error("another account was paused")
	}
}

func TestDebridStreamTags(t *testing.T) {
	cands := []store.Candidate{{InfoHash: store.InfoHash{1}}, {InfoHash: store.InfoHash{2}}, {InfoHash: store.InfoHash{3}}}
	cached := map[store.InfoHash]bool{{1}: true, {2}: false} // {3}: check pending
	tags := func(probes bool, code string) []string {
		ss := DebridStreams([]Stream{{Name: "Tordex"}, {Name: "Tordex"}, {Name: "Tordex"}}, cands, cached, "http://x/play", code, probes)
		return []string{ss[0].Name, ss[1].Name, ss[2].Name}
	}
	if got := tags(true, "TB"); got[0] != "[TB⚡] Tordex" || got[1] != "[TB download] Tordex" || got[2] != "[TB download] Tordex" {
		t.Errorf("probing provider: %q", got)
	}
	if got := tags(false, "RD"); got[1] != "[RD] Tordex" || got[2] != "[RD] Tordex" {
		t.Errorf("provider without a check: %q", got)
	}
}
