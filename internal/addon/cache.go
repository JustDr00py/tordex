package addon

import (
	"sync"
	"time"
)

// cache is a small TTL cache for encoded stream responses. When full, it
// drops expired entries, then arbitrary ones (map order), which is fine for
// a per-instance cache that only saves database work.
type cache struct {
	mu   sync.Mutex
	max  int
	now  func() time.Time
	data map[string]cacheEntry
}

type cacheEntry struct {
	body      []byte
	ttl       time.Duration
	searchKey string // the title the answer is for ("" if unknown)
	expires   time.Time
}

func newCache(max int) *cache {
	return &cache{max: max, now: time.Now, data: make(map[string]cacheEntry, max)}
}

// get returns an unexpired entry.
func (c *cache) get(k string) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.data[k]
	if !ok || c.now().After(e.expires) {
		return cacheEntry{}, false
	}
	return e, true
}

// put stores e for e.ttl.
func (c *cache) put(k string, e cacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.data) >= c.max {
		now := c.now()
		for key, e := range c.data {
			if now.After(e.expires) {
				delete(c.data, key)
			}
		}
		for key := range c.data {
			if len(c.data) < c.max {
				break
			}
			delete(c.data, key)
		}
	}
	e.expires = c.now().Add(e.ttl)
	c.data[k] = e
}
