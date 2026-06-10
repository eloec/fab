package adapter

import (
	"context"
	"sync"
	"time"
)

// MemoryCache is the stdlib-only cache implementation (elo_adapters.md §2
// lists elasticache/redis/memcached as the SDK-backed providers; "memory" is
// the in-process choice for dev and single-replica deployments). Entries
// expire lazily on Get.
type MemoryCache struct {
	mu    sync.Mutex
	items map[string]cacheItem
	// now is injectable for expiry tests.
	now func() time.Time
}

type cacheItem struct {
	value     []byte
	expiresAt time.Time // zero → no expiry
}

// NewMemoryCache returns an empty MemoryCache.
func NewMemoryCache() *MemoryCache {
	return &MemoryCache{items: map[string]cacheItem{}, now: time.Now}
}

// Facade returns FacadeCache.
func (*MemoryCache) Facade() Facade { return FacadeCache }

// Name returns "memory".
func (*MemoryCache) Name() string { return "memory" }

// Get returns the value for key if present and unexpired.
func (c *MemoryCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.items[key]
	if !ok {
		return nil, false, nil
	}
	if !it.expiresAt.IsZero() && c.now().After(it.expiresAt) {
		delete(c.items, key)
		return nil, false, nil
	}
	return append([]byte(nil), it.value...), true, nil
}

// Set stores value under key. ttlSeconds <= 0 disables expiry.
func (c *MemoryCache) Set(_ context.Context, key string, value []byte, ttlSeconds int) error {
	it := cacheItem{value: append([]byte(nil), value...)}
	if ttlSeconds > 0 {
		it.expiresAt = c.now().Add(time.Duration(ttlSeconds) * time.Second)
	}
	c.mu.Lock()
	c.items[key] = it
	c.mu.Unlock()
	return nil
}

// Delete removes key.
func (c *MemoryCache) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
	return nil
}

// SetClock replaces the time source. Tests use it to fast-forward expiry.
func (c *MemoryCache) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

func init() {
	Default().Register(FacadeCache, "memory", func(Config) (Adapter, error) {
		return NewMemoryCache(), nil
	})
}
