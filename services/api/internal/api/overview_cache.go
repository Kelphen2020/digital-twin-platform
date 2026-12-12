package api

import (
	"sync"
	"time"
)

// overviewCache is a tiny TTL cache for the overview payload (P45.0). The
// dashboard polls every 30 seconds; a few seconds of staleness is invisible to
// operators but removes duplicate aggregation work when several clients watch
// the same tenant.
type overviewCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]overviewCacheEntry
}

type overviewCacheEntry struct {
	payload   tenantOverview
	expiresAt time.Time
}

// newOverviewCache builds a cache with the given TTL (0 disables it).
func newOverviewCache(ttl time.Duration) *overviewCache {
	return &overviewCache{ttl: ttl, entries: make(map[string]overviewCacheEntry)}
}

// get returns a cached payload when it is still fresh.
func (c *overviewCache) get(key string) (tenantOverview, bool) {
	if c.ttl <= 0 {
		return tenantOverview{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || time.Now().After(entry.expiresAt) {
		if ok {
			delete(c.entries, key)
		}
		return tenantOverview{}, false
	}
	return entry.payload, true
}

// put stores a payload, evicting expired entries opportunistically so the map
// cannot grow without bound on long-running processes with many tenants.
func (c *overviewCache) put(key string, payload tenantOverview) {
	if c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.entries) > 256 {
		for existing, entry := range c.entries {
			if now.After(entry.expiresAt) {
				delete(c.entries, existing)
			}
		}
	}
	c.entries[key] = overviewCacheEntry{payload: payload, expiresAt: now.Add(c.ttl)}
}

// overviewCacheEnabled reports whether caching is active.
func (s *Server) overviewCacheEnabled() bool {
	return s.overviewCache != nil && s.overviewCache.ttl > 0
}

// SetOverviewCacheTTL configures the overview cache lifetime (0 disables it).
func (s *Server) SetOverviewCacheTTL(ttl time.Duration) {
	s.overviewCache = newOverviewCache(ttl)
}
