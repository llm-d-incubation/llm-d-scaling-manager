package prefill

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The router's rest (DecodeTermCycle.RestLevel): what the router's TTFT
// holds outside both engines' TTFTs, the router's mean less the prefill and
// decode engines' means over its window. On a P/D fleet it is the router's
// own request processing (about linear in the prompt), the API servers, the
// hops and the sidecar, and it is not load-driven: a level that is constant
// within a minute and moves across minutes. It is learned as
//
//	rest(I) = Level + PerToken*I
//
// where PerToken is the router's request processing per prompt token (a
// least-squares line of its processing mean on the window's prompt, held at
// or above zero, 0 where the processing series is not read or the prompts
// do not spread), and Level the exponentially forgetting mean of every
// window's rest less that line, at half-life DecodeTermCycle.RestHalfLife.
// Unlike R (HopFit) no window is gated on the load: a queued prefill pod's
// queue is in both the router's mean and the prefill engine's, and the
// difference is the rest whatever the load. A window with the router holding
// requests is left out: that wait is priced apart.
//
// The rest is also read step by step (RestSteps), at the same forgetting
// weights: the router's request processing, each API server's time outside
// its engine (domain.ReplicaMetrics.AvgFrontendTime), and behind a
// coordinator that combines its phases, the coordinator's own time and each
// phase's time outside its engine. What no series places is Left: the
// network, the sidecar and the response path. The steps sum to the rest;
// they move nothing that is priced.
//
// Non-streamed requests. The EPPs' TTFT the collector reads is their
// streaming="true" series (registration routerTTFT): a request sent with no
// stream is not in it, so on the router's own figure there is no
// non-streamed share to price, and 1 - TPOT count / TTFT count there counts
// the streamed requests that never emitted a second token. Read off a
// fleet's exported series, the rest with both streams summed is several
// times the streamed-only one, and the difference tracks the non-streamed
// requests' share minute by minute: that is the non-streamed mixture, which
// the scored series leaves out. Behind a coordinator its client TTFT
// (domain.TTFTSourceCoordinator) is end to end and carries no stream label:
// a non-streamed request gets its first byte only at the end of its
// generation, so a share s of them adds s times their generation time to
// the mean, and a hump at it to the tail. There s is the TTFT observations
// with no streaming-TPOT one, 1 - TPOTCountRate/TTFTCountRate (0 where the
// TPOT count is not read), and the generation time the decode rows' mean
// output tokens times their mean ITL: both are mix inputs, read each window
// and carried at the forgetting weights (Share, OutputTokens), and the level
// is what is left, rest - PerToken*I - s*O*ITL.
//
// Behind a coordinator the router's figure is the end-to-end one the
// collector reads (domain.RouterLatency.TTFTSource: the coordinator's client
// TTFT, or its phases combined), so the rest is that figure less the pods'.
// A decode phase read alone (domain.TTFTSourceDecodePhase) is not end to end:
// it reads low by the prefill phase, and no rest is taken from it.

// DefaultRestHalfLife is the rest level's half-life where the cycle names
// none: five minutes, the controller's.
const DefaultRestHalfLife = 5 * time.Minute

// MinRestWindows is the fewest router windows a rest level is read from.
const MinRestWindows = 5

// minRestPromptSpread is the least ratio of the longest to the shortest
// window prompt for the processing line's slope to be read.
const minRestPromptSpread = 1.1

// Why no rest level was learned.
const (
	// TooFewRestWindows is a rest with fewer than MinRestWindows windows.
	TooFewRestWindows Refusal = "TooFewRestWindows"
	// NonPositiveRest is a rest level not above zero at the windows' mean
	// prompt.
	NonPositiveRest Refusal = "NonPositiveRest"
)

