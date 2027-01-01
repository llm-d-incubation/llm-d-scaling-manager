package main

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/util/annotations"
)

// exportStore is the file-backed storage.Queryable. Queries read only the
// chunks whose measured [min,max] sample range overlaps the selector's window.
type exportStore struct {
	src      exportSource
	idx      *exportIndex
	cache    *chunkCache
	lookback time.Duration

	decodeSem chan struct{}

	inflightMu sync.Mutex
	inflight   map[string]*decodeCall

	decodeFn func(src exportSource, ref chunkRef, expectedMetric string, cache *chunkCache) (*decodedChunk, error)
}

type decodeCall struct {
	done chan struct{}
	ch   *decodedChunk
	err  error
}

func newExportStore(src exportSource, idx *exportIndex, cacheMB int, lookback time.Duration) *exportStore {
	return newExportStoreWithDecodes(src, idx, cacheMB, lookback, 4)
}

func newExportStoreWithDecodes(src exportSource, idx *exportIndex, cacheMB int, lookback time.Duration, maxDecodes int) *exportStore {
	if maxDecodes < 1 {
		maxDecodes = 1
	}
	return &exportStore{
		src:       src,
		idx:       idx,
		cache:     newChunkCache(cacheMB),
		lookback:  lookback,
		decodeSem: make(chan struct{}, maxDecodes),
		inflight:  map[string]*decodeCall{},
		decodeFn:  decodeChunk,
	}
}

func (s *exportStore) Querier(mint, maxt int64) (storage.Querier, error) {
	return &exportQuerier{store: s, mint: mint, maxt: maxt}, nil
}

func (s *exportStore) lookbackMs() int64 {
	return int64(s.lookback / time.Millisecond)
}

// getChunk returns the decoded chunk for ref, decoding it at most once per
// key at a time (singleflight) and at most maxDecodes collaboratively. All
// waiters for the same chunk share the leader's result.
func (s *exportStore) getChunk(mi *metricIndex, ref chunkRef) (*decodedChunk, error) {
	key := ref.raw
	if ch := s.cache.Get(key); ch != nil {
		return ch, nil
	}
	s.inflightMu.Lock()
	if call := s.inflight[key]; call != nil {
		s.inflightMu.Unlock()
		<-call.done
		return call.ch, call.err
	}
	call := &decodeCall{done: make(chan struct{})}
	s.inflight[key] = call
	s.inflightMu.Unlock()

	ch, err := s.decodeOnce(mi, ref, key)

	s.inflightMu.Lock()
	call.ch, call.err = ch, err
	delete(s.inflight, key)
	close(call.done)
	s.inflightMu.Unlock()
	return ch, err
}

func (s *exportStore) decodeOnce(mi *metricIndex, ref chunkRef, key string) (*decodedChunk, error) {
	s.decodeSem <- struct{}{}
	defer func() { <-s.decodeSem }()
	if ch := s.cache.Get(key); ch != nil {
		return ch, nil
	}
	ch, err := s.decodeFn(s.src, ref, mi.name, s.cache)
	if err != nil {
		return nil, err
	}
	s.cache.Put(key, ch)
	return ch, nil
}

// getChunkByName decodes a chunk of an indexed metric by name (used by the
// startup self-check).
func (s *exportStore) getChunkByName(name string, ref chunkRef) (*decodedChunk, error) {
	mi := s.idx.metrics[name]
	if mi == nil {
		return nil, nil
	}
	return s.getChunk(mi, ref)
}

type exportQuerier struct {
	store      *exportStore
	mint, maxt int64
}

type errSeriesSet struct{ err error }

func (e *errSeriesSet) Next() bool                        { return false }
func (e *errSeriesSet) At() storage.Series                { return nil }
func (e *errSeriesSet) Err() error                        { return e.err }
func (e *errSeriesSet) Warnings() annotations.Annotations { return nil }

type selectGroup struct {
	lset    labels.Labels
	entries []compactSeries
}

