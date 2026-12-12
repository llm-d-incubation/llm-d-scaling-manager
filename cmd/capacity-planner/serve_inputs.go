package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The refusals an inputs document carries where the source has no figure.
const (
	// reasonNotRecorded is a figure the replayed state does not carry.
	reasonNotRecorded = "NotRecorded"
	// reasonNoPerRequestLengths is a mix with no lengths per request.
	reasonNoPerRequestLengths = "NoPerRequestLengths"
	// reasonUnreadableArgument is a figure an engine argument sets in a form
	// the parser cannot read (capacity.EngineParams.Unresolved).
	reasonUnreadableArgument = "UnreadableArgument"
)

// sideLine is a decode side priced by the decode variant's line
// (pricedFleet.decodeSide).
const sideLine = "line"

// termITLBFloor is the inputs term of the intercept B the floor below the band
// gives a line refused PinnedDefaultB (floorB): what assume.itlBFromFloor
// would price at.
const termITLBFloor = "itlBFloor"

// inputsDoc is the inputs document of a fleet read at the recorded counts:
// what the source saw, the policy's SLO, and every term with its source, in
// the words and figures the CLI's JSON gives them (wireTTFT, wireInputs). A
// term the fleet did not reach before a refusal is absent; the refusal names
// the term it stopped at.
func inputsDoc(f *answerFlags, st *learnreplay.State, pv *pricedVariant, ps *learnreplay.PrefillState, pf *pricedFleet,
	info whatifapi.SourceInfo, series []whatifapi.SeriesSample) whatifapi.InputsResponse {
	doc := whatifapi.InputsResponse{Model: st.ModelID, Namespace: st.Namespace, Source: info,
		Fleet: whatifapi.FleetInfo{Decode: whatifapi.RoleInfo{Variant: pv.state.Variant, Replicas: pv.decode.Replicas,
			GPUsPerReplica: pv.state.GPUsPerReplica, Engine: engineInfo(&pv.state)}},
		Assumed: append([]string{}, pf.in.Assumed...)}
	if ps != nil {
		doc.Fleet.Prefill = &whatifapi.RoleInfo{Variant: ps.Variant, Replicas: ps.Pods, GPUsPerReplica: variantGPUs(st, ps.Variant),
			Engine: engineInfo(variantState(st, ps.Variant))}
		doc.Fleet.Prefill.StartSeconds, doc.Fleet.Prefill.StartSeeded = roleStart(st, domain.RolePrefill)
		doc.Fleet.Prefill.StartLead = roleStartLead(st, domain.RolePrefill)
	}
	// The fleet is the serving replicas (whatifapi.ServingAt): the median
	// over the window up to the cycle, the count a day plan bucket's Actual
	// and the controller replay's Running read. The cycle's own rows read
	// one group short whenever one scrape missed a Pod, and every default
	// plan is priced at this fleet.
	if n, ok := whatifapi.ServingAt(series, st.At); ok {
		doc.Fleet.Decode.Replicas = n.Decode
		if doc.Fleet.Prefill != nil {
			doc.Fleet.Prefill.Replicas = n.Prefill
		}
	}
	doc.Fleet.Decode.StartSeconds, doc.Fleet.Decode.StartSeeded = roleStart(st, domain.RoleDecode)
	doc.Fleet.Decode.StartLead = roleStartLead(st, domain.RoleDecode)
	doc.Observed = observedOf(pv, pf)
	doc.Observed.Rate = observedRate(series, st.At, info.Kind)
	doc.Policy = policyOf(f, st, pf)
	doc.Terms = termsOf(f, st, pv, pf)
	doc.Router = f.router.routerParams(st.RouterGate)
	if ps != nil && ps.HitAtCount {
		// The law the prefix hit at another count is priced with, fitted on
		// the prompt window as priceHitAtCount fits it, whether or not this
		// fleet's TTFT was priced: the main view's model and a backtest's
		// count cells read it from here.
		doc.PrefillHitModel = hitModelOf(ps, max(ps.Pods, ps.PromptWindow.MaxPods()))
	}
	return doc
}

