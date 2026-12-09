package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The server keeps what it read of a Prometheus window (heldWindow), so
// that the next read of a later window asks Prometheus only for the cycles
// it has not read yet. A capture asks each expression once, as a range
// query over the window (whatifsource windowAPI), and a range query
// evaluates its expression at each step on its own: the samples at an
// instant do not depend on where the range began. A range query over
// [from, to] is therefore answered from the samples held for it in
// [from, held end], joined with a range query over (held end, to] only,
// and the capture reads the same samples a read of the whole window would
// (TestWindowRanges_TheRefreshIsTheFullRead). The window ends 30 s back
// (liveSettle), so a step is read once its scrapes have landed.
//
// A query asked with a start before what is held, or past its end by more
// than a step, is asked in full. The held samples are pruned to each
// read's window, and a query the read did not ask is dropped.

// maxRangeQueries bounds the range queries the server asks of Prometheus
// at once, over every read: the collector asks a step's queries all at
// once, and a Grafana proxy queues them past a few.
const maxRangeQueries = 4

// heldRange is one range query's samples held: the query, its step, and
// the span they cover. A value is never changed once kept: a read that
// extends it keeps a new one.
type heldRange struct {
	Query   string                `json:"query"`
	StepMS  int64                 `json:"stepMs"`
	From    time.Time             `json:"from"`
	To      time.Time             `json:"to"`
	Streams []*model.SampleStream `json:"streams"`
}

// rangeKey names a range query among those held: its PromQL, its step and
// the phase of its start on the step grid (a start off the grid of what is
// held reads other instants).
func rangeKey(query string, step time.Duration, start time.Time) string {
	ms := step.Milliseconds()
	phase := int64(0)
	if ms > 0 {
		phase = start.UnixMilli() % ms
	}
	return query + "\x00" + strconv.FormatInt(ms, 10) + "\x00" + strconv.FormatInt(phase, 10)
}

// key is r's rangeKey.
func (r *heldRange) key() string {
	return rangeKey(r.Query, time.Duration(r.StepMS)*time.Millisecond, r.From)
}

// slice is the streams' samples in [from, to], both ends included, and the
// streams that hold any: what a range query over that span answers.
func (r *heldRange) slice(from, to time.Time) model.Matrix {
	lo, hi := model.TimeFromUnixNano(from.UnixNano()), model.TimeFromUnixNano(to.UnixNano())
	out := model.Matrix{}
	for _, s := range r.Streams {
		v := s.Values[sort.Search(len(s.Values), func(i int) bool { return s.Values[i].Timestamp >= lo }):]
		v = v[:sort.Search(len(v), func(i int) bool { return v[i].Timestamp > hi })]
		h := s.Histograms[sort.Search(len(s.Histograms), func(i int) bool { return s.Histograms[i].Timestamp >= lo }):]
		h = h[:sort.Search(len(h), func(i int) bool { return h[i].Timestamp > hi })]
		if len(v) == 0 && len(h) == 0 {
			continue
		}
		out = append(out, &model.SampleStream{Metric: s.Metric, Values: v, Histograms: h})
	}
	return out
}

// extended is r with the samples of m, a range query over (r.To, to],
// appended: a series m holds and r does not joins in the place a range
// query over the whole span puts it, by its labels, where r's are in that
// order.
func (r *heldRange) extended(m model.Matrix, to time.Time) *heldRange {
	out := &heldRange{Query: r.Query, StepMS: r.StepMS, From: r.From, To: to, Streams: make([]*model.SampleStream, 0, len(r.Streams))}
	at := map[model.Fingerprint]int{}
	for _, s := range r.Streams {
		at[s.Metric.Fingerprint()] = len(out.Streams)
		out.Streams = append(out.Streams, &model.SampleStream{Metric: s.Metric, Values: s.Values, Histograms: s.Histograms})
	}
	sorted := sort.IsSorted(model.Matrix(r.Streams))
	for _, s := range m {
		if i, ok := at[s.Metric.Fingerprint()]; ok {
			o := out.Streams[i]
			// A new slice each: the held one is never written.
			o.Values = slices.Concat(o.Values, s.Values)
			o.Histograms = slices.Concat(o.Histograms, s.Histograms)
			continue
		}
		at[s.Metric.Fingerprint()] = len(out.Streams)
		out.Streams = append(out.Streams, &model.SampleStream{Metric: s.Metric, Values: s.Values, Histograms: s.Histograms})
	}
	if sorted {
		sort.Stable(model.Matrix(out.Streams))
	}
	return out
}

// pruned is r without the samples before from, nil where none is left.
func (r *heldRange) pruned(from time.Time) *heldRange {
	if !r.From.Before(from) {
		return r
	}
	if r.To.Before(from) {
		return nil
	}
	// The first instant on r's grid at or after from.
	k := (from.Sub(r.From).Milliseconds() + r.StepMS - 1) / r.StepMS
	start := r.From.Add(time.Duration(k*r.StepMS) * time.Millisecond)
	return &heldRange{Query: r.Query, StepMS: r.StepMS, From: start, To: r.To, Streams: r.slice(start, r.To)}
}

