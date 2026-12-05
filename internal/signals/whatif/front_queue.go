package whatif

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// This file learns the two measured parts of a prefill pod's TTFT that sit
// outside the prefill compute (Prefill.FrontQueue, with
// slo.SwitchTTFTPrefillQueueTail): the front, arrival to queued, and the
// engine's queue, from the prefill rows' own timing over a window of cycles
// (FrontQueueWindow).
//
//   - Front. Each row's front is its mean TTFT less its mean queue time and
//     its mean prefill time, and it is fitted against the row's mean whole
//     prompt (cached tokens included) by request-weighted least squares:
//     front = a_f + b_f I_whole. Its distribution is the pooled whole-prompt
//     histogram's points (ReadPromptSizes on PromptTokensBuckets) through
//     that line.
//   - Queue. The engine's mean queue time is fitted against a load figure
//     x by request-weighted least squares, in one of two forms, chosen on
//     the window by the lower weighted squared error, the first on a tie:
//     (A) the cached-prefix load path as a server, x = u its busy share
//     (the offload_load transfer's seconds a second, at most
//     maxLoadUtilization), Q = q0 + q1 u/(1 - u); (B) the rank's occupancy,
//     x = L = requests a second times the mean prefill time,
//     Q = q0 + q1 L + q2 L^2. Both are a rank's: a row that covers several
//     engine ranks (an LWS group, EngineRanks) sums their requests and
//     their load path's seconds, so its rate and busy seconds are divided by
//     its ranks; read as one server, a four-rank group's summed busy share
//     would be four times what any of its load paths carries. A has no
//     reading without the load series. The
//     distribution given the mean is the shape of the pooled queue-time
//     histogram of the rows in the same quarter of x (by requests), its
//     points over their mean, times the law's mean.
//   - Per-pod load. The pods do not run at one load. Each row (one pod in
//     one cycle; one data-parallel rank where a pod is one rank) is a point
//     of the measured per-pod load mixture, at its share of the window's
//     requests, with its law's x and its request rate each over the
//     window's per-pod mean (LoadPoint). Priced, each point's pod runs at
//     those ratios times the priced rate's per-pod figures, so the minutes
//     where several pods, or the whole fleet, run hot enter the TTFT at the
//     weight their requests had.
//   - Prefill time. The own time's distribution given its priced mean is
//     the shape of the pooled prefill-time histogram (PrefillTimeBuckets)
//     of the rows in the same quarter of x, as the queue's is: the measured
//     prefill time's spread at that load, not the sizes' stretched.
//   - Coupling. A pod's front, queue and prefill time are not independent
//     (a busy minute is long in all three). Their sum is priced as the
//     mixture (1 - w) independent + w co-monotone, w = Coupling, fitted on
//     the window's rows: each row's parts (its front mean, its queue-time
//     and prefill-time histograms) summed both ways, and w the
//     request-weighted least-squares weight that brings the mixture's share
//     at or under each bound of the row's measured TTFT histogram to the
//     measured share, held to [0, 1]. Rows with no histogram of any of the
//     three do not enter; with none, w is 0 (independent).

// FrontQueueWindowCycles is the most cycles a FrontQueueWindow fed by Note
// keeps. It is a count, not a time: six hours of one-minute cycles, but 90
// minutes at the 15 s cadence the recordings are taken at. NoteAt keeps a
// time span instead (FrontQueueSpan).
const FrontQueueWindowCycles = 360

// FrontQueueMinRows is the fewest rows a law is fitted on.
const FrontQueueMinRows = 30

// maxLoadUtilization is the most busy share of the load path the queue law
// reads or prices: u/(1 - u) runs to 19 there.
const maxLoadUtilization = 0.95

// QueueLawForm names the queue law's form.
type QueueLawForm string

const (
	// QueueLawLoadPath is form A, the cached-prefix load path's busy share.
	QueueLawLoadPath QueueLawForm = "load-path"
	// QueueLawOccupancy is form B, the pod's occupancy.
	QueueLawOccupancy QueueLawForm = "occupancy"
)

