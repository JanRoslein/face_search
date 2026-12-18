package main

import (
	"container/list"
	"strings"
	"sync"
	"time"
)

// TTLCache is a small in-memory LRU with per-entry expiry.
// Used for access checks and dashboard stats so concurrent users do not
// hammer Postgres; entries are invalidated explicitly on mutations.
type TTLCache struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[string]*list.Element
	order *list.List
	byKey map[string]time.Time
}

type cacheEntry struct {
	key string
	val any
}

func NewTTLCache(ttl time.Duration) *TTLCache {
	return &TTLCache{ttl: ttl, items: map[string]*list.Element{}, order: list.New(), byKey: map[string]time.Time{}}
}

func (c *TTLCache) Get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	exp, ok := c.byKey[key]
	if !ok || time.Now().After(exp) {
		c.removeLocked(el)
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*cacheEntry).val, true
}

func (c *TTLCache) Set(key string, val any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value = &cacheEntry{key: key, val: val}
		c.order.MoveToFront(el)
		c.byKey[key] = time.Now().Add(c.ttl)
		return
	}
	el := c.order.PushFront(&cacheEntry{key: key, val: val})
	c.items[key] = el
	c.byKey[key] = time.Now().Add(c.ttl)
}

func (c *TTLCache) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.removeLocked(el)
	}
}

// DeleteSuffix removes all entries whose key ends with suffix.
func (c *TTLCache) DeleteSuffix(suffix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, el := range c.items {
		if strings.HasSuffix(key, suffix) {
			c.removeLocked(el)
		}
	}
}

func (c *TTLCache) removeLocked(el *list.Element) {
	c.order.Remove(el)
	key := el.Value.(*cacheEntry).key
	delete(c.items, key)
	delete(c.byKey, key)
}

// app-level caches
var (
	cacheAccess = NewTTLCache(30 * time.Second) // "acc:<userID>:<caseID>" -> bool
	cacheStats  = NewTTLCache(20 * time.Second) // dashboard/admin stats rows
)
