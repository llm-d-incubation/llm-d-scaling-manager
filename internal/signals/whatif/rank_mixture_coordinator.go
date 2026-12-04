package whatif

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The TTFT behind an llm-d coordinator, step by step
// (RankMixtureOptions.CoordinatorParts, the planner's backtest
// --rank-mixture-coordinator-parts, the slo analyzer's
// slo-v2-coordinator-parts; off by default). A coordinated request makes two
// calls, and the client's TTFT (the collector's, combined from the phases
// where the coordinator exports none: domain.TTFTSourceCombinedPhases) is
//
//	coordinator     its own work, its render call and the gateway hops
//	+ prefill phase routing, the router's queue, the prefill engine's
//	                pre-queue work, queue and prefill (v2's rank mixture),
//	                and the one-token answer's way back
//	+ KV transfer   the decode pod's pull of the prompt's KV (NIXL)
//	+ decode phase  routing, admission and the decode engine's first step
//
// The variant QueueRankMixtureNLLine already measures Z, the non-queue part,
// part by part: the prefill engine's pre-queue overhead, the decode engine's
// TTFT and the router's remainder (its mean less both engines'). Behind a
// coordinator its remainder holds three steps and its decode part two. With
// the switch on each step is its own line in the prompt, fitted on its own
// measured series, as every part of Z is (fitZPart):
//
//	Coordinator    the coordinator's time outside the routers
//	PrefillReturn  the prefill phase's router duration less the prefill
//	               engine's TTFT: its routing, router queue and return
//	DecodeRouting  the decode phase's router TTFT less the decode engine's:
//	               its routing and admission
//	KVTransfer     the decode pods' NIXL transfer time, where they export it
//	DecodeFirst    the decode engine's TTFT less the KV transfer
//
// The remainder is then the sum of the first three lines, and the decode
// part the sum of the last two, so the queue, the spreads and every pricing
// path read Z as before. Where the KV transfer is not exported the decode
// part is its own line, as before. The parts sum, step by step, to the
// remainder and decode series v2nl-line fits, so the change is what fitting
// each part with its own non-negative line moves, and the parts are shown
// (RankMixtureZParts.Coordinator). Steps outside a coordinator layout carry
// no parts (MixtureStep.Coordinator nil): a window with any such step is
// fitted as before, so a single-EPP window reads byte for byte the same with
// the switch on.

// CoordinatorParts is one cycle's or one step's coordinator phases,
// seconds: the coordinator's mean time outside the routers (Overhead), the
// prefill phase's mean router duration (PrefillPhase) and the decode
// phase's mean router TTFT (DecodePhase), from the router's reading
// (domain.RouterLatency), and the decode pods' mean KV transfer time
// (KVTransfer, read where KVKnown).
type CoordinatorParts struct {
	Overhead, PrefillPhase, DecodePhase float64
	KVTransfer                          float64
	KVKnown                             bool
}

// coordinatorPartsOf is the coordinator phases of rl, with the decode pods'
// mean KV transfer kv (read where kvKnown); nil outside a combined TTFT
// (domain.TTFTSourceCombinedPhases) or where either phase's mean is not
// read.
func coordinatorPartsOf(rl *domain.RouterLatency, kv float64, kvKnown bool) *CoordinatorParts {
	if rl == nil || rl.TTFTSource != domain.TTFTSourceCombinedPhases || !(rl.PrefillPhaseCountRate > 0) ||
		!(rl.DecodePhaseTTFTCountRate > 0) {
		return nil
	}
	p := &CoordinatorParts{PrefillPhase: rl.PrefillPhaseSumRate / rl.PrefillPhaseCountRate,
		DecodePhase: rl.DecodePhaseTTFTSumRate / rl.DecodePhaseTTFTCountRate}
	if rl.CoordinatorOverheadKnown {
		p.Overhead = rl.CoordinatorOverhead
	}
	if !Finite(p.PrefillPhase) || !Finite(p.DecodePhase) || !Finite(p.Overhead) {
		return nil
	}
	if kvKnown && Finite(kv) && kv >= 0 {
		p.KVTransfer, p.KVKnown = kv, true
	}
	return p
}

// coordinatorPartsSeries is the series each coordinator step is fitted on:
// the steps' mean prompt and each part's figure, for the steps zSeries reads
// the remainder on. ok is false where any of those steps carries no parts
// (a window not wholly behind a coordinator), and kv false where any lacks
// the KV transfer.
type coordinatorSeries struct {
	l, coord, prefillReturn, decodeRouting, kv, decodeFirst []float64
	kvKnown                                                 bool
	endToEnd                                                []float64
}

func coordinatorPartsSeries(steps []MixtureStep) (s coordinatorSeries, ok bool) {
	s.kvKnown = true
	for _, st := range steps {
		if !(st.PromptMean > 0 && st.DecodeTTFT > 0 && st.PrefillTTFT > 0 && st.RouterMean > 0) {
			continue
		}
		c := st.Coordinator
		if c == nil {
			return coordinatorSeries{}, false
		}
		s.l = append(s.l, st.PromptMean)
		s.coord = append(s.coord, c.Overhead)
		s.prefillReturn = append(s.prefillReturn, c.PrefillPhase-st.PrefillTTFT)
		s.decodeRouting = append(s.decodeRouting, c.DecodePhase-st.DecodeTTFT)
		s.endToEnd = append(s.endToEnd, st.RouterMean)
		if c.KVKnown {
			s.kv = append(s.kv, c.KVTransfer)
			s.decodeFirst = append(s.decodeFirst, st.DecodeTTFT-c.KVTransfer)
		} else {
			s.kvKnown = false
		}
	}
	return s, len(s.l) > 0
}