// frontQueueBins is the count of quarters of x a queue shape is read in.
const frontQueueBins = 4

// MaxLoadPoints is the most points a FrontQueue's per-pod load mixture
// holds: loadPartPoints for the requests below the top loadTopShare of
// load, and as many in it, where the tail is set.
const MaxLoadPoints = 2 * loadPartPoints

// loadPartPoints is the points of each of the load mixture's two parts.
const loadPartPoints = 16

// loadTopShare is the request share of the load mixture's top part.
const loadTopShare = 0.1

// LoadPoint is one point of the measured per-pod load mixture
// (FrontQueue.Loads): pods whose queue law's x is Load times the per-pod
// mean x and whose request rate is Rate times the per-pod mean rate,
// holding Share of the requests.
type LoadPoint struct {
	Load, Rate, Share float64
	// Tier is the load path's busy share over its per-pod mean, with
	// LawV3's joint law; 0 otherwise.
	Tier float64
}

// frontQueueRow is one prefill row of one cycle.
type frontQueueRow struct {
	rate, front, queue, prefill, whole, loadBusy float64
	// ranks is the engine ranks the row covers (domain.ReplicaMetrics.Ranks):
	// rate and loadBusy are their sums.
	ranks        float64
	loadRead     bool
	queueBuckets map[float64]float64
	// prefillBuckets is the row's prefill-time histogram, ttft its TTFT
	// histogram as recorded.
	prefillBuckets map[float64]float64
	ttft           []domain.LatencyBucket
	// promptBuckets is the row's whole-prompt histogram (LawV3's queue
	// rank), nil where it reads none.
	promptBuckets map[float64]float64
}

// FrontQueueWindow is a prefill variant's latest cycles of row timing, as
// the replay keeps them with slo.SwitchTTFTPrefillQueueTail on. The zero
// value is empty; nil is no window.
type FrontQueueWindow struct {
	cycles [][]frontQueueRow
	// whole is the pooled whole-prompt histogram of each cycle kept.
	whole []map[float64]float64
	// bounds is the finite upper bounds of the last router TTFT histogram
	// noted (NoteBounds), increasing.
	bounds []float64
	// decode is the pooled decode-pod TTFT histogram of each cycle noted
	// (NoteDecode), and decodeSums its rows' request-weighted TTFT sum and
	// rate: LawV3's decode shape.
	decode     []map[float64]float64
	decodeSums [][2]float64
	// ats and decodeAts are each kept cycle's time, with NoteAt and
	// NoteDecode.
	ats, decodeAts []time.Time
}

// NoteBounds keeps the finite bounds of the router's TTFT histogram, the one
// the TTFT is scored on (Prefill.ReadBounds); nil or none keeps the last.
func (w *FrontQueueWindow) NoteBounds(r *domain.RouterLatency) {
	if r == nil || len(r.TTFTBuckets) == 0 {
		return
	}
	var b []float64
	for _, x := range r.TTFTBuckets {
		if Finite(x.UpperBound) && x.UpperBound > 0 {
			b = append(b, x.UpperBound)
		}
	}
	slices.Sort(b)
	b = slices.Compact(b)
	if len(b) > 0 && len(b) <= MaxReadBounds {
		w.bounds = b
	}
}

// Bounds is the bounds NoteBounds kept, nil with none.
func (w *FrontQueueWindow) Bounds() []float64 {
	if w == nil {
		return nil
	}
	return slices.Clone(w.bounds)
}

// Note folds one cycle's rows into the window: the serving rows that read
// their request rate, mean TTFT, queue and prefill times and whole prompt.
func (w *FrontQueueWindow) Note(rows []domain.ReplicaMetrics) {
	if !w.noteRows(rows) {
		return
	}
	if len(w.cycles) > FrontQueueWindowCycles {
		w.cycles = w.cycles[len(w.cycles)-FrontQueueWindowCycles:]
		w.whole = w.whole[len(w.whole)-FrontQueueWindowCycles:]
	}
}

