package itl

import (
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
)

// BelowBandKeeper keeps one model's readings below the band, a variant's
// Evidence each, by the one admission the capacity planner's replay and the
// slo analyzer both run (issue llm-d-incubation/llm-d-scaling-manager#169,
// item 3): a serving row's reading at a fill under the band's bottom, off a
// ramp (OnRamp), with a finite mean ITL, kept with the sequences its replica
// ran (RowSequences). The caller picks the rows (serving, not prefill) and
// the fill each is read at; the keeper does the rest, so the two read one
// floor below the band (whatif.BelowBand) from the same readings.
//
// The zero value is empty and ready to use. Not safe for concurrent use: the
// owner serialises access.
type BelowBandKeeper struct {
	// fills is each pod's fill readings over the steady gate's time
	// (OnRamp), oldest first.
	fills map[string][]rampReading
	// below is each variant's readings below the band.
	below map[string]*Evidence
	// cycles is each variant's sequences per replica in the cycle being
	// read, and the most of any cycle before it (MostSequences).
	cycles map[string]*sequenceCycles
}

// sequenceCycles is one variant's sequences per replica, cycle by cycle:
// the sum and count of the rows of the cycle read at at, and the highest
// mean of the cycles read before it.
type sequenceCycles struct {
	at        time.Time
	sum, most float64
	rows      int
}

// mean is the cycle's mean sequences per replica, 0 with no row.
func (c *sequenceCycles) mean() float64 {
	if c.rows == 0 {
		return 0
	}
	return c.sum / float64(c.rows)
}

// rampReading is one reading of a replica's fill and the KV a request held.
type rampReading struct {
	k, kvReq float64
	at       time.Time
}

// Note reads one row at fill k, at: it notes the pod's fill (OnRamp), and
// keeps the row as its variant's reading below the band where it is off a
// ramp, 0 < k < bottom, and its mean ITL is finite and positive, with the
// sequences its replica ran (RowSequences at step.MaxAccepted, the draft
// tokens a step of the variant proposes at most; 0 for none). step is the
// variant's engine as its ITL is read (domain.ITLStep): whether its flags
// speculate, and that k. s is the steady gate's time and drift. It reports
// whether the row is on a ramp, for the caller's other readers of the row.
//
// The ITL kept is per generated token, as the line it floors is
// (perTokenITL): on a speculating vLLM engine the mean ITL is the step's
// time, and a step emits 1 + the drafts it accepted.
//
// rm is the replica's own row: a row of one engine of several is kept by
// NoteEngine, with the engines its replica runs.
func (b *BelowBandKeeper) Note(rm domain.ReplicaMetrics, k float64, step domain.ITLStep, at time.Time, s Steadiness,
	bottom float64) (ramp bool) {
	return b.NoteEngine(rm, 1, k, step, at, s, bottom)
}

// NoteEngine is Note for rm, the row of one of the engines its replica
// runs (domain.EngineRows: a LeaderWorkerSet group whose Pods each run an
// engine), with engines the engines in that replica. The sequences kept
// are the replica's, the engine's own (RowSequences) times engines: the
// unit whatif.Decode reads the floor by count in, the sequences a replica
// of its whole KV capacity holds at a fill (whatif.CappedSequences). Kept
// per engine, a fleet of four-engine replicas read its floor at four
// times the sequences each engine ran, held it at the most the readings
// ran, and priced a decode TPOT 34% over the one measured.
func (b *BelowBandKeeper) NoteEngine(rm domain.ReplicaMetrics, engines int, k float64, step domain.ITLStep, at time.Time,
	s Steadiness, bottom float64) (ramp bool) {
	ramp = b.OnRamp(rm.PodName, k, RowShape(rm).KVreq, at, s)
	b.noteSequences(rm.VariantName, RowSequences(rm, step.MaxAccepted)*float64(max(engines, 1)), at)
	if ramp || !(k > 0) || !(k < bottom) || rm.ITLState() != domain.ITLFinite || !(rm.AvgITL > 0) || math.IsInf(rm.AvgITL, 0) {
		return ramp
	}
	drafts := step.MaxAccepted
	itlSec, ok := perTokenITL(rm, step)
	if !ok {
		return false
	}
	if b.below == nil {
		b.below = map[string]*Evidence{}
	}
	e := b.below[rm.VariantName]
	if e == nil {
		e = &Evidence{}
		b.below[rm.VariantName] = e
	}
	e.KeepBelowBand(Observation{K: k, ITLSec: itlSec, Timestamp: at}, RowSequences(rm, drafts)*float64(max(engines, 1)))
	return false
}

