package whatifapi

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
)

// lru is a least-recently-used cache of at most size entries and, with
// weigh, at most maxWeight in all (the newest entry is kept whatever it
// weighs). Its entries are immutable once added, so a reader holds one
// without the lock.
type lru[V any] struct {
	mu    sync.Mutex
	size  int
	order *list.List
	items map[string]*list.Element
	// weigh is an entry's weight, nil for a cache bounded by count alone;
	// weight is the entries' total.
	weigh             func(V) int
	weight, maxWeight int
	// evicted, where set, is told each entry evict drops, under the lock:
	// for an entry that holds something to let go of.
	evicted func(V)
}

// lruItem is one entry: its key, for eviction, and its value.
type lruItem[V any] struct {
	key   string
	value V
}

// newLRU is an empty cache of at most size entries, 1 at least.
func newLRU[V any](size int) *lru[V] {
	return &lru[V]{size: max(size, 1), order: list.New(), items: map[string]*list.Element{}}
}

// newWeighedLRU is an empty cache of at most size entries weighing at most
// maxWeight in all, each weighed by weigh.
func newWeighedLRU[V any](size, maxWeight int, weigh func(V) int) *lru[V] {
	c := newLRU[V](size)
	c.weigh, c.maxWeight = weigh, maxWeight
	return c
}

// weighOf is v's weight, 0 in a cache bounded by count alone.
func (c *lru[V]) weighOf(v V) int {
	if c.weigh == nil {
		return 0
	}
	return c.weigh(v)
}

// put sets key to value, replacing what it held: for an entry that lapses
// (a review's answer), where add would keep the stale one.
func (c *lru[V]) put(key string, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[key]; ok {
		c.weight += c.weighOf(value) - c.weighOf(e.Value.(lruItem[V]).value)
		e.Value = lruItem[V]{key: key, value: value}
		c.order.MoveToFront(e)
		c.evict()
		return
	}
	c.items[key] = c.order.PushFront(lruItem[V]{key: key, value: value})
	c.weight += c.weighOf(value)
	c.evict()
}

// evict drops the least used entries past size, and past maxWeight but the
// newest. The caller holds the lock.
func (c *lru[V]) evict() {
	for c.order.Len() > c.size || (c.weigh != nil && c.weight > c.maxWeight && c.order.Len() > 1) {
		last := c.order.Back()
		c.order.Remove(last)
		item := last.Value.(lruItem[V])
		c.weight -= c.weighOf(item.value)
		delete(c.items, item.key)
		if c.evicted != nil {
			c.evicted(item.value)
		}
	}
}

// values is every entry, the most recently used first, none marked as used.
func (c *lru[V]) values() []V {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]V, 0, c.order.Len())
	for e := c.order.Front(); e != nil; e = e.Next() {
		out = append(out, e.Value.(lruItem[V]).value)
	}
	return out
}

// grow raises the entries the cache holds to size, where it held fewer.
func (c *lru[V]) grow(size int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.size = max(c.size, size)
}

// bytes is how much the cache weighs.
func (c *lru[V]) bytes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.weight
}

// len is how many entries the cache holds.
func (c *lru[V]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// get is the value at key, marked as used.
func (c *lru[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[key]; ok {
		c.order.MoveToFront(e)
		return e.Value.(lruItem[V]).value, true
	}
	var zero V
	return zero, false
}

// add sets key to value, evicting the least used entry past size. A key
// already present keeps its value: entries are immutable, and two callers
// that priced the same key priced the same value.
func (c *lru[V]) add(key string, value V) V {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[key]; ok {
		c.order.MoveToFront(e)
		return e.Value.(lruItem[V]).value
	}
	c.items[key] = c.order.PushFront(lruItem[V]{key: key, value: value})
	c.weight += c.weighOf(value)
	c.evict()
	return value
}

// Cache is the server's least-recently-used cache, for a Resolver's own
// use: at most size entries weighing at most maxWeight in all, the newest
// kept whatever it weighs. Its values are immutable once put.
type Cache[V any] struct{ c *lru[V] }

// NewCache is an empty Cache of at most size entries weighing at most
// maxWeight in all, each weighed by weigh.
func NewCache[V any](size, maxWeight int, weigh func(V) int) *Cache[V] {
	return &Cache[V]{c: newWeighedLRU(size, maxWeight, weigh)}
}

// Get is the value at key, marked as used.
func (c *Cache[V]) Get(key string) (V, bool) { return c.c.get(key) }

// Put sets key to value, replacing what it held.
func (c *Cache[V]) Put(key string, value V) { c.c.put(key, value) }

// Bytes is how much the cache weighs.
func (c *Cache[V]) Bytes() int { return c.c.bytes() }

// Len is how many entries the cache holds.
func (c *Cache[V]) Len() int { return c.c.len() }

// contentID is "sha256:" and the hash of v's JSON, prefixed by kind, so that
// an inputs id and a scenario id never collide.
func contentID(kind string, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		// Every value hashed here is a plain struct of the package's own
		// types; one that does not marshal is a bug, not a request.
		panic(err)
	}
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write(b)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// curveKey names a fleet's curve set: the inputs, every knob but the
// headroom, which moves only the cap marker, and whether TPOT is drawn.
func curveKey(inputsID string, k Knobs, tpot bool) string {
	k.Headroom = 0
	return contentID("curves", struct {
		InputsID string
		Knobs    Knobs
		TPOT     bool
	}{inputsID, k, tpot})
}