// noteRows appends the cycle's kept rows and whole-prompt histogram (Note's
// reading), false with none kept.
func (w *FrontQueueWindow) noteRows(rows []domain.ReplicaMetrics) bool {
	var kept []frontQueueRow
	whole := map[float64]float64{}
	for _, rm := range rows {
		if !prefill.Serving(rm) || !rm.RequestRateKnown || !rm.AvgTTFTKnown || !rm.AvgQueueTimeKnown || !rm.AvgPrefillTimeKnown {
			continue
		}
		r, il := rm.RequestRate, rm.AvgInputTokensRecent
		if !(r > 0) || !Finite(r) || !(il > 0) || !Finite(il) {
			continue
		}
		row := frontQueueRow{rate: r, queue: rm.AvgQueueTime, prefill: rm.AvgPrefillTime, whole: il, ranks: float64(rm.Ranks()),
			front: rm.AvgTTFT - rm.AvgQueueTime - rm.AvgPrefillTime}
		if !Finite(row.front) || !Finite(row.queue) || !Finite(row.prefill) || row.queue < 0 || row.prefill < 0 {
			continue
		}
		for _, k := range rm.KVTransferRates {
			if k.Kind == domain.KVTransferOffloadLoad && Finite(k.SecondsRate) && k.SecondsRate >= 0 {
				row.loadBusy, row.loadRead = k.SecondsRate, true
			}
		}
		row.queueBuckets = addLatencyBuckets(nil, rm.QueueTimeBuckets)
		row.prefillBuckets = addLatencyBuckets(nil, rm.PrefillTimeBuckets)
		row.ttft = rm.TTFTBuckets
		for _, b := range rm.PromptTokensBuckets {
			if !math.IsNaN(b.UpperBound) && Finite(b.Rate) && b.Rate >= 0 {
				whole[b.UpperBound] += b.Rate
				if row.promptBuckets == nil {
					row.promptBuckets = map[float64]float64{}
				}
				row.promptBuckets[b.UpperBound] += b.Rate
			}
		}
		kept = append(kept, row)
	}
	if len(kept) == 0 {
		return false
	}
	w.cycles = append(w.cycles, kept)
	w.whole = append(w.whole, whole)
	return true
}

// Clone is a copy that a later Note does not reach. Nil stays nil.
func (w *FrontQueueWindow) Clone() *FrontQueueWindow {
	if w == nil {
		return nil
	}
	return &FrontQueueWindow{cycles: slices.Clone(w.cycles), whole: slices.Clone(w.whole), bounds: slices.Clone(w.bounds),
		decode: slices.Clone(w.decode), decodeSums: slices.Clone(w.decodeSums), ats: slices.Clone(w.ats),
		decodeAts: slices.Clone(w.decodeAts)}
}

