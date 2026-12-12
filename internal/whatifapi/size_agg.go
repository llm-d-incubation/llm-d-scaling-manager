package whatifapi

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// POST /v1/size on a fleet with no prefill role: the fewest pods whose
// aggregated limit reaches the rate, priced as a day plan prices one bucket
// (dayplan_agg.go), on the whole window's step. The answer's fleet is the
// pods' count in Decode, Prefill 0, and carries no plan: POST /v1/plan
// prices a P/D fleet. Provisional, as every aggregated figure is.

// SizeAggregated is how a size of a fleet with no prefill role was priced
// (SizeResponse.Aggregated): the models and terms as a day plan names them
// (DayAggregated), the TTFT and TPOT at the answer's pods and the rate, the
// terms the source could not price (Refused) and the flags the sizing
// carries.
type SizeAggregated struct {
	DayAggregated
	// TTFTAt and TPOTAt are the latency at the answer's pods (or the bound,
	// unmet) and the rate, at the targets' statistics; absent where the
	// target is not asked.
	TTFTAt *Figure `json:"ttftAt,omitempty"`
	TPOTAt *Figure `json:"tpotAt,omitempty"`
	// Refused is every term the source could not price, which the size
	// dropped, with what it did instead; empty when every term priced.
	Refused []DayRefusal `json:"refused"`
	Flags   []string     `json:"flags,omitempty"`
	Notes   []string     `json:"notes"`
}

// sizeAggregated is size on a fleet with no prefill role.
func (s *Server) sizeAggregated(ctx context.Context, e *inputsEntry, req SizeRequest) ([]byte, error) {
	if len(e.series) == 0 {
		return nil, InputErrorf("the inputs have no prefill role and carry no cycles: a fleet with no prefill role is sized on the aggregated " +
			"models fitted on its cycles; resolve a recording or a Prometheus window")
	}
	bound, err := sizeBound(req.MaxReplicas)
	if err != nil {
		return nil, err
	}
	on, err := sizeOn(req.SizeOn)
	if err != nil {
		return nil, err
	}
	spare := 0
	if req.Spare != nil {
		if spare = *req.Spare; spare < 0 || spare > MaxSpare {
			return nil, InputErrorf("spare %d, want 0 to %d replicas of each role", spare, MaxSpare)
		}
	}
	sc, err := scenarioOf(&e.doc, req.planAt(FleetCounts{Prefill: 1, Decode: 1}))
	if err != nil {
		return nil, err
	}
	if sc.Concurrency != nil {
		return nil, InputErrorf("traffic.classes.critical.concurrency: a size needs a rate; give the rate to size the pods for")
	}
	if sc.Rate == nil {
		return nil, InputErrorf("traffic.classes.critical.rate: give the rate to size the fleet for")
	}
	k, err := sc.knobs()
	if err != nil {
		return nil, err
	}
	id := contentID("size", struct {
		Scenario   Scenario
		Bound      FleetCounts
		On         string
		Spare      int `json:",omitempty"`
		Aggregated bool
	}{sc, bound, on, spare, true})
	if b, ok := s.sizes.get(id); ok {
		return b, nil
	}
	return s.sizeFlight.doFor(ctx, id, func() ([]byte, error) {
		if b, ok := s.sizes.get(id); ok {
			return b, nil
		}
		if !acquire(s.planSlots) {
			return nil, errBusy
		}
		defer func() { <-s.planSlots }()
		out, err := sizeAggregatedOf(ctx, e, sc, k, bound, spare)
		if err != nil {
			return nil, err
		}
		out.SchemaVersion, out.WhatifSchema, out.SizeID, out.InputsID, out.Banner = SchemaVersion, s.whatifSchema, id, e.id, banner
		out.SizeOn = on
		if on == SizeOnLow {
			out.Aggregated.Notes = append(out.Aggregated.Notes, "sizeOn low: an aggregated limit carries no span over V_P and f, so the low end is the limit itself.")
		}
		body, err := marshal(out)
		if err != nil {
			return nil, err
		}
		return s.sizes.add(id, body), nil
	})
}