// startRole is the role whose start roleStart reads for role: role itself
// where the replay learned a start for it, the aggregated role where it
// learned one for that instead, and "" where it learned neither.
func startRole(st *learnreplay.State, role string) string {
	for _, r := range []string{role, domain.RoleBoth} {
		if s, ok := st.RoleStartSeconds[r]; ok && s > 0 {
			return r
		}
	}
	return ""
}

// roleStart is the start time the replay's saturation analyzer learned for
// role (learnreplay.State.RoleStartSeconds), the aggregated role's where it
// learned none for role, and whether it is a seed; nil where it learned
// neither.
func roleStart(st *learnreplay.State, role string) (*float64, bool) {
	r := startRole(st, role)
	if r == "" {
		return nil, false
	}
	s := st.RoleStartSeconds[r]
	return &s, st.RoleStartSeeded[r]
}

// roleStartLead is the other terms of role's scale-up lead the replay read
// (learnreplay.State.StartLead), with the p90 of the role roleStart reads
// the start from (startRole): the lead compares the two, so a role with its
// own start and no kept starts takes no p90, not the aggregated role's. Nil
// where the replay read none.
func roleStartLead(st *learnreplay.State, role string) *whatifapi.StartLeadInfo {
	l := st.StartLead
	if l == nil {
		return nil
	}
	info := &whatifapi.StartLeadInfo{DetectionSeconds: l.DetectionSeconds, WarmUpSeconds: l.WarmUpSeconds}
	if r := startRole(st, role); r != "" {
		if p, ok := l.RoleStartQuantileSeconds[r]; ok && p > 0 {
			info.StartP90Seconds = &p
		}
	}
	return info
}

// figure is an answered figure in unit.
func figure(v float64, unit string) whatifapi.Figure { return whatifapi.Figure{Value: &v, Unit: unit} }

// refused is a refused figure.
func refused(reason, detail string) whatifapi.Figure {
	return whatifapi.Figure{Refused: &whatifapi.Refusal{Reason: reason, Detail: detail}}
}

// refusedBy is the figure u refuses.
func refusedBy(u whatif.Unanswerable) whatifapi.Figure {
	return whatifapi.Figure{Refused: &whatifapi.Refusal{Reason: string(u.Reason), Detail: u.Detail, Flags: whatifapi.FlagNames(u.Flags),
		AssumedTermDecides: u.AssumedTermDecides}}
}

// observedRate is the request rate the source measured, r/s: the mean over
// series' cycles up to at (the cycle the inputs are read at) of each
// cycle's arrival rate, as a day plan's bucket reads it (rate.mean). The
// rate is the router's, the coordinator's where it is split
// (learnreplay.CycleSample.ArrivalRate); a cycle whose input carried none
// reads the decode rows' rates summed and flags the figure
// RateFromDecodeRows, as a bucket is, even where no cycle carried the
// router's rate. A cycle with neither is idle, a known 0 (whatif.ArrivalOf).
// It is refused, in the source's words (whatifapi.SourceNoun of kind), only
// where no cycle is read: a plan's rate then defaults to the operating
// point.
func observedRate(series []whatifapi.SeriesSample, at time.Time, kind string) whatifapi.Figure {
	var sum float64
	n, known := 0, 0
	for _, x := range series {
		if !at.IsZero() && x.At.After(at) {
			continue
		}
		sum += x.Rate
		n++
		if x.RateKnown {
			known++
		}
	}
	if n == 0 {
		return refused(reasonNotRecorded, fmt.Sprintf("the %s holds no cycle to read a request rate from; "+
			"a plan's rate defaults to the operating point, headroom times the lower knee", whatifapi.SourceNoun(kind)))
	}
	rate := figure(sum/float64(n), "r/s")
	if known < n {
		rate.Flags = []string{whatifapi.FlagRateFromDecodeRows}
	}
	return rate
}