// FrontQueue is the front and queue laws a FrontQueueWindow read
// (FrontQueueWindow.Law). It is comparable; the zero value is none.
type FrontQueue struct {
	// FrontA and FrontB are a_f, seconds, and b_f, seconds a whole-prompt
	// token; Whole is the whole prompt's points (ratios to WholeMean, the
	// window's mean whole prompt).
	FrontA, FrontB float64
	Whole          PromptSizes
	WholeMean      float64
	// Form is the queue law's form, Q0..Q2 its coefficients (Q2 for
	// QueueLawOccupancy only), its x a rank's; LoadPerRequest is the load
	// path's busy seconds a request (QueueLawLoadPath); Ranks is the rows'
	// request-weighted mean engine ranks, which a pod's priced rate and
	// load are divided by to read the law.
	Form           QueueLawForm
	Q0, Q1, Q2     float64
	LoadPerRequest float64
	Ranks          float64
	// Edges are the x bounds of the queue shape's quarters (the top
	// quarter runs on), Shapes each quarter's points over its mean.
	Edges  [frontQueueBins - 1]float64
	Shapes [frontQueueBins]PromptSizes
	// PrefillShapes is each quarter's prefill-time points over their mean,
	// in the same quarters; a quarter with none takes its neighbour's, and
	// none at all leaves the sizes' stretched own time.
	PrefillShapes [frontQueueBins]PromptSizes
	// Coupling is w, the co-monotone weight of the front, queue and prefill
	// time's sum (the file's comment); CouplingRows the rows it was fitted
	// on, 0 where it is 0 for want of rows.
	Coupling     float64
	CouplingRows int
	// SSEA and SSEB are the two forms' request-weighted mean squared errors
	// on the window, seconds squared (SSEA -1 where A had no reading); Rows
	// the rows fitted.
	SSEA, SSEB float64
	Rows       int
	// Loads is the per-pod load mixture, its first NLoads points in
	// increasing Load; with none the pods are priced at podShares of the
	// plan's imbalance. LoadQuantiles are the rows' request-weighted p50,
	// p90 and p99 of the Load ratio before the points were merged, and
	// HotShare the request share of the rows at a rank's occupancy
	// (requests a second times the mean prefill time, over the row's ranks)
	// of at least 1: reported, not priced.
	Loads         [MaxLoadPoints]LoadPoint
	NLoads        int
	LoadQuantiles [3]float64
	HotShare      float64
	// V3 says LawV3 read q (ttft_v3.go): Form is QueueLawJoint, Q3 the
	// tier share's coefficient, the shapes' Edges are on the law's mean,
	// QueueRank is the queue's co-monotone weight with the whole prompt
	// (QueueRankRows the rows it was fitted on, QueueRankPrior set where
	// it is the prior for want of them), and DecodeShape the decode pod's
	// TTFT points over their mean (N 0 with none read).
	V3             bool
	Q3             float64
	QueueRank      float64
	QueueRankRows  int
	QueueRankPrior bool
	DecodeShape    PromptSizes
}

// Set says q holds both laws.
func (q FrontQueue) Set() bool { return q.Form != "" && q.Whole.N > 0 }

// Law fits the front, the queue and the per-pod load mixture on the window
// (the file's comment); the whole-prompt histogram's mass past its last
// bound is read up to contextTokens, the engines' context window
// (ReadPromptSizes). False below FrontQueueMinRows, with no whole-prompt
// histogram, or a fit that is not finite.
func (w *FrontQueueWindow) Law(contextTokens float64) (FrontQueue, bool) {
	if w == nil {
		return FrontQueue{}, false
	}
	var rows []frontQueueRow
	whole := map[float64]float64{}
	for i, c := range w.cycles {
		rows = append(rows, c...)
		for b, r := range w.whole[i] {
			whole[b] += r
		}
	}
	if len(rows) < FrontQueueMinRows {
		return FrontQueue{}, false
	}
	var q FrontQueue
	q.Rows = len(rows)
	// The front against the whole prompt.
	wt := func(r frontQueueRow) float64 { return r.rate }
	fa, _, ok := fitRows(rows, wt, func(r frontQueueRow) []float64 { return []float64{1, r.whole} }, func(r frontQueueRow) float64 { return r.front })
	if !ok {
		return FrontQueue{}, false
	}
	q.FrontA, q.FrontB = fa[0], max(fa[1], 0)
	var sw, swi float64
	for _, r := range rows {
		sw += r.rate
		swi += r.rate * r.whole
	}
	q.WholeMean = swi / sw
	s, ok := ReadPromptSizes(whole, q.WholeMean, contextTokens)
	if !ok {
		return FrontQueue{}, false
	}
	q.Whole = s
	// The queue: form A where every row reads the load path, and form B.
	occ := func(r frontQueueRow) float64 { return r.rate * r.prefill / r.ranks }
	cb, sseB, okB := fitRows(rows, wt, func(r frontQueueRow) []float64 { l := occ(r); return []float64{1, l, l * l} },
		func(r frontQueueRow) float64 { return r.queue })
	q.SSEA = -1
	allLoad := true
	var sLoad float64
	for _, r := range rows {
		allLoad = allLoad && r.loadRead
		sLoad += r.loadBusy
	}
	load := func(r frontQueueRow) float64 { return min(r.loadBusy/r.ranks, maxLoadUtilization) }
	var sr float64
	for _, r := range rows {
		sr += r.rate * r.ranks
	}
	q.Ranks = sr / sw
	var ca []float64
	var sseA float64
	okA := false
	if allLoad && sLoad > 0 {
		ca, sseA, okA = fitRows(rows, wt, func(r frontQueueRow) []float64 { u := load(r); return []float64{1, u / (1 - u)} },
			func(r frontQueueRow) float64 { return r.queue })
		if okA {
			q.SSEA = sseA
		}
	}
	if !okA && !okB {
		return FrontQueue{}, false
	}
	q.SSEB = sseB
	var x func(frontQueueRow) float64
	if okA && (!okB || sseA <= sseB) {
		q.Form, q.Q0, q.Q1, x = QueueLawLoadPath, ca[0], ca[1], load
		var rr float64
		for _, r := range rows {
			rr += r.rate
		}
		q.LoadPerRequest = sLoad / rr
	} else {
		q.Form, q.Q0, q.Q1, q.Q2, x = QueueLawOccupancy, cb[0], cb[1], cb[2], occ
	}
	// The load mixture, before the rows are sorted for the shapes.
	q.loadMixture(rows, x, occ)
	// The shapes: quarters of x by requests.
	sort.SliceStable(rows, func(i, j int) bool { return x(rows[i]) < x(rows[j]) })
	q.Coupling, q.CouplingRows = fitCoupling(rows)
	if !q.readShapes(rows, x, sw) {
		return FrontQueue{}, false
	}
	return q, true
}

