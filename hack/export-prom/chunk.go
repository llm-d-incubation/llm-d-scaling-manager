package main

import (
	"container/list"
	"fmt"
	"math"
	"sync"
	"unsafe"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// labelSet is one interned label set, shared by every chunk that contains a
// series with these labels. refs counts the compactSeries entries holding it;
// size is the real byte cost charged to the cache while the entry is pooled.
type labelSet struct {
	lset   labels.Labels
	key    string
	size   int64
	refs   int
	inPool bool
}

// compactSeries is one series of a decoded chunk: its shared label set and
// its samples in a Prometheus XOR chunk. data is nil when the series has no
// samples.
type compactSeries struct {
	lset       *labelSet
	data       []byte
	numSamples int
	minT       int64
	maxT       int64
}

// decodedChunk is one export file decoded in memory as compact XOR chunks.
// size is the chunk's accounted bytes excluding shared label sets (those are
// accounted once in the cache's label pool).
type decodedChunk struct {
	metric     string
	startMs    int64
	series     []compactSeries
	size       int64
	minT       int64
	maxT       int64
	hasSamples bool
}

// labelSetSize is the real byte cost of one interned label set: the Label
// structs, the string backing bytes, the intern key and the entry struct.
func labelSetSize(lset labels.Labels, key string) int64 {
	n := int64(cap(lset))*int64(unsafe.Sizeof(labels.Label{})) +
		int64(len(key)) + int64(unsafe.Sizeof(labelSet{}))
	for _, l := range lset {
		n += int64(len(l.Name) + len(l.Value))
	}
	return n
}

// maxSamplesPerXORChunk is the most samples one Prometheus XOR chunk holds
// (chunkenc's iterator counts samples in a uint16).
const maxSamplesPerXORChunk = math.MaxUint16

type encodedPiece struct {
	data       []byte
	minT       int64
	maxT       int64
	numSamples int
}

// encodeCompactSeriesPieces packs one series' samples (already normalized:
// sorted and duplicate timestamps resolved later-wins) into one or more XOR
// chunks, splitting a series with more than 65535 samples in one file across
// several chunks instead of refusing valid data. Each data slice is a
// right-sized copy.
func encodeCompactSeriesPieces(samples []sample) ([]encodedPiece, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	var out []encodedPiece
	for start := 0; start < len(samples); start += maxSamplesPerXORChunk {
		end := start + maxSamplesPerXORChunk
		if end > len(samples) {
			end = len(samples)
		}
		part := samples[start:end]
		ch := chunkenc.NewXORChunk()
		app, err := ch.Appender()
		if err != nil {
			return nil, err
		}
		for _, s := range part {
			app.Append(s.T, s.V)
		}
		ch.Compact()
		b := ch.Bytes()
		data := append([]byte(nil), b...)
		out = append(out, encodedPiece{
			data:       data,
			minT:       part[0].T,
			maxT:       part[len(part)-1].T,
			numSamples: len(part),
		})
	}
	return out, nil
}

// decodeChunk streams and decodes one chunk member, validating it lazily
// against its metric group. Member bytes are never read whole into memory.
func decodeChunk(src exportSource, ref chunkRef, expectedMetric string, cache *chunkCache) (*decodedChunk, error) {
	rc, err := src.Open(ref.raw)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	res, err := parseMemberStream(rc, streamOptions{
		wantSamples:    true,
		wantLabels:     true,
		expectedMetric: expectedMetric,
		cache:          cache,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ref.raw, err)
	}
	size := int64(unsafe.Sizeof(decodedChunk{})) + int64(len(res.Metric))
	size += int64(cap(res.Series)) * int64(unsafe.Sizeof(compactSeries{}))
	for i := range res.Series {
		size += int64(len(res.Series[i].data))
	}
	return &decodedChunk{
		metric:     res.Metric,
		startMs:    ref.startMs,
		series:     res.Series,
		size:       size,
		minT:       res.MinT,
		maxT:       res.MaxT,
		hasSamples: res.HasSamples,
	}, nil
}

// chunkCache is an LRU of decoded chunks bounded by real bytes: chunk data +
// series metadata + interned label sets. Eviction releases the cache's
// references only; in-flight queries keep their chunks alive through Go's GC.
type chunkCache struct {
	mu       sync.Mutex
	maxBytes int64
	curBytes int64
	ll       *list.List
	items    map[string]*list.Element
	labels   map[string]*labelSet
}

type cacheItem struct {
	key   string
	chunk *decodedChunk
}

func newChunkCache(cacheMB int) *chunkCache {
	max := int64(0)
	if cacheMB > 0 {
		max = int64(cacheMB) << 20
	}
	return &chunkCache{maxBytes: max, ll: list.New(), items: map[string]*list.Element{}, labels: map[string]*labelSet{}}
}

// internLabels returns the shared label set for lset, incrementing its refs.
// The caller owns one reference per compactSeries.
func (c *chunkCache) internLabels(lset labels.Labels) *labelSet {
	key := lset.String()
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.labels[key]; e != nil {
		e.refs++
		return e
	}
	e := &labelSet{lset: lset, key: key, size: labelSetSize(lset, key), refs: 1, inPool: true}
	c.labels[key] = e
	c.curBytes += e.size
	return e
}

// releaseLabelsLocked drops one reference; the lock is held.
func (c *chunkCache) releaseLabelsLocked(e *labelSet) {
	if e == nil {
		return
	}
	e.refs--
	if e.refs <= 0 && e.inPool {
		delete(c.labels, e.key)
		c.curBytes -= e.size
		e.inPool = false
	}
}

func (c *chunkCache) releaseChunkLabelsLocked(ch *decodedChunk) {
	if ch == nil {
		return
	}
	for i := range ch.series {
		c.releaseLabelsLocked(ch.series[i].lset)
	}
}

func (c *chunkCache) Get(key string) *decodedChunk {
	if c.maxBytes <= 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil
	}
	c.ll.MoveToFront(el)
	return el.Value.(*cacheItem).chunk
}

// Put inserts a chunk, evicting LRU chunks until the accounted bytes fit. A
// chunk that cannot be cached has its label references released.
func (c *chunkCache) Put(key string, ch *decodedChunk) {
	if ch == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maxBytes <= 0 || ch.size > c.maxBytes {
		c.releaseChunkLabelsLocked(ch)
		return
	}
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		if el.Value.(*cacheItem).chunk != ch {
			c.releaseChunkLabelsLocked(ch)
		}
		return
	}
	for c.curBytes+ch.size > c.maxBytes && c.ll.Len() > 0 {
		back := c.ll.Back()
		it := back.Value.(*cacheItem)
		c.ll.Remove(back)
		delete(c.items, it.key)
		c.curBytes -= it.chunk.size
		c.releaseChunkLabelsLocked(it.chunk)
	}
	if c.curBytes+ch.size > c.maxBytes {
		c.releaseChunkLabelsLocked(ch)
		return
	}
	el := c.ll.PushFront(&cacheItem{key: key, chunk: ch})
	c.items[key] = el
	c.curBytes += ch.size
}

// Len reports how many chunks are cached (for tests).
func (c *chunkCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// Bytes reports the accounted cache bytes (chunk bytes + labels + overhead).
func (c *chunkCache) Bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.curBytes
}