// observedOf is the traffic the source saw: the whole prompt, the hit it
// was served at, the output, and the prompt's spread. The rate is
// observedRate's, set beside it.
//
// The prompt is the whole one, as a plan's stated prompt is
// (whatifapi.Mix.PromptTokens, netted by the hit once) and as the day
// plan's buckets read it: on a P/D fleet what the prefill pods computed is
// already net of their cache, and beside the hit it would be netted twice.
// That computed prompt is the promptTokens term. Only where neither the
// decode rows nor the prefill pods read a whole prompt is it the computed
// one.
func observedOf(pv *pricedVariant, pf *pricedFleet) whatifapi.Observed {
	o := whatifapi.Observed{
		OutputTokens: figure(pv.shape.AvgOutputTokens, "tokens"),
		Buckets:      whatifapi.Buckets(),
		Mix: whatifapi.ObservedMix{Refused: &whatifapi.Refusal{Reason: reasonNoPerRequestLengths,
			Detail: "the source carries the mean prompt and its spread, not a length per request: no share per bucket, " +
				"so the \"if all traffic were bucket b\" view shows every bucket"}},
	}
	prompt := pv.shape.AvgInputTokens
	if !(prompt > 0) && pf.refused == nil {
		prompt = pf.fleet.Prefill.WholePromptTokens
		if !(prompt > 0) {
			prompt = pf.in.PromptTokens
		}
	}
	o.PromptTokens = figure(prompt, "tokens")
	hit := figure(pv.shape.PrefixHitRate, "")
	o.PrefixHitRate = &hit
	o.PromptBucket = whatifapi.BucketOf(prompt)
	if pf.refused != nil {
		o.PromptCV = refusedBy(*pf.refused)
	} else {
		o.PromptCV = figure(pf.in.PromptCV, "")
		if pf.fleet.Prefill.PromptCVAssumed {
			o.PromptCV.Flags = []string{string(whatif.AssumedPromptSpread)}
		}
	}
	return o
}

// policyOf is the policy's SLO, the headroom the CLI reads, and the
// flow-control state the fleet was priced at.
func policyOf(f *answerFlags, st *learnreplay.State, pf *pricedFleet) whatifapi.PolicyInfo {
	p := whatifapi.PolicyInfo{Headroom: f.headroomFor(st.Policy), FlowControl: pf.in.FlowControl}
	if rp := st.RouterPolicy; rp.Cycles > 0 {
		p.Router = &rp
	}
	if p.FlowControl == "" {
		p.FlowControl = "not read"
	}
	if st.Policy == nil || st.Policy.SLO == nil {
		return p
	}
	if t := st.Policy.SLO.TTFT; t != nil {
		p.TTFT = &whatifapi.PolicyObjective{Statistic: st.Policy.SLO.TTFTStatistic(), Seconds: t.Target.Seconds()}
	}
	if t := st.Policy.SLO.TPOT; t != nil {
		p.TPOT = &whatifapi.PolicyObjective{Statistic: "mean", Seconds: t.Target.Seconds()}
	}
	return p
}

// contextOf is the fleet's context window: the smallest --max-model-len the
// named variants' recorded engine arguments set (the prefill and the decode
// variant; others are not the fleet's), or why none is known. A variant
// whose argument the parser could not read makes the window unknown: its
// engine may refuse shorter prompts than the others allow, so no smaller
// figure is offered in its place.
func contextOf(variants []learnreplay.VariantState, names ...string) whatifapi.Figure {
	var n int64
	for _, v := range variants {
		if !slices.Contains(names, v.Variant) {
			continue
		}
		if v.MaxModelLenUnresolved {
			return refused(reasonUnreadableArgument, fmt.Sprintf("variant %s sets a --max-model-len this planner cannot read: "+
				"the context window is unknown", v.Variant))
		}
		if v.MaxModelLen > 0 && (n == 0 || v.MaxModelLen < n) {
			n = v.MaxModelLen
		}
	}
	if n == 0 {
		return refused(reasonNotRecorded, "the engines' recorded arguments have no readable --max-model-len: the model's own "+
			"context applies, and the source does not carry it")
	}
	return figure(float64(n), "tokens")
}