// readShapes sets q's queue and prefill-time shapes from rows sorted by x
// (the file's comment): quarters of x by requests, sw the rows' summed
// rate. False with no queue shape read.
func (q *FrontQueue) readShapes(rows []frontQueueRow, x func(frontQueueRow) float64, sw float64) bool {
	var acc float64
	bin := 0
	pooled := make([]map[float64]float64, frontQueueBins)
	pooledP := make([]map[float64]float64, frontQueueBins)
	means := make([][2]float64, frontQueueBins)
	meansP := make([][2]float64, frontQueueBins)
	for _, r := range rows {
		for bin < frontQueueBins-1 && acc >= sw*float64(bin+1)/frontQueueBins {
			q.Edges[bin] = x(r)
			bin++
		}
		acc += r.rate
		if pooled[bin] == nil {
			pooled[bin] = map[float64]float64{}
		}
		for b, v := range r.queueBuckets {
			pooled[bin][b] += v
		}
		means[bin][0] += r.rate * r.queue
		means[bin][1] += r.rate
		if len(r.prefillBuckets) > 0 {
			if pooledP[bin] == nil {
				pooledP[bin] = map[float64]float64{}
			}
			for b, v := range r.prefillBuckets {
				pooledP[bin][b] += v
			}
			meansP[bin][0] += r.rate * r.prefill
			meansP[bin][1] += r.rate
		}
	}
	for b := range frontQueueBins {
		if meansP[b][1] > 0 && meansP[b][0] > 0 {
			if sh, ok := ReadPromptSizes(pooledP[b], meansP[b][0]/meansP[b][1], 0); ok {
				q.PrefillShapes[b] = sh
			}
		}
	}
	fillShapes(&q.PrefillShapes)
	for b := range frontQueueBins {
		if means[b][1] > 0 && means[b][0] > 0 {
			if sh, ok := ReadPromptSizes(pooled[b], means[b][0]/means[b][1], 0); ok {
				q.Shapes[b] = sh
			}
		}
		if q.Shapes[b].N == 0 && b > 0 {
			q.Shapes[b] = q.Shapes[b-1]
		}
	}
	for b := frontQueueBins - 1; b >= 0; b-- {
		if q.Shapes[b].N == 0 && b < frontQueueBins-1 {
			q.Shapes[b] = q.Shapes[b+1]
		}
	}
	return q.Shapes[0].N > 0
}