// windowAgg is e's aggregated sizing of sc's rate on the whole window's
// step, within bound: the question, the group, and how it is priced. A day
// plan's bucket (Mix.Bucket) is priced as that day plan prices it: at the
// bucket's own step and the pods that ran in it, with the knobs held to
// what it measured (aggAtBucket), so a plan of a fleet at that bucket
// prices the figure the day plan priced there.
func windowAgg(e *inputsEntry, sc Scenario, k Knobs, bound FleetCounts, rate float64) (*dayQuestion, *dayGroup, *SizeAggregated, error) {
	m := e.aggModels()
	q := &dayQuestion{e: e, sc: sc, k: k, bound: bound, agg: m, noTTFT: !(sc.TTFT.Target > 0)}
	first, last := e.series[0].At, e.series[len(e.series)-1].At
	from, to, pods, gk := first.Add(-time.Nanosecond), last, m.fitPods, k
	if at := sc.Mix.Bucket; at != nil {
		// The day plan's knobs carry the window's TTFT anchor, which a
		// bucket that measured none keeps (dayQuestionOf).
		q.k.TTFTAnchor = e.ttftAnchor(q.k.TTFTPercentile, sc.TTFT.Target, q.k.Headroom)
		var err error
		if gk, from, to, pods, err = e.aggAtBucket(sc, q.k, *at, sc.Mix.bucketStep()); err != nil {
			return nil, nil, nil, err
		}
	}
	refused := []DayRefusal{}
	g, err := q.aggGroup(from, to, gk, pods, rate, &refused)
	if err != nil {
		return nil, nil, nil, err
	}
	agg := &SizeAggregated{DayAggregated: *m.info(), Refused: refused, Flags: g.flags}
	agg.Notes = q.aggNotes(&agg.DayAggregated, []*aggGroup{g.agg})
	return q, g, agg, nil
}

// latencyAt sets agg's TTFT and TPOT at n pods and rate.
func (agg *SizeAggregated) latencyAt(q *dayQuestion, a *aggGroup, n int, rate float64) error {
	if !q.noTTFT {
		if r := a.ttftAt(n, rate); r != nil {
			f := figureOf(r, unitSeconds, true)
			agg.TTFTAt = &f
		}
	}
	if q.sc.TPOT == nil {
		return nil
	}
	r, err := a.tpotAt(q, n, rate)
	if err != nil || r == nil {
		return err
	}
	f := figureOf(r, unitSeconds, true)
	agg.TPOTAt = &f
	return nil
}

// aggStep is n pods' aggregated limit at the plan's headroom, against rate.
func (q *dayQuestion) aggStep(a *aggGroup, n int, rate float64) (SizeStep, error) {
	r, err := q.aggLimit(a, n, q.sc.Headroom)
	if err != nil {
		return SizeStep{}, err
	}
	st := SizeStep{Fleet: FleetCounts{Decode: n}, Limit: figureOf(r, unitRate, false), Binding: []string{}}
	st.Binding = append(st.Binding, st.Limit.BoundBy...)
	if v, ok := valueOf(r); ok {
		st.Headroom = Figure{Value: ptr(v - rate), Unit: unitRate}
	}
	return st, nil
}