// RestFit is the router's rest as learned (DecodeTermCycle.RestLevel):
// Level + PerToken*I, seconds.
type RestFit struct {
	Level, PerToken float64
	// PromptTokens is the windows' mean prompt at the same forgetting
	// weights, and Low and High the p10 and p90 of the windows' rest less
	// the line, seconds: the spread across minutes, reported.
	PromptTokens, Low, High float64
	// Share is the non-streamed share s and OutputTokens their mean output
	// tokens (the decode rows'), at the forgetting weights; Generation the
	// mean of s*O*ITL the level was taken net of, seconds, reported. All
	// three are 0 off a coordinator's client TTFT (the file's comment).
	Share, OutputTokens, Generation float64
	// Steps is the rest step by step at the windows' mean prompt.
	Steps RestSteps
	// Source is the last window's TTFT source
	// (domain.RouterLatency.TTFTSource): "" the router's own.
	Source string
	// PromptSlope is the rest's prompt-linear steps (the router's request
	// processing, both API servers' time outside their engines and, behind
	// a coordinator that combines its phases, its own time) per whole-prompt
	// token, seconds: what a request's own prompt adds to its rest. From the
	// first window that reads one it is their proportional ratio (the
	// steps' forgetting mean over the whole prompt's); with MinRestWindows
	// windows whose whole prompts spread it is the least-squares slope of
	// the steps on the whole prompt, held to [0, that ratio]
	// (PromptSlopeLine). It is read whatever Refused says: a request's
	// deviation from the mean prompt needs no level. 0 with no window.
	PromptSlope     float64
	PromptSlopeLine bool
	// Windows is the windows read; HalfLife the forgetting's.
	Windows  int
	HalfLife time.Duration
	// Refused says why no level stands; "" with one.
	Refused Refusal
}

// RestSteps is the rest step by step, seconds, each the forgetting mean of
// its windows' readings at the windows' mean prompt (RestFit.PromptTokens),
// a window that does not read a step counting it 0 there, so its time
// stays in Left; each N is the windows that read it. The steps and Left sum
// to the rest net of the non-streamed generation: Level +
// PerToken*PromptTokens.
type RestSteps struct {
	// Processing is the router's request processing (the EPP's render and
	// scheduling; behind a coordinator the decode-phase EPPs').
	Processing float64
	// PrefillAPI and DecodeAPI are the prefill and decode pods' API server
	// time outside their engines (AvgFrontendTime): HTTP intake, render
	// and tokenize, and for a decode pod the stream's tail as well, so
	// DecodeAPI reads high by it.
	PrefillAPI, DecodeAPI float64
	// Coordinator is the coordinator's own time outside the routers
	// (domain.RouterLatency.CoordinatorOverhead); PrefillRouting the
	// prefill phase's router duration less the prefill engine's TTFT and
	// PrefillAPI; DecodeRouting the decode phase's router TTFT less the
	// decode engine's, Processing and DecodeAPI. All three only behind a
	// coordinator that combines its phases (TTFTSourceCombinedPhases).
	Coordinator, PrefillRouting, DecodeRouting float64
	// Left is the rest no series places: the network, the sidecar and the
	// response path.
	Left float64
	// The windows that read each step.
	ProcessingN, PrefillAPIN, DecodeAPIN, CoordinatorN int
}

// Set says r holds a level.
func (r RestFit) Set() bool { return r.Refused == "" && r.Windows > 0 }

// restSample is one router window's rest.
type restSample struct {
	at                    time.Time
	rest, prompt, process float64
	processRead           bool
	// share is s, out the decode rows' mean output tokens and itl their
	// mean ITL over the window.
	share, out, itl float64
	// papi and dapi are the API servers' time outside the engines, read
	// where apiRead says; coord, preturn and drouting the coordinator's own
	// time and each phase's mean less its engine's, read where coordRead.
	papi, dapi               float64
	papiRead, dapiRead       bool
	coord, preturn, drouting float64
	coordRead                bool
	source                   string
	// whole is the window's whole prompt (the decode rows', DecodeTermWindow
	// whole), 0 where not read.
	whole float64
}

// linear is the sample's prompt-linear steps (RestFit.PromptSlope), and
// whether it reads any.
func (s restSample) linear() (float64, bool) {
	var v float64
	read := false
	if s.processRead {
		v, read = v+s.process, true
	}
	if s.papiRead {
		v, read = v+s.papi, true
	}
	if s.dapiRead {
		v, read = v+s.dapi, true
	}
	if s.coordRead {
		v, read = v+s.coord, true
	}
	return v, read && isFinite(v) && v >= 0
}