// heldWindow is what the server read of one Prometheus and namespace: each
// range query's samples by rangeKey, and where they came from.
type heldWindow struct {
	mu     sync.Mutex
	ranges map[string]*heldRange
	// to is the end of the last window read whole, zero before one is.
	to time.Time
	// at is when what is held was read, and fromDisk that it was loaded
	// from the disk copy, written then.
	at       time.Time
	fromDisk bool
	// file is where the ranges are kept on disk, "" for memory only;
	// loaded says the disk copy was read, or tried.
	file   string
	loaded bool
	// now is the server's clock.
	now func() time.Time
	// floor, set where the window learns from an anchor, is kept by every
	// read: no sample from floor on is pruned (keep).
	floor time.Time
	// generated is the recordings the last reads generated, the newest
	// first, at most generatedKept: kept for a read of the same window
	// with the same capture options (generatedKey). The samples of a window
	// that ended do not change, so neither does what is captured and
	// generated from them.
	generated []generatedWindow
}

// generatedKept is the most recordings a heldWindow keeps generated: the
// span the inputs learn from, and the window shown, which the controller
// is replayed over.
const generatedKept = 2

// generatedWindow is a recording generated from a window: its key
// (generatedKey) and bytes.
type generatedWindow struct {
	key       string
	recording []byte
}

// reusable is the recording generated under key, nil where none kept is.
func (h *heldWindow) reusable(key string) []byte {
	if key == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.generated {
		if g.key == key {
			return g.recording
		}
	}
	return nil
}

// keepGenerated keeps recording as the one generated under key, the
// newest.
func (h *heldWindow) keepGenerated(key string, recording []byte) {
	if key == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := []generatedWindow{{key: key, recording: recording}}
	for _, g := range h.generated {
		if g.key != key && len(kept) < generatedKept {
			kept = append(kept, g)
		}
	}
	h.generated = kept
}

// heldStats is the readStats of a read answered whole from the recording
// generated before (reusable): nothing asked, every range held.
func (h *heldWindow) heldStats() readStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	return readStats{heldTo: h.to, heldAt: h.at, fromDisk: h.fromDisk, answered: len(h.ranges), reused: true}
}

// newHeldWindow is an empty heldWindow kept in file ("" none), on the
// clock now.
func newHeldWindow(file string, now func() time.Time) *heldWindow {
	return &heldWindow{ranges: map[string]*heldRange{}, file: file, now: now}
}

// rangeReader is a Prometheus API whose range queries are answered from
// held where it holds them, and asked of prom for the rest, at most
// cap(slots) at once. Every other call is prom's.
type rangeReader struct {
	promv1.API
	held  *heldWindow
	slots chan struct{}

	mu sync.Mutex
	// asked is the range keys this read asked, kept by keep; tails and
	// full count the range queries asked of Prometheus, those over the
	// cycles past what was held and those over the whole span; answered
	// those answered from held alone.
	asked                 map[string]bool
	tails, full, answered int
	maxInFlight, inFlight int
	// heldTo, heldAt and fromDisk are what was held when the read began:
	// its window's end, when it was read, and whether from the disk copy.
	heldTo, heldAt time.Time
	fromDisk       bool
}

// reader is a rangeReader over held, asking prom, at most cap(slots)
// range queries at once.
func (h *heldWindow) reader(prom promv1.API, slots chan struct{}) *rangeReader {
	r := &rangeReader{API: prom, held: h, slots: slots, asked: map[string]bool{}}
	h.mu.Lock()
	defer h.mu.Unlock()
	r.heldTo, r.heldAt, r.fromDisk = h.to, h.at, h.fromDisk
	return r
}

// QueryRange implements promv1.API: from held where it holds the span,
// joined with a range query over the cycles past what it holds, else a
// range query over the whole span.
func (r *rangeReader) QueryRange(ctx context.Context, query string, rg promv1.Range, opts ...promv1.Option) (model.Value, promv1.Warnings, promv1.Infos, error) {
	k := rangeKey(query, rg.Step, rg.Start)
	r.mu.Lock()
	r.asked[k] = true
	r.mu.Unlock()
	r.held.mu.Lock()
	e := r.held.ranges[k]
	if e != nil && (rg.Start.Before(e.From) || rg.Start.After(e.To.Add(rg.Step))) {
		e = nil
	}
	if e != nil && !rg.End.After(e.To) {
		out := e.slice(rg.Start, rg.End)
		r.held.mu.Unlock()
		r.count(func() { r.answered++ })
		return out, nil, nil, nil
	}
	r.held.mu.Unlock()
	from := rg.Start
	if e != nil && e.To.Add(rg.Step).After(from) {
		from = e.To.Add(rg.Step)
	}
	val, warn, infos, err := r.ask(ctx, query, promv1.Range{Start: from, End: rg.End, Step: rg.Step}, opts...)
	if err != nil {
		return val, warn, infos, err
	}
	m, ok := val.(model.Matrix)
	if !ok {
		// Not a matrix (an empty answer, or a scalar): answered as it is,
		// and nothing is kept.
		return val, warn, infos, err
	}
	var kept *heldRange
	if e != nil {
		kept = e.extended(m, rg.End)
		r.count(func() { r.tails++ })
	} else {
		kept = &heldRange{Query: query, StepMS: rg.Step.Milliseconds(), From: rg.Start, To: rg.End, Streams: m}
		r.count(func() { r.full++ })
	}
	r.held.mu.Lock()
	r.held.ranges[k] = kept
	out := kept.slice(rg.Start, rg.End)
	r.held.mu.Unlock()
	return out, warn, infos, nil
}