// sizeAggregatedOf sizes sc's rate on e's aggregated models, within bound,
// with spare pods added to the answer.
func sizeAggregatedOf(ctx context.Context, e *inputsEntry, sc Scenario, k Knobs, bound FleetCounts, spare int) (*SizeResponse, error) {
	rate := *sc.Rate
	q, g, agg, err := windowAgg(e, sc, k, bound, rate)
	if err != nil {
		return nil, err
	}
	a := g.agg
	out := &SizeResponse{Rate: rate, MaxReplicas: bound, Spare: spare, Minimizes: MinimizesReplicas, Aggregated: agg}
	if g.refused && alwaysAnswers(e.pricer) {
		// Nothing bounds the pods: the largest count searched, nothing known.
		out.Answer = &SizeAnswer{Fleet: FleetCounts{Decode: bound.Decode}, Binding: []string{},
			Flags: []string{FlagSLOUnmetAtMax, string(whatif.NothingKnown), "Refused" + ReasonAggregatedNothingPriced}}
		return out, nil
	}
	if g.refused {
		out.Unmet = &SizeUnmet{Refused: Refusal{Reason: ReasonAggregatedNothingPriced, Detail: "neither TTFT nor TPOT is priced, and no knee is read: nothing bounds the pods"},
			Role: roleDecode, AtBound: SizeStep{Fleet: FleetCounts{Decode: bound.Decode}, Binding: []string{}}}
		return out, nil
	}
	n, ok, err := smallest(1, bound.Decode, func(n int) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		ok, _, err := q.aggServes(a, n, rate)
		return ok, err
	})
	if err != nil {
		return nil, err
	}
	defer func() { out.Searched = len(a.limits) }()
	var flags []string
	if !ok && alwaysAnswers(e.pricer) {
		// No pod count within the bound: the largest searched, flagged.
		n, ok, flags = bound.Decode, true, []string{FlagSLOUnmetAtMax}
	}
	if !ok {
		st, err := q.aggStep(a, bound.Decode, rate)
		if err != nil {
			return nil, err
		}
		x := 0.0
		if st.Limit.Value != nil {
			x = *st.Limit.Value
		}
		out.Unmet = &SizeUnmet{Refused: Refusal{Reason: ReasonReplicaBound,
			Detail: fmt.Sprintf("At %d pods, the bound, the aggregated limit is %.4g r/s, short of %.4g r/s", bound.Decode, x, rate)},
			Role: roleDecode, AtBound: st}
		return out, agg.latencyAt(q, a, bound.Decode, rate)
	}
	st, err := q.aggStep(a, n, rate)
	if err != nil {
		return nil, err
	}
	ans := &SizeAnswer{Fleet: st.Fleet, Limit: st.Limit, Headroom: st.Headroom, Binding: st.Binding, Flags: flags}
	if n > 1 {
		f, err := q.aggStep(a, n-1, rate)
		if err != nil {
			return nil, err
		}
		ans.FewerDecode = &f
	}
	if gp := e.doc.Fleet.Decode.GPUsPerReplica; gp > 0 {
		w := FleetCounts{Decode: gp}
		ans.GPUsPerReplica, ans.GPUs = &w, ptrInt(n*gp)
	}
	ans.WithSpare = WithSpare(ans.Fleet, spare, FleetCounts{Decode: e.doc.Fleet.Decode.GPUsPerReplica})
	out.Answer = ans
	return out, agg.latencyAt(q, a, n, rate)
}

// PlanAggregated is a plan of a fleet with no prefill role priced on the
// aggregated models (PlanResponse.Aggregated): its pods and rate, the TTFT
// and TPOT there and the pods' limit at the SLO and headroom, beside the
// planner's own figures, which price no aggregated TTFT. Provisional.
type PlanAggregated struct {
	SizeAggregated
	Pods  int        `json:"pods"`
	Rate  float64    `json:"rate"`
	Limit FleetLimit `json:"limit"`
}

// planAggregatedOf is sc's plan on e's aggregated models: nil where e has
// a prefill role, or sc no rate to price at.
func planAggregatedOf(e *inputsEntry, sc Scenario) (*PlanAggregated, error) {
	if e.doc.Fleet.Prefill != nil || sc.Rate == nil || len(e.series) == 0 || sc.Fleet.Decode < 1 {
		return nil, nil
	}
	k, err := sc.knobs()
	if err != nil {
		return nil, err
	}
	n, rate := sc.Fleet.Decode, *sc.Rate
	q, g, agg, err := windowAgg(e, sc, k, FleetCounts{Prefill: 1, Decode: n}, rate)
	if err != nil {
		return nil, err
	}
	out := &PlanAggregated{SizeAggregated: *agg, Pods: n, Rate: rate, Limit: FleetLimit{Binding: []string{}}}
	if g.refused {
		out.Limit.Figure = refusedFigure(&Refusal{Reason: ReasonAggregatedNothingPriced, Detail: "neither TTFT nor TPOT is priced, and no knee is read: nothing bounds the pods"})
		return out, nil
	}
	r, err := q.aggLimit(g.agg, n, sc.Headroom)
	if err != nil {
		return nil, err
	}
	one, err := q.aggLimit(g.agg, n, 1)
	if err != nil {
		return nil, err
	}
	out.Limit.Figure, out.Limit.WithoutHeadroom = figureOf(r, unitRate, false), figureOf(one, unitRate, false)
	out.Limit.Binding = append(out.Limit.Binding, out.Limit.BoundBy...)
	out.Limit.CapApplied = slices.Contains(out.Limit.BoundBy, string(whatif.BoundOperatingPoint))
	return out, out.latencyAt(q, g.agg, n, rate)
}