// termsOf is every term the fleet was read from, as the CLI's JSON names its
// source.
func termsOf(f *answerFlags, st *learnreplay.State, pv *pricedVariant, pf *pricedFleet) []whatifapi.Term {
	var terms []whatifapi.Term
	add := func(name, source string, fig whatifapi.Figure) {
		terms = append(terms, whatifapi.Term{Name: name, Source: source, Figure: fig})
	}
	in := pf.in
	switch {
	case pf.refused == nil:
		add("vp", in.VPSource+" "+in.VPOrigin, figure(in.VP, "tokens/s"))
		add("a", in.FixedLatencySource, figure(in.FixedLatencySeconds, "s"))
		add("imbalance", in.ImbalanceSource, figure(in.Imbalance, ""))
		add("promptTokens", in.PromptSource, figure(in.PromptTokens, "tokens"))
		add("promptCV", in.PromptCVSource, figure(in.PromptCV, ""))
		add("transferSecondsPerToken", in.TransferSource, figure(in.TransferSecondsPerToken, "s"))
		if in.DecodeSide == sideLine {
			add("routerHop", in.RouterHopSource, figure(in.RouterHopBaseSeconds, "s"))
		}
	case pf.refused.Reason == whatif.NoFixedLatency:
		add("vp", in.VPSource+" "+in.VPOrigin, figure(in.VP, "tokens/s"))
		add("a", "", refusedBy(*pf.refused))
	case pf.refused.Reason == whatif.NoPrefillCapacity:
		add("vp", "", refusedBy(*pf.refused))
	default:
		add("prefill", "", refusedBy(*pf.refused))
	}
	if knee := whatif.KneeRate(pv.decode); isRefused(knee) {
		u := pv.qualify(knee).(whatif.Unanswerable)
		add("itlLine", "", refusedBy(u))
		// The B a typed assume.itlBFromFloor would price at, for the page to
		// show beside its ITL B box.
		if u.Reason == whatif.PinnedDefaultB && pv.state.Tier == whatif.TierPinnedB && pv.state.Refitted {
			if b, why := floorB(pv.state); why == "" {
				add(termITLBFloor, "the floor below the band, not priced unless assumed", figure(b, "s"))
			}
		}
	} else {
		add("itlA", pv.state.Tier, figure(pv.decode.Line.A, "s"))
		add("itlB", pv.state.Tier, figure(pv.decode.Line.B, "s"))
	}
	add("capacityTokens", pv.capacitySource(), figure(pv.decode.CapacityTokens, "tokens"))
	add("kvPerRequest", pv.kvSource, figure(pv.decode.KVPerRequest, "tokens"))
	add("batchCap", pv.state.BatchCapSource, figure(float64(pv.perRank), "sequences per rank"))
	add(whatifapi.TermMaxModelLen, "engine arguments", contextOf(st.Variants, pf.variant, pv.state.Variant))
	// R_q at p90, a TPOT percentile's usual ask; a plan reads its own.
	r := f.ratioFor(st, 0.9)
	if r.refused != nil {
		add("tpotRatio", "p90", refusedBy(*r.refused))
	} else {
		fig := figure(r.ratio.Value, "")
		fig.Flags = whatifapi.FlagNames(r.flags)
		add("tpotRatio", "p90 "+sourceLearned, fig)
	}
	return terms
}

// isRefused reports whether r is a refusal.
func isRefused(r whatif.Result) bool {
	_, ok := r.(whatif.Unanswerable)
	return ok
}