// count runs f under r's lock.
func (r *rangeReader) count(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

// ask asks prom for the range query on one of the slots, waiting for one
// or for ctx to end.
func (r *rangeReader) ask(ctx context.Context, query string, rg promv1.Range, opts ...promv1.Option) (model.Value, promv1.Warnings, promv1.Infos, error) {
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, nil, context.Cause(ctx)
	}
	r.count(func() {
		r.inFlight++
		r.maxInFlight = max(r.maxInFlight, r.inFlight)
	})
	defer func() {
		r.count(func() { r.inFlight-- })
		<-r.slots
	}()
	return r.API.QueryRange(ctx, query, rg, opts...)
}

// prefetch asks, on the slots, every range query held on the grid of
// from at step over the window [from, to], before the capture asks them
// one after another: each is then a lookup. A query that fails here is
// asked again by the capture, which fails with it.
func (r *rangeReader) prefetch(ctx context.Context, from, to time.Time, step time.Duration) {
	r.held.mu.Lock()
	var queries []string
	for k, e := range r.held.ranges {
		if k == rangeKey(e.Query, step, from) && e.StepMS == step.Milliseconds() {
			queries = append(queries, e.Query)
		}
	}
	r.held.mu.Unlock()
	slices.Sort(queries)
	var wg sync.WaitGroup
	for _, q := range queries {
		wg.Go(func() {
			_, _, _, _ = r.QueryRange(ctx, q, promv1.Range{Start: from, End: to, Step: step})
		})
	}
	wg.Wait()
}

// keep prunes what is held to the window [from, to] that r read whole,
// now: the samples before from, and every range query r did not ask, go.
// A pruned range keeps its key: its start stays on its grid.
func (r *rangeReader) keep(from, to time.Time) {
	r.mu.Lock()
	asked := r.asked
	r.mu.Unlock()
	r.held.mu.Lock()
	defer r.held.mu.Unlock()
	if f := r.held.floor; !f.IsZero() && f.Before(from) {
		// The anchor's span is kept for the next read from it.
		from = f
	}
	for k, e := range r.held.ranges {
		if p := e.pruned(from); asked[k] && p != nil {
			r.held.ranges[k] = p
		} else {
			delete(r.held.ranges, k)
		}
	}
	r.held.to, r.held.at, r.held.fromDisk = to, r.held.now(), false
}

// readStats is how the window was read, for the page: what was held when
// it began, and the range queries asked.
type readStats struct {
	// heldTo, heldAt and fromDisk are rangeReader's; tails, full and
	// answered too.
	heldTo, heldAt        time.Time
	fromDisk              bool
	tails, full, answered int
	maxInFlight           int
	// reused says the read generated nothing: the recording generated for
	// the same window before was answered (heldWindow.reusable). took is
	// the read's measured time: the range queries, the capture, the
	// recording generated and the cache written.
	reused bool
	took   time.Duration
}

// stats is r's readStats.
func (r *rangeReader) stats() readStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return readStats{heldTo: r.heldTo, heldAt: r.heldAt, fromDisk: r.fromDisk, tails: r.tails, full: r.full,
		answered: r.answered, maxInFlight: r.maxInFlight}
}

// String is the stats in words, for a log line.
func (s readStats) String() string {
	return fmt.Sprintf("%d range queries in full, %d over the new cycles only, %d answered from what was held, at most %d at once",
		s.full, s.tails, s.answered, s.maxInFlight)
}

// windowRead is the read of the window [from, to], ended at, as the page
// shows it: a read that asked no range query in full held the window up
// to the end held before it.
func (s readStats) windowRead(from, to, at time.Time, fresh time.Duration) *whatifapi.WindowRead {
	w := &whatifapi.WindowRead{At: at.UTC(), FreshSeconds: fresh.Seconds(), RangeQueries: s.full + s.tails, HeldQueries: s.answered,
		FetchedSeconds: to.Sub(from).Seconds(), ReadSeconds: s.took.Seconds(), Reused: s.reused}
	if s.full == 0 && (s.tails > 0 || s.answered > 0 || s.reused) && !s.heldTo.IsZero() && s.heldTo.After(from) {
		held := s.heldTo
		if held.After(to) {
			held = to
		}
		w.CachedSeconds = held.Sub(from).Seconds()
		w.FetchedSeconds = to.Sub(held).Seconds()
		w.CacheAgeSeconds = max(at.Sub(s.heldAt).Seconds(), 0)
		w.FromDisk = s.fromDisk
	}
	return w
}