// noteSequences adds a row's sequences, n, a replica's (RowSequences times
// its engines), to its variant's cycle read at at. A row read at another
// time starts a new cycle, the last one's mean kept where it is the most.
// A row that read none (0) is not counted.
func (b *BelowBandKeeper) noteSequences(variant string, n float64, at time.Time) {
	if !(n > 0) || math.IsInf(n, 0) {
		return
	}
	if b.cycles == nil {
		b.cycles = map[string]*sequenceCycles{}
	}
	c := b.cycles[variant]
	if c == nil {
		c = &sequenceCycles{at: at}
		b.cycles[variant] = c
	}
	if !c.at.Equal(at) {
		c.most = max(c.most, c.mean())
		c.at, c.sum, c.rows = at, 0, 0
	}
	c.sum += n
	c.rows++
}

// MostSequences is the most sequences the variant's replicas ran on
// average in any one cycle the keeper read: each cycle's mean over its
// serving rows (every row the caller notes, on a ramp or off it, below the
// band or in it) of the sequences their replica ran (RowSequences, times
// the engines a replica runs), and the highest of those means. It is the
// fleet's mean per replica, the unit whatif.Decode prices a replica in, so
// a count priced at more sequences a replica than this was never measured
// (whatif.MeasuredSequences). Unlike the readings below the band it is
// never pruned: it is the most ever read. 0 with no row read. Read after
// a cycle's rows are noted, it counts that cycle whole.
func (b *BelowBandKeeper) MostSequences(variant string) float64 {
	c := b.cycles[variant]
	if c == nil {
		return 0
	}
	return max(c.most, c.mean())
}

// perTokenITL is the row's mean ITL per generated token, the unit the ITL
// line is fitted in (the saturation analyzer reads its rows through
// domain.ReplicaMetrics.ITLPerToken before its window takes them): the mean
// over 1 + the drafts a step accepted where the counter was read. ok is
// false where the line withholds the reading too: an engine whose flags
// speculate (step.Speculates) with no counter read, whose step time says
// nothing of its tokens, and a counter over step.MaxAccepted, the draft
// tokens a step proposes at most, by more than the rounding allowance
// (domain.AcceptedOverMax), which no step accepts. A row of an engine that
// does not speculate is read as it is. A floor kept per step stood 1 + the
// accepted drafts above the line it floors (2.8x on a P/D decode with MTP at
// k 3), so the line was never read below the band's bottom.
func perTokenITL(rm domain.ReplicaMetrics, step domain.ITLStep) (float64, bool) {
	read, why := rm.ITLPerToken(step)
	if why != domain.ITLKept {
		return 0, false
	}
	return read.AvgITL, true
}

// Evidence is the variant's readings below the band, nil with none kept: its
// estimates read nothing then (Evidence.BelowBandPoint, BelowBandByCount).
func (b *BelowBandKeeper) Evidence(variant string) *Evidence {
	return b.below[variant]
}

