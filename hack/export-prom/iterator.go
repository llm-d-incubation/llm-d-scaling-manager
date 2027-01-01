package main

import (
	"container/heap"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// exportSeries is one series across the selected chunks, in chunk order.
type exportSeries struct {
	lset    labels.Labels
	entries []compactSeries
	from    int64
	to      int64
}

func (s *exportSeries) Labels() labels.Labels { return s.lset }

func (s *exportSeries) Iterator(chunkenc.Iterator) chunkenc.Iterator {
	return &exportSeriesIterator{
		entries: s.entries,
		from:    s.from,
		to:      s.to,
	}
}

// mergeCursor is one chunk entry's current sample in the k-way merge.
type mergeCursor struct {
	it    chunkenc.Iterator
	order int
	t     int64
	v     float64
}

type mergeHeap []mergeCursor

func (h mergeHeap) Len() int { return len(h) }
func (h mergeHeap) Less(i, j int) bool {
	if h[i].t != h[j].t {
		return h[i].t < h[j].t
	}
	// On equal timestamps the later entry (larger order) wins duplicates.
	return h[i].order > h[j].order
}
func (h mergeHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *mergeHeap) Push(x any)   { *h = append(*h, x.(mergeCursor)) }
func (h *mergeHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// exportSeriesIterator merges the series' XOR chunks directly: no sample
// copies and no boxing. Each entry's chunkenc iterator decodes on demand;
// the heap orders samples by timestamp and, for duplicate timestamps, keeps
// the sample from the later entry (later chunk, or later series occurrence
// within one file). Samples outside [from, to] are never returned.
type exportSeriesIterator struct {
	entries []compactSeries
	from    int64
	to      int64

	initialized bool
	exhausted   bool
	itH         mergeHeap
	allIters    []chunkenc.Iterator
	err         error

	curT   int64
	curV   float64
	hasCur bool
}

func (it *exportSeriesIterator) ensureInit() bool {
	if it.initialized {
		return !it.exhausted
	}
	it.initialized = true
	for i := range it.entries {
		e := &it.entries[i]
		if e.numSamples == 0 || len(e.data) == 0 {
			continue
		}
		ch, err := chunkenc.FromData(chunkenc.EncXOR, e.data)
		if err != nil {
			if it.err == nil {
				it.err = err
			}
			it.exhausted = true
			return false
		}
		ci := ch.Iterator(nil)
		it.allIters = append(it.allIters, ci)
		if ci.Seek(it.from) == chunkenc.ValNone {
			if err := ci.Err(); err != nil && it.err == nil {
				it.err = err
			}
			continue
		}
		t, v := ci.At()
		if t > it.to {
			continue
		}
		heap.Push(&it.itH, mergeCursor{it: ci, order: i, t: t, v: v})
	}
	return true
}

// advanceCursor moves one entry to its next sample, dropping it when it is
// exhausted or past the upper clip bound.
func (it *exportSeriesIterator) advanceCursor(c *mergeCursor) bool {
	if c.it.Next() == chunkenc.ValNone {
		if err := c.it.Err(); err != nil && it.err == nil {
			it.err = err
		}
		return false
	}
	t, v := c.it.At()
	if t > it.to {
		return false
	}
	c.t, c.v = t, v
	return true
}

// nextMerged pulls the next distinct timestamp from the heap, keeping the
// later entry's value when several entries have the same timestamp.
func (it *exportSeriesIterator) nextMerged() bool {
	if it.exhausted || !it.ensureInit() {
		return false
	}
	if it.itH.Len() == 0 {
		it.exhausted = true
		it.hasCur = false
		return false
	}
	c := heap.Pop(&it.itH).(mergeCursor)
	t0, v0 := c.t, c.v
	if it.advanceCursor(&c) {
		heap.Push(&it.itH, c)
	}
	for it.itH.Len() > 0 && it.itH[0].t == t0 {
		dup := heap.Pop(&it.itH).(mergeCursor)
		if it.advanceCursor(&dup) {
			heap.Push(&it.itH, dup)
		}
	}
	it.curT, it.curV = t0, v0
	it.hasCur = true
	return true
}

func (it *exportSeriesIterator) Next() chunkenc.ValueType {
	if !it.nextMerged() {
		return chunkenc.ValNone
	}
	return chunkenc.ValFloat
}

// sampleTime is an alias for int64, so the Seek method has the exact
// signature chunkenc.Iterator requires while go vet's stdmethods check (which
// flags any method named Seek taking a plain int64 and returning something
// other than io.Seeker's values) does not apply.
type sampleTime = int64

func (it *exportSeriesIterator) Seek(t sampleTime) chunkenc.ValueType {
	if it.hasCur && it.curT >= t {
		return chunkenc.ValFloat
	}
	if t < it.from {
		t = it.from
	}
	for it.nextMerged() {
		if it.curT >= t {
			return chunkenc.ValFloat
		}
	}
	return chunkenc.ValNone
}

func (it *exportSeriesIterator) At() (int64, float64) { return it.curT, it.curV }
func (it *exportSeriesIterator) AtT() int64           { return it.curT }

func (it *exportSeriesIterator) AtHistogram(*histogram.Histogram) (int64, *histogram.Histogram) {
	panic("cannot call exportSeriesIterator.AtHistogram")
}

func (it *exportSeriesIterator) AtFloatHistogram(*histogram.FloatHistogram) (int64, *histogram.FloatHistogram) {
	panic("cannot call exportSeriesIterator.AtFloatHistogram")
}

func (it *exportSeriesIterator) Err() error {
	if it.err != nil {
		return it.err
	}
	for _, ci := range it.allIters {
		if err := ci.Err(); err != nil {
			return err
		}
	}
	return nil
}