// Select returns the series matching matchers from the chunks overlapping
// [hints.Start - lookback, hints.End]. Each returned series iterates the
// cached XOR chunks directly, merged in chunk order with later timestamps
// winning duplicates, clipped to [from, to].
func (q *exportQuerier) Select(ctx context.Context, _ bool, hints *storage.SelectHints, matchers ...*labels.Matcher) storage.SeriesSet {
	start, end := q.mint, q.maxt
	if hints != nil {
		start, end = hints.Start, hints.End
	}
	lb := q.store.lookbackMs()
	from := start - lb
	if lb > 0 && start < math.MinInt64+lb {
		from = math.MinInt64
	}
	to := end

	names := q.store.idx.metricCandidates(matchers)
	groups := map[string]*selectGroup{}
	for _, name := range names {
		mi := q.store.idx.metrics[name]
		if mi == nil {
			continue
		}
		for _, ref := range mi.chunks {
			if err := ctx.Err(); err != nil {
				return &errSeriesSet{err: promql.ErrStorage{Err: err}}
			}
			if ref.samples == 0 || ref.maxT < from || ref.minT > to {
				continue
			}
			ch, err := q.store.getChunk(mi, ref)
			if err != nil {
				return &errSeriesSet{err: promql.ErrStorage{Err: err}}
			}
			for si := range ch.series {
				s := &ch.series[si]
				if !matchesAll(s.lset.lset, matchers) {
					continue
				}
				g := groups[s.lset.key]
				if g == nil {
					g = &selectGroup{lset: s.lset.lset}
					groups[s.lset.key] = g
				}
				g.entries = append(g.entries, *s)
			}
		}
	}

	series := make([]storage.Series, 0, len(groups))
	for _, g := range groups {
		hasSamples := false
		for i := range g.entries {
			if g.entries[i].numSamples > 0 {
				hasSamples = true
				break
			}
		}
		if !hasSamples {
			continue
		}
		series = append(series, &exportSeries{
			lset:    g.lset,
			entries: g.entries,
			from:    from,
			to:      to,
		})
	}
	sort.Slice(series, func(i, j int) bool {
		return labels.Compare(series[i].Labels(), series[j].Labels()) < 0
	})
	return &seriesSet{series: series, idx: -1}
}

func matchesAll(lset labels.Labels, matchers []*labels.Matcher) bool {
	for _, m := range matchers {
		if !m.Matches(lset.Get(m.Name)) {
			return false
		}
	}
	return true
}

// seriesSet implements storage.SeriesSet.
type seriesSet struct {
	series []storage.Series
	idx    int // next index; starts at -1
}

func (s *seriesSet) Next() bool {
	s.idx++
	return s.idx < len(s.series)
}

func (s *seriesSet) At() storage.Series {
	if s.idx < 0 || s.idx >= len(s.series) {
		return nil
	}
	return s.series[s.idx]
}

func (s *seriesSet) Err() error                        { return nil }
func (s *seriesSet) Warnings() annotations.Annotations { return nil }

// seriesLabelsInRange collects the label sets of series matching matchers in
// chunks overlapping [q.mint, q.maxt] (no lookback expansion).
func (q *exportQuerier) seriesLabelsInRange(matchers []*labels.Matcher) ([]labels.Labels, error) {
	names := q.store.idx.metricCandidates(matchers)
	seen := map[string]labels.Labels{}
	for _, name := range names {
		mi := q.store.idx.metrics[name]
		if mi == nil {
			continue
		}
		for _, ref := range mi.chunks {
			if ref.samples == 0 || ref.maxT < q.mint || ref.minT > q.maxt {
				continue
			}
			ch, err := q.store.getChunk(mi, ref)
			if err != nil {
				return nil, err
			}
			for si := range ch.series {
				if ch.series[si].numSamples == 0 {
					continue // consistent with Select: zero-sample series are dropped
				}
				ls := ch.series[si].lset
				if !matchesAll(ls.lset, matchers) {
					continue
				}
				if _, ok := seen[ls.key]; !ok {
					seen[ls.key] = ls.lset
				}
			}
		}
	}
	out := make([]labels.Labels, 0, len(seen))
	for _, l := range seen {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return labels.Compare(out[i], out[j]) < 0 })
	return out, nil
}

func (q *exportQuerier) LabelNames(_ context.Context, hints *storage.LabelHints, matchers ...*labels.Matcher) ([]string, annotations.Annotations, error) {
	lsets, err := q.seriesLabelsInRange(matchers)
	if err != nil {
		return nil, nil, err
	}
	names := map[string]bool{}
	for _, ls := range lsets {
		for _, l := range ls {
			if l.Value != "" {
				names[l.Name] = true
			}
		}
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	if hints != nil && hints.Limit > 0 && len(out) > hints.Limit {
		out = out[:hints.Limit]
	}
	return out, nil, nil
}

func (q *exportQuerier) LabelValues(_ context.Context, name string, hints *storage.LabelHints, matchers ...*labels.Matcher) ([]string, annotations.Annotations, error) {
	lsets, err := q.seriesLabelsInRange(matchers)
	if err != nil {
		return nil, nil, err
	}
	vals := map[string]bool{}
	for _, ls := range lsets {
		if v := ls.Get(name); v != "" {
			vals[v] = true
		}
	}
	out := make([]string, 0, len(vals))
	for v := range vals {
		out = append(out, v)
	}
	sort.Strings(out)
	if hints != nil && hints.Limit > 0 && len(out) > hints.Limit {
		out = out[:hints.Limit]
	}
	return out, nil, nil
}

func (q *exportQuerier) Close() error { return nil }