// OnRamp notes the pod's reading of fill k and KV per request kvReq at now,
// and reports whether the row is on a ramp: read for less than the gate's
// time s.For, its fill moved past the gate's drift s.MaxKDrift within it
// (replicaTrace.still, the rule the line's readings pass), or the KV a
// request holds moved past shape.DefaultChangeTolerance. The last is the
// row's lengths, means over minutes, lagging a change of shape while the
// fill is already at the new one: without it the capacity planner's
// ols-sweep check reads 39.8% high, its worst row 237%, and with it 3.0%.
func (b *BelowBandKeeper) OnRamp(pod string, k, kvReq float64, now time.Time, s Steadiness) bool {
	cutoff := now.Add(-s.For)
	trace := b.fills[pod]
	ramp := len(trace) == 0 || trace[0].at.After(cutoff)
	for _, f := range trace {
		if f.at.Before(cutoff) {
			continue
		}
		moved := math.Abs(f.kvReq-kvReq) > shape.DefaultChangeTolerance*kvReq && f.kvReq > 0 && kvReq > 0
		if math.Abs(f.k-k) > s.MaxKDrift || moved {
			ramp = true
		}
	}
	trace = append(trace, rampReading{k: k, kvReq: kvReq, at: now})
	// One reading at or before the cutoff stays, so a span of exactly the
	// gate's time reads as read for that long at the next cycle too.
	for len(trace) > 1 && !trace[1].at.After(cutoff) {
		trace = trace[1:]
	}
	if b.fills == nil {
		b.fills = map[string][]rampReading{}
	}
	b.fills[pod] = trace
	return ramp
}

// ForgetPodsBefore drops the fill readings (OnRamp) of each pod last read
// before cutoff, so a keeper that lives as long as a controller holds the
// pods still serving, not every pod a model ever ran. A pod read again after
// that starts on a ramp, where the capacity planner's replay, which never
// calls it, reads it steady at once off its last reading; the readings
// below the band (Evidence) are kept.
func (b *BelowBandKeeper) ForgetPodsBefore(cutoff time.Time) {
	for pod, trace := range b.fills {
		if len(trace) == 0 || trace[len(trace)-1].at.Before(cutoff) {
			delete(b.fills, pod)
		}
	}
}

// RowShape is the shape a row's lengths read: its mean prompt and output and
// its prefix-cache hit, with its output dispersion where the row read E[O^2].
func RowShape(rm domain.ReplicaMetrics) shape.Shape {
	s := shape.New(rm.AvgInputTokens, rm.AvgOutputTokens, rm.PrefixCacheHitRate)
	if rm.AvgOutputTokensSquaredKnown {
		s = s.WithOutputDispersion(shape.Dispersion(rm.AvgOutputTokens, rm.AvgOutputTokensSquared))
	}
	return s
}

// RowSequences is the sequences a replica ran over the row's window: its
// generated tokens per second times its mean ITL (Little), a window mean as
// the row's fill is, over the tokens a step emits where speculation
// accepted drafts (vLLM's ITL is the step's time); else the
// running-requests gauge; 0 with neither.
//
// The drafts a step accepts are read as read (domain.ReplicaMetrics.
// AcceptedPerStep at 0), not held at k as the saturation analyzer's step
// budget holds them. With k, the draft tokens a step proposes at most,
// above 0, a count over k by more than a rounding error is no count a step
// produced (domain.AcceptedOverMax), and the row reads the gauge, as the ITL
// line withholds the row's ITL; within the allowance it is read as read.
// With k 0, nothing is withheld.
//
// The fill times the capacity over the KV a request is not used: the KV a
// request is read off one scrape, the fill over a minute, and on the
// Qwen3-32B warm-up their ratio reads 271 sequences a pod where Little
// reads 210.
func RowSequences(rm domain.ReplicaMetrics, k int) float64 {
	if rm.ITLState() == domain.ITLFinite && rm.AvgITL > 0 && !math.IsInf(rm.AvgITL, 0) && rm.GenerationTokenRate > 0 {
		n := rm.GenerationTokenRate * rm.AvgITL
		accepted, ok := rm.AcceptedPerStep(0)
		switch {
		case !ok:
			return n
		case !domain.AcceptedOverMax(accepted, k):
			return n / (1 + accepted)
		}
	}
	if rm.RunningRequestsKnown && rm.RunningRequests > 0 {
		return float64(rm.RunningRequests)
	}
	return 0
}