// fillShapes gives each quarter with no shape its lower neighbour's, then
// its upper one's.
func fillShapes(s *[frontQueueBins]PromptSizes) {
	for b := 1; b < frontQueueBins; b++ {
		if s[b].N == 0 {
			s[b] = s[b-1]
		}
	}
	for b := frontQueueBins - 2; b >= 0; b-- {
		if s[b].N == 0 {
			s[b] = s[b+1]
		}
	}
}

// partOf is a row's part as a discrete time: its histogram's points at its
// mean, or the mean alone where the histogram does not read (a mean of 0 is
// no time); false with neither.
func partOf(h map[float64]float64, mean float64) (sizeOwn, bool) {
	if !(mean > 0) {
		return sizeOwn{t: []float64{0}, p: []float64{1}}, mean == 0
	}
	if s, ok := ReadPromptSizes(h, mean, 0); ok {
		return s.discrete(mean), true
	}
	return sizeOwn{}, false
}

// fitCoupling is w and the rows it was read on (FrontQueue.Coupling): on
// each row with its queue-time, prefill-time and TTFT histograms, the share
// at or under each finite bound of its TTFT histogram, measured (m), of
// front + queue + prefill independent (i) and co-monotone (c); w minimises
// the request-weighted sum of (m - (1-w) i - w c)^2, held to [0, 1].
func fitCoupling(rows []frontQueueRow) (float64, int) {
	var num, den float64
	n := 0
	for _, r := range rows {
		h, ok := LatencyHistOf(r.ttft)
		if !ok || len(r.queueBuckets) == 0 || len(r.prefillBuckets) == 0 {
			continue
		}
		qd, okQ := partOf(r.queueBuckets, r.queue)
		pd, okP := partOf(r.prefillBuckets, r.prefill)
		if !okQ || !okP {
			continue
		}
		ind := convolve(qd, pd, 4*frontQueuePoints)
		com := comonotone(qd, pd)
		used := false
		for _, b := range h.Buckets {
			if math.IsInf(b.UpperBound, 1) {
				continue
			}
			m := b.Rate / h.Total
			fi, fc := ind.atOrUnder(b.UpperBound-r.front), com.atOrUnder(b.UpperBound-r.front)
			num += r.rate * (m - fi) * (fc - fi)
			den += r.rate * (fc - fi) * (fc - fi)
			used = true
		}
		if used {
			n++
		}
	}
	if n == 0 || !(den > 0) || !Finite(num/den) {
		return 0, n
	}
	return min(max(num/den, 0), 1), n
}

// comonotone is the sum of a and b driven by one uniform: their quantile
// functions added, at every probability either steps at. Both are sorted.
func comonotone(a, b sizeOwn) sizeOwn {
	out := sizeOwn{t: make([]float64, 0, len(a.t)+len(b.t)), p: make([]float64, 0, len(a.t)+len(b.t))}
	i, j := 0, 0
	ra, rb := 0.0, 0.0
	if len(a.p) > 0 {
		ra = a.p[0]
	}
	if len(b.p) > 0 {
		rb = b.p[0]
	}
	for i < len(a.t) && j < len(b.t) {
		p := min(ra, rb)
		if p > 0 {
			out.t = append(out.t, a.t[i]+b.t[j])
			out.p = append(out.p, p)
		}
		ra -= p
		rb -= p
		if ra <= 1e-15 {
			i++
			if i < len(a.p) {
				ra = a.p[i]
			}
		}
		if rb <= 1e-15 {
			j++
			if j < len(b.p) {
				rb = b.p[j]
			}
		}
	}
	return out
}

// mixed is the mixture of a at weight 1 - w and b at w, held to n points.
func mixed(a, b sizeOwn, w float64, n int) sizeOwn {
	if !(w > 0) {
		return a.compress(n)
	}
	out := sizeOwn{t: make([]float64, 0, len(a.t)+len(b.t)), p: make([]float64, 0, len(a.t)+len(b.t))}
	for i, t := range a.t {
		out.t, out.p = append(out.t, t), append(out.p, (1-w)*a.p[i])
	}
	for i, t := range b.t {
		out.t, out.p = append(out.t, t), append(out.p, w*b.p[i])
	}
	out.sortByTime()
	return out.compress(n)
}

