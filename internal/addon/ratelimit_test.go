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