// restPromptSlope is RestFit.PromptSlope and PromptSlopeLine of the samples
// as of now.
func restPromptSlope(samples []restSample, now time.Time, halfLife time.Duration) (float64, bool) {
	var xs, ys []float64
	var sl, sx float64
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range samples {
		v, ok := s.linear()
		if !ok || !(s.whole > 0) || !isFinite(s.whole) {
			continue
		}
		wt := math.Exp2(-float64(now.Sub(s.at)) / float64(halfLife))
		sl += wt * v
		sx += wt * s.whole
		xs, ys = append(xs, s.whole), append(ys, v)
		lo, hi = min(lo, s.whole), max(hi, s.whole)
	}
	if !(sx > 0) {
		return 0, false
	}
	ratio := sl / sx
	if len(xs) >= MinRestWindows && hi >= minRestPromptSpread*lo {
		if _, slope := ols(xs, ys); isFinite(slope) {
			return min(max(slope, 0), ratio), true
		}
	}
	return ratio, false
}

// observeRest takes the router window's rest once a SampleSpacing: the
// router's mean less the engines' rate-weighted means over the window's
// cycles (w.engines, already cut to its span), with cycles enough spanning
// it and none held.
func (w *DecodeTermWindow) observeRest(c DecodeTermCycle, router float64, r *domain.RouterLatency, span time.Duration) {
	w.restHalfLife = c.RestHalfLife
	if r.TTFTSource == domain.TTFTSourceDecodePhase {
		return
	}
	if !w.lastRest.IsZero() && c.Now.Sub(w.lastRest) < SampleSpacing {
		return
	}
	cycles := w.engines
	if len(cycles) < MinHopCycles || float64(cycles[len(cycles)-1].at.Sub(cycles[0].at)) < minHopWindowShare*float64(span) {
		return
	}
	for _, e := range cycles {
		if e.held {
			return
		}
	}
	m := halfMeans(cycles)
	rest := router - m.prefill - m.decode
	if !isFinite(rest) || !(m.prompt > 0) {
		return
	}
	s := restSample{at: c.Now, rest: rest, prompt: m.prompt, source: r.TTFTSource, whole: w.whole}
	if r.TTFTSource == domain.TTFTSourceCoordinator && r.TPOTCountRate > 0 && r.TTFTCountRate > 0 {
		// Only the coordinator's client TTFT holds non-streamed requests:
		// the EPPs' is their streamed series (the file's comment).
		s.share = min(max(1-r.TPOTCountRate/r.TTFTCountRate, 0), 1)
	}
	var wo, wi, rw, pa, pw, da, dw float64
	for _, e := range cycles {
		if e.out > 0 && e.itl > 0 {
			wo += e.rate * e.out
			wi += e.rate * e.itl
			rw += e.rate
		}
		if e.papiOK {
			pa += e.rate * e.papi
			pw += e.rate
		}
		if e.dapiOK {
			da += e.rate * e.dapi
			dw += e.rate
		}
	}
	if rw > 0 {
		s.out, s.itl = wo/rw, wi/rw
	}
	if pw > 0 {
		s.papi, s.papiRead = pa/pw, true
	}
	if dw > 0 {
		s.dapi, s.dapiRead = da/dw, true
	}
	if r.ProcessingCountRate > 0 && finitePositive(r.ProcessingSumRate) {
		s.process, s.processRead = r.ProcessingSumRate/r.ProcessingCountRate, true
	}
	if r.TTFTSource == domain.TTFTSourceCombinedPhases && r.PrefillPhaseCountRate > 0 && r.DecodePhaseTTFTCountRate > 0 {
		pp, dp := r.PrefillPhaseSumRate/r.PrefillPhaseCountRate, r.DecodePhaseTTFTSumRate/r.DecodePhaseTTFTCountRate
		if isFinite(pp) && isFinite(dp) {
			s.preturn, s.drouting, s.coordRead = pp-m.prefill, dp-m.decode, true
			if r.CoordinatorOverheadKnown && isFinite(r.CoordinatorOverhead) {
				s.coord = r.CoordinatorOverhead
			}
		}
	}
	w.lastRest = c.Now
	w.rests = append(w.rests, s)
	if len(w.rests) > maxHopSamples {
		w.rests = slices.Clone(w.rests[len(w.rests)-maxHopSamples:])
	}
}