// atOrUnder is P(own <= t).
func (o sizeOwn) atOrUnder(t float64) float64 {
	var p, tot float64
	for i, x := range o.t {
		tot += o.p[i]
		if x <= t {
			p += o.p[i]
		}
	}
	if !(tot > 0) {
		return 0
	}
	return p / tot
}

// prefillShapeAt is the prefill-time shape of the quarter x falls in; N 0
// with none.
func (q FrontQueue) prefillShapeAt(x float64) PromptSizes {
	b := 0
	for b < frontQueueBins-1 && x >= q.Edges[b] {
		b++
	}
	return q.PrefillShapes[b]
}

// loadQuantileLevels are the request shares LoadQuantiles are read at.
var loadQuantileLevels = [3]float64{0.5, 0.9, 0.99}

// loadMixture sets q's per-pod load mixture from the rows: each row's x and
// rate over the window's per-pod means (the means over every row of every
// cycle), at its share of the requests, so a cycle in which the whole fleet
// runs hot keeps its weight; none where either mean is not positive. Sorted
// by the Load ratio, the rows are merged into loadPartPoints points of about
// equal requests below the top loadTopShare and as many in it, each at its
// rows' request-weighted mean ratios.
func (q *FrontQueue) loadMixture(rows []frontQueueRow, x, occ func(frontQueueRow) float64) {
	var sumX, sumR float64
	for _, r := range rows {
		sumX += x(r)
		sumR += r.rate
	}
	if !(sumX > 0) || !(sumR > 0) {
		return
	}
	n := float64(len(rows))
	pts := make([]LoadPoint, 0, len(rows))
	var tot, hot float64
	for _, r := range rows {
		pts = append(pts, LoadPoint{Load: x(r) * n / sumX, Rate: r.rate * n / sumR, Share: r.rate})
		tot += r.rate
		if occ(r) >= 1 {
			hot += r.rate
		}
	}
	if !(tot > 0) || !Finite(tot) {
		return
	}
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].Load < pts[j].Load })
	split := len(pts)
	var acc float64
	k := 0
	for i := range pts {
		pts[i].Share /= tot
		if split == len(pts) && acc >= 1-loadTopShare {
			split = i
		}
		acc += pts[i].Share
		for k < len(loadQuantileLevels) && acc >= loadQuantileLevels[k] {
			q.LoadQuantiles[k] = pts[i].Load
			k++
		}
	}
	for ; k < len(loadQuantileLevels); k++ {
		q.LoadQuantiles[k] = pts[len(pts)-1].Load
	}
	q.HotShare = hot / tot
	for _, part := range [][]LoadPoint{pts[:split], pts[split:]} {
		for _, m := range mergeLoads(part, loadPartPoints) {
			q.Loads[q.NLoads] = m
			q.NLoads++
		}
	}
}

// mergeLoads holds points sorted by Load to at most n, each run of about
// equal share one point at its request-weighted mean ratios: the share and
// the mean ratios are kept exactly, and no point moves past its run. At
// most n points are left as they are.
func mergeLoads(pts []LoadPoint, n int) []LoadPoint {
	var tot float64
	for _, p := range pts {
		tot += p.Share
	}
	if !(tot > 0) {
		return nil
	}
	if len(pts) <= n {
		return slices.Clone(pts)
	}
	out := make([]LoadPoint, 0, n)
	var m LoadPoint
	var acc float64
	for i, p := range pts {
		m.Share += p.Share
		m.Load += p.Share * p.Load
		m.Rate += p.Share * p.Rate
		m.Tier += p.Share * p.Tier
		acc += p.Share
		// The run ends at the next of n equal shares, or at the last point;
		// the last of the n takes every point left.
		if i == len(pts)-1 || (len(out) < n-1 && acc >= tot*float64(len(out)+1)/float64(n)) {
			if m.Share > 0 {
				out = append(out, LoadPoint{Load: m.Load / m.Share, Rate: m.Rate / m.Share, Share: m.Share, Tier: m.Tier / m.Share})
			}
			m = LoadPoint{}
		}
	}
	return out
}

