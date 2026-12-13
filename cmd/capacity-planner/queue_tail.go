package main

import (
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// --prefill-queue-tail prices the prefill side from the measured prompt
// sizes for one answer: the replay switch slo.SwitchTTFTPrefillQueueTail,
// which is not in learnreplay.PlannerSwitches, so it is off unless asked.
// The computed-prompt histogram is read as a size distribution
// (whatif.ReadPromptSizes), and the prefill engines' step budget
// (capacity.EngineParams.EffectiveMaxBatchedTokens, the release's default
// where the flag is unset) splits it into the body and the chunked tail
// (whatif.Prefill.QueueTail). A backtest reads each step's sizes from its
// own histograms (whatifapi.QueueTailPricer). It is not validated, so the
// flag is in flagsOutside: set, every figure reads OUTSIDE VALIDATED REGION,
// and each priced from the sizes carries whatif.PrefillQueueTail. It no
// longer gates the router's rest (prefill.RestFit): that is learned on every
// router window, flag or none, and stands for a refused hop.

// queueTailFlag is the flag's name.
const queueTailFlag = "prefill-queue-tail"

// queueTailUsage is the flag's help, on every command that takes it.
const queueTailUsage = "opt-in, not validated: price the prefill side from the measured computed-prompt sizes " +
	"(each prompt's own time at its size stretched by its pod's contention, the prompts past the step budget as " +
	"processor sharing, behind each pod's queue wait as a mixture, mixed over the pods). " +
	"Every figure reads OUTSIDE VALIDATED REGION. Off by default. The router's rest, which stands for a router hop " +
	"with no fit, is learned with it or without it"

// PricesQueueTail says the state was replayed with the measured prompt
// sizes' queue: --prefill-queue-tail, or --prefill-v3, which prices on it
// and turns its switch on (replayOptions), as the backtest and the day plan
// do (whatifapi.QueueTailPricer).
func (s *servedState) PricesQueueTail() bool { return s.queueTail || s.prefillV3 }

// queueTailSizes sets p's prompt sizes (whatif.Prefill.QueueTail) where the
// replay turned the switch on: the sizes a backtest step states, or the
// window's, at the prefill engines' step budget. A typed cv with no sizes
// stated prices none. Where no budget, no chunked prefill or no histogram is
// read, the queue models price as before, and the assumed line says so.
func (f *answerFlags) queueTailSizes(pf *pricedFleet, st *learnreplay.State, ps *learnreplay.PrefillState, p *whatif.Prefill) {
	if !ps.QueueTail {
		return
	}
	if f.set["assume-prompt-cv"] && f.statedPromptSizes == nil {
		pf.assume("no prompt sizes with a typed prompt cv (--%s)", queueTailFlag)
		return
	}
	params := variantParams(st, ps.Variant)
	switch {
	case params == nil || params.EffectiveMaxBatchedTokens <= 0:
		pf.assume("no prompt sizes: the prefill engines' step budget is not known (--%s)", queueTailFlag)
		return
	case !params.ChunkedPrefillEnabled:
		pf.assume("no prompt sizes: the prefill engines run no chunked prefill (--%s)", queueTailFlag)
		return
	}
	var s whatif.PromptSizes
	source := "the step's histogram"
	if f.statedPromptSizes != nil {
		s = *f.statedPromptSizes
	} else {
		var ok bool
		if s, ok = ps.PromptWindow.SizesWithin(pf.contextTokens); !ok {
			pf.assume("no prompt sizes: no computed-prompt histogram read (--%s)", queueTailFlag)
			return
		}
		source = "the window's histogram"
	}
	s.Budget = float64(params.EffectiveMaxBatchedTokens)
	p.QueueTail = s
	pf.assume("prefill priced from %d measured prompt sizes (%s) at a step budget of %d tokens (--%s)",
		s.N, source, params.EffectiveMaxBatchedTokens, queueTailFlag)
	law := ps.FrontQueue.Law
	if ps.V3 {
		law = ps.FrontQueue.LawV3
	}
	fq, ok := law(pf.contextTokens)
	if !ok {
		pf.assume("no front or queue law: too few prefill rows with their timing, or no whole-prompt histogram; "+
			"the body's first-come wait prices the queue and no front is priced (--%s)", queueTailFlag)
		return
	}
	p.FrontQueue = fq
	if ps.V3 {
		p.V3 = true
		prior := ""
		if fq.QueueRankPrior {
			prior = ", the prior for want of rows (the band widened)"
		}
		decode := "no decode-pod TTFT histogram read: the decode pod's TTFT at its mean"
		if fq.DecodeShape.N > 0 {
			decode = fmt.Sprintf("the decode pod's TTFT in its measured shape (%d points)", fq.DecodeShape.N)
		}
		pf.assume("v3: the queue one law on the load and the tier share (q0 %.3g, L %.3g, L^2 %.3g, u/(1-u) %.3g), "+
			"ranked with the whole prompt at co-monotone weight %.3g (fitted on %d rows%s); %s; each request's whole "+
			"prompt through its front and the router's prompt-linear steps (--%s)",
			fq.Q0, fq.Q1, fq.Q2, fq.Q3, fq.QueueRank, fq.QueueRankRows, prior, decode, prefillV3Flag)
	}
	if b := ps.FrontQueue.Bounds(); len(b) > 0 {
		p.NReadBounds = copy(p.ReadBounds[:], b)
		pf.assume("TTFT percentiles read off the %d bounds of the router's TTFT histogram, as histogram_quantile reads it; "+
			"the continuous figure is kept beside it (--%s)", p.NReadBounds, queueTailFlag)
	}
	if p.FixedOverhead > 0 {
		pf.assume("a less its overhead %.0f ms: the front law prices the pod's time outside its prefill and queue (--%s)",
			1000*p.FixedOverhead, queueTailFlag)
	}
	shaped := 0
	for _, s := range fq.PrefillShapes {
		if s.N > 0 {
			shaped++
		}
	}
	pf.assume("front, queue and prefill time coupled at co-monotone weight %.3g (fitted on %d rows); prefill time in "+
		"the measured prefill-time shape of its load quarter (%d of 4 quarters read) (--%s)",
		fq.Coupling, fq.CouplingRows, shaped, queueTailFlag)
	sseA := "no load-path series"
	if fq.SSEA >= 0 {
		sseA = fmt.Sprintf("%.4g s^2", fq.SSEA)
	}
	pf.assume("prefill front %.3g s + %.3g us a whole-prompt token, and the queue law %s (q0 %.3g, q1 %.3g, q2 %.3g) "+
		"chosen on %d rows by weighted squared error: load path %s, occupancy %.4g s^2 (--%s)",
		fq.FrontA, fq.FrontB*1e6, fq.Form, fq.Q0, fq.Q1, fq.Q2, fq.Rows, sseA, fq.SSEB, queueTailFlag)
	if fq.NLoads == 0 {
		pf.assume("no per-pod load mixture read: the pods are priced at the plan's imbalance (--%s)", queueTailFlag)
		return
	}
	top := fq.Loads[fq.NLoads-1]
	pf.assume("prefill pods priced over the measured per-pod load mixture of %d points: the law's load over its "+
		"per-pod mean at p50 %.3g, p90 %.3g, p99 %.3g of the requests, the top point %.3g (rate %.3g) holding %.3g; "+
		"%.3g of the requests on ranks at occupancy 1 or more, the law read at a rank's load (%.3g ranks a pod) (--%s)",
		fq.NLoads, fq.LoadQuantiles[0], fq.LoadQuantiles[1], fq.LoadQuantiles[2], top.Load, top.Rate, top.Share,
		fq.HotShare, fq.Ranks, queueTailFlag)
}