// steps is the sample's rest step by step (RestSteps), its generation g
// taken out first: what no series places is left.
func (s restSample) steps(g float64) RestSteps {
	var out RestSteps
	if s.processRead {
		out.Processing, out.ProcessingN = s.process, 1
	}
	if s.papiRead {
		out.PrefillAPI, out.PrefillAPIN = s.papi, 1
	}
	if s.dapiRead {
		out.DecodeAPI, out.DecodeAPIN = s.dapi, 1
	}
	if s.coordRead {
		out.Coordinator, out.CoordinatorN = s.coord, 1
		out.PrefillRouting = s.preturn - out.PrefillAPI
		out.DecodeRouting = s.drouting - out.Processing - out.DecodeAPI
	}
	out.Left = s.rest - g - out.Processing - out.PrefillAPI - out.DecodeAPI - out.Coordinator - out.PrefillRouting -
		out.DecodeRouting
	return out
}

// add is a plus wt times b, the counts summed.
func (a RestSteps) add(b RestSteps, wt float64) RestSteps {
	a.Processing += wt * b.Processing
	a.PrefillAPI += wt * b.PrefillAPI
	a.DecodeAPI += wt * b.DecodeAPI
	a.Coordinator += wt * b.Coordinator
	a.PrefillRouting += wt * b.PrefillRouting
	a.DecodeRouting += wt * b.DecodeRouting
	a.Left += wt * b.Left
	a.ProcessingN += b.ProcessingN
	a.PrefillAPIN += b.PrefillAPIN
	a.DecodeAPIN += b.DecodeAPIN
	a.CoordinatorN += b.CoordinatorN
	return a
}

// scaled is a's seconds times k, its counts kept.
func (a RestSteps) scaled(k float64) RestSteps {
	a.Processing *= k
	a.PrefillAPI *= k
	a.DecodeAPI *= k
	a.Coordinator *= k
	a.PrefillRouting *= k
	a.DecodeRouting *= k
	a.Left *= k
	return a
}

// fitRest is the rest level of the samples as of now (the file's comment).
func fitRest(samples []restSample, now time.Time, halfLife time.Duration) RestFit {
	if halfLife <= 0 {
		halfLife = DefaultRestHalfLife
	}
	out := RestFit{Windows: len(samples), HalfLife: halfLife}
	if len(samples) > 0 {
		out.Source = samples[len(samples)-1].source
	}
	out.PromptSlope, out.PromptSlopeLine = restPromptSlope(samples, now, halfLife)
	if len(samples) < MinRestWindows {
		out.Refused = TooFewRestWindows
		return out
	}
	var xs, ys []float64
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range samples {
		if s.processRead {
			xs, ys = append(xs, s.prompt), append(ys, s.process)
			lo, hi = min(lo, s.prompt), max(hi, s.prompt)
		}
	}
	if len(xs) >= MinRestWindows && hi >= minRestPromptSpread*lo {
		if _, slope := ols(xs, ys); isFinite(slope) && slope > 0 {
			out.PerToken = slope
		}
	}
	var sw, level, prompt, share, output, gen float64
	var steps RestSteps
	left := make([]float64, 0, len(samples))
	for _, s := range samples {
		wt := math.Exp2(-float64(now.Sub(s.at)) / float64(halfLife))
		g := s.share * s.out * s.itl
		l := s.rest - out.PerToken*s.prompt - g
		sw += wt
		level += wt * l
		prompt += wt * s.prompt
		share += wt * s.share
		output += wt * s.out
		gen += wt * g
		steps = steps.add(s.steps(g), wt)
		left = append(left, l)
	}
	if !(sw > 0) {
		out.Refused = TooFewRestWindows
		return out
	}
	out.Level, out.PromptTokens = level/sw, prompt/sw
	out.Share, out.OutputTokens, out.Generation = share/sw, output/sw, gen/sw
	out.Steps = steps.scaled(1 / sw)
	slices.Sort(left)
	out.Low, out.High = percentileSorted(left, 0.1), percentileSorted(left, 0.9)
	if !(out.Level+out.PerToken*out.PromptTokens > 0) || !isFinite(out.Level) {
		out.Refused = NonPositiveRest
	}
	return out
}