// queueMean is the law's mean queue time at load x, at least 0.
func (q FrontQueue) queueMean(x float64) float64 {
	switch q.Form {
	case QueueLawLoadPath:
		u := min(max(x, 0), maxLoadUtilization)
		return max(q.Q0+q.Q1*u/(1-u), 0)
	default:
		x = max(x, 0)
		return max(q.Q0+q.Q1*x+q.Q2*x*x, 0)
	}
}

// shapeAt is the queue shape of the quarter x falls in.
func (q FrontQueue) shapeAt(x float64) PromptSizes {
	b := 0
	for b < frontQueueBins-1 && x >= q.Edges[b] {
		b++
	}
	return q.Shapes[b]
}

// fitRows is the request-weighted least-squares fit of y on the features
// (wls), and its weighted mean squared error; false on a singular or not
// finite fit.
func fitRows(rows []frontQueueRow, w func(frontQueueRow) float64, feat func(frontQueueRow) []float64, y func(frontQueueRow) float64) ([]float64, float64, bool) {
	if len(rows) == 0 {
		return nil, 0, false
	}
	k := len(feat(rows[0]))
	// x is by column, as wls reads it.
	x := make([][]float64, k)
	for j := range x {
		x[j] = make([]float64, len(rows))
	}
	ys, ws := make([]float64, len(rows)), make([]float64, len(rows))
	for i, r := range rows {
		for j, v := range feat(r) {
			x[j][i] = v
		}
		ys[i], ws[i] = y(r), w(r)
	}
	cols := make([]int, k)
	for i := range cols {
		cols[i] = i
	}
	coef, ok := wls(x, ys, ws, cols)
	if !ok {
		return nil, 0, false
	}
	var sse, sw float64
	for i := range rows {
		var p float64
		for j, c := range coef {
			if !Finite(c) {
				return nil, 0, false
			}
			p += c * x[j][i]
		}
		d := ys[i] - p
		sse += ws[i] * d * d
		sw += ws[i]
	}
	return coef, sse / sw, true
}

// convolve is the discrete sum of two discrete times, held to at most n
// points (compress).
func convolve(a, b sizeOwn, n int) sizeOwn {
	out := sizeOwn{t: make([]float64, 0, len(a.t)*len(b.t)), p: make([]float64, 0, len(a.t)*len(b.t))}
	for i, x := range a.t {
		for j, y := range b.t {
			out.t = append(out.t, x+y)
			out.p = append(out.p, a.p[i]*b.p[j])
		}
	}
	out.sortByTime()
	return out.compress(n)
}

// compress holds a sorted discrete time to at most n points, each run of
// about equal mass made one point at its mean: the mean is kept exactly,
// and no point moves past its run.
func (o sizeOwn) compress(n int) sizeOwn {
	if len(o.t) <= n {
		return o
	}
	var tot float64
	for _, p := range o.p {
		tot += p
	}
	out := sizeOwn{t: make([]float64, 0, n), p: make([]float64, 0, n)}
	step := tot / float64(n)
	var m, s, acc float64
	next := step
	for i, t := range o.t {
		m += o.p[i]
		s += o.p[i] * t
		acc += o.p[i]
		if acc >= next || i == len(o.t)-1 {
			if m > 0 {
				out.t = append(out.t, s/m)
				out.p = append(out.p, m)
			}
			m, s = 0, 0
			for next <= acc {
				next += step
			}
		}
	}
	return out
}

// discrete is the points of s scaled to mean, as a discrete time.
func (s PromptSizes) discrete(mean float64) sizeOwn {
	ratio, share := s.normalized()
	o := sizeOwn{t: make([]float64, len(ratio)), p: share}
	for i, r := range ratio {
		o.t[i] = r * mean
	}
	o.sortByTime()
	return o
}