// CoordinatorZParts is Z's coordinator steps, each a line in the prompt
// fitted on its own series (fitCoordinatorParts). KVTransfer and DecodeFirst
// are zero where the KV transfer was not read on every step (KVKnown false),
// the decode part then its own line.
type CoordinatorZParts struct {
	Coordinator, PrefillReturn, DecodeRouting ZPart
	KVTransfer, DecodeFirst                   ZPart
	KVKnown                                   bool
	// PromptMean is the fit steps' mean prompt the parts are shown at, and
	// Measured each part's median over the fit steps, seconds, in the order
	// coordinator, prefill return, decode routing, KV transfer, decode
	// first; EndToEnd the measured end-to-end TTFT's median.
	PromptMean float64
	Measured   [5]float64
	EndToEnd   float64
}

// fitCoordinatorParts fits each coordinator step of steps on its own series
// and sets p's remainder and decode parts to their sums. Nil, with p
// unchanged, where the steps are not wholly behind a coordinator.
func fitCoordinatorParts(p *ZParts, steps []MixtureStep) *CoordinatorZParts {
	s, ok := coordinatorPartsSeries(steps)
	if !ok {
		return nil
	}
	c := &CoordinatorZParts{Coordinator: fitZPart(s.l, s.coord), PrefillReturn: fitZPart(s.l, s.prefillReturn),
		DecodeRouting: fitZPart(s.l, s.decodeRouting), KVKnown: s.kvKnown, EndToEnd: medianOf(s.endToEnd)}
	c.Measured[0], c.Measured[1], c.Measured[2] = medianOf(s.coord), medianOf(s.prefillReturn), medianOf(s.decodeRouting)
	for _, l := range s.l {
		c.PromptMean += l / float64(len(s.l))
	}
	p.Remainder = sumParts(p.Remainder, c.Coordinator, c.PrefillReturn, c.DecodeRouting)
	if s.kvKnown {
		c.KVTransfer, c.DecodeFirst = fitZPart(s.l, s.kv), fitZPart(s.l, s.decodeFirst)
		c.Measured[3], c.Measured[4] = medianOf(s.kv), medianOf(s.decodeFirst)
		p.Decode = sumParts(p.Decode, c.KVTransfer, c.DecodeFirst)
	}
	return c
}

// sumParts is base with its line the sum of parts' lines, identified where
// every part is; base's spread (Sigma, Shape, Server, AtMean) is kept.
func sumParts(base ZPart, parts ...ZPart) ZPart {
	base.A, base.B, base.Identified = 0, 0, true
	for _, z := range parts {
		base.A += z.A
		base.B += z.B
		base.Identified = base.Identified && z.Identified
	}
	return base
}

// at is the part's line at prompt l, seconds.
func (z ZPart) at(l float64) float64 {
	return max(z.A+z.B*l, 0)
}

// RankMixtureCoordinatorPart is one coordinator step of Z: its line
// (A seconds, B seconds a prompt token), its prediction at the fit steps'
// mean prompt and its measured median over them, seconds.
type RankMixtureCoordinatorPart struct {
	Name      string  `json:"name"`
	A         float64 `json:"a"`
	B         float64 `json:"b"`
	Predicted float64 `json:"predicted"`
	Measured  float64 `json:"measured"`
}

// RankMixtureCoordinatorParts is Z's coordinator steps as the report shows
// them (CoordinatorZParts): each step, the fit steps' mean prompt they are
// read at, and the measured end-to-end TTFT's median the full model is
// checked against (the fit window's mean ratio, RankMixtureFit.FitMean,
// reads the model against it step by step).
type RankMixtureCoordinatorParts struct {
	PromptMean float64                      `json:"promptMean"`
	Parts      []RankMixtureCoordinatorPart `json:"parts"`
	EndToEnd   float64                      `json:"endToEnd"`
}

// report is c as RankMixtureCoordinatorParts.
func (c *CoordinatorZParts) report() *RankMixtureCoordinatorParts {
	if c == nil {
		return nil
	}
	names := []string{"coordinator", "prefill return", "decode routing", "KV transfer", "decode first step"}
	zs := []ZPart{c.Coordinator, c.PrefillReturn, c.DecodeRouting, c.KVTransfer, c.DecodeFirst}
	n := 3
	if c.KVKnown {
		n = 5
	}
	out := &RankMixtureCoordinatorParts{PromptMean: c.PromptMean, EndToEnd: c.EndToEnd}
	for i := range n {
		out.Parts = append(out.Parts, RankMixtureCoordinatorPart{Name: names[i], A: zs[i].A, B: zs[i].B,
			Predicted: zs[i].at(c.PromptMean), Measured: c.Measured[i]})
	}
	return out
}

// poolCoordinatorParts is the step's coordinator phases from its window's
// cycles: the router's phases of the window's last cycle, whose router
// reading the step's measured TTFT is (mixtureStepAt), and the decode pods'
// KV transfer averaged over the cycles that read it. Nil where the last
// cycle carries none.
func poolCoordinatorParts(window []MixtureCycle) *CoordinatorParts {
	if len(window) == 0 || window[len(window)-1].Coordinator == nil {
		return nil
	}
	out := *window[len(window)-1].Coordinator
	var kv float64
	n := 0
	for _, c := range window {
		if c.Coordinator != nil && c.Coordinator.KVKnown {
			kv += c.Coordinator.KVTransfer
			n++
		}
	}
	out.KVTransfer, out.KVKnown = 0, n > 0
	if n > 0 {
		out.KVTransfer = kv / float64(n)
	}
	return &out
}
