// Package cache is a small LRU cache with per-entry expiry for deterministic responses.
package cache

import (
	"container/list"
	"sync"
	"time"
)

type entry struct {
	key     string
	value   []byte
	expires time.Time
}

// LRU evicts the least recently used entry when full.
type LRU struct {
	mu    sync.Mutex
	max   int
	ttl   time.Duration
	now   func() time.Time
	order *list.List
	items map[string]*list.Element
}

// New returns a cache; now may be nil (wall clock).
func New(maxEntries int, ttl time.Duration, now func() time.Time) *LRU {
	if now == nil {
		now = time.Now
	}
	return &LRU{max: maxEntries, ttl: ttl, now: now, order: list.New(), items: map[string]*list.Element{}}
}

// Get returns a live entry.
func (c *LRU) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*entry) //nolint:forcetypeassert // only *entry is stored
	if c.now().After(e.expires) {
		c.order.Remove(el)
		delete(c.items, key)
		return nil, false
	}
	c.order.MoveToFront(el)
	return e.value, true
}

// Put stores a value, evicting the oldest entry when full.
func (c *LRU) Put(key string, value []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		e := el.Value.(*entry) //nolint:forcetypeassert // only *entry is stored
		e.value, e.expires = value, c.now().Add(c.ttl)
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&entry{key: key, value: value, expires: c.now().Add(c.ttl)})
	for c.order.Len() > c.max {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*entry).key) //nolint:forcetypeassert // only *entry is stored
	}
}

// Len returns the number of entries.
func (c *LRU) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}
