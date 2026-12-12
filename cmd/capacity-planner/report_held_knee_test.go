package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The report judges decode at its knee as the planner's fleet limit holds
// it (fleetRate, holdFor): its operating point is headroom times the safe
// edge of the banded knee (servedFleet.DecodeHold), never its point, so the
// report's needed search, its spares and its verdict never hold a fleet the
// fleet limit does not. On the staircase the knee's band reaches under its
// point at every decode count, and a load between headroom times the edge
// and headroom times the point is past decode's operating point. Read at
// the point, decode held there: the report asked fewer decode replicas
// than the planner's fleet limit holds.
func TestReportJudgesDecodeAtTheKneesSafeEdge(t *testing.T) {
	st := stairReplay.state(t)
	sh, err := whatifapi.ParseReportShape("measured")
	require.NoError(t, err)
	q := stairQuery(2, 2, 0)
	q.Shapes = []whatifapi.ReportShapeAsk{sh}
	r := &reporter{st: st, s: &servedState{st: st, decodeVariant: "variant-01"}, q: q, fleets: map[fleetKey]*servedFleet{}}
	r.resolveTargets()
	r.sh = sh
	below := 0
	for nd := 1; nd <= 4; nd++ {
		sf, err := r.fleet(8, nd, r.sloTTFTQ(), r.sloTPOTQ())
		require.NoError(t, err)
		h := sf.DecodeHold()
		require.Equal(t, whatif.KneeKnown, h.How, "%d decode: %+v", nd, h)
		point, ok := sf.DecodeKnee().(whatif.Answer)
		require.True(t, ok)
		if h.Edge < point.Value {
			below++
		}
		// A load midway between headroom times the edge and times the point.
		load := r.headroom * (h.Edge + point.Value) / 2
		r.load = load
		e, err := r.evaluateAt(8, nd, load, false)
		require.NoError(t, err)
		require.True(t, e.kneeOK, "%d decode: %s", nd, e.reason)
		assert.InDelta(t, r.headroom*h.Edge, e.dOp, 1e-9, "%d decode: decode's operating point is headroom times the knee's safe edge", nd)
		if h.Edge < point.Value {
			assert.False(t, e.decodeOK, "%d decode at %.3f r/s: past headroom x the safe edge %.3f r/s", nd, load, r.headroom*h.Edge)
		}
	}
	require.Positive(t, below, "a decode count whose knee's safe edge is under its point: the test reads the edge, not the point")
}

// The words name the knee a fleet is judged at, as the operating-point row
// does: decode's held at its safe edge, the TTFT's under the prefill knee,
// else the fleet knee at its point.
func TestReportHeldWords(t *testing.T) {
	for _, c := range []struct {
		e                fleetEval
		held, decodeHeld string
	}{
		{fleetEval{heldBinds: roleDecodeWord, decodeBelowPoint: true}, "the decode knee held at its safe edge", "the decode knee held at its safe edge"},
		{fleetEval{heldBinds: roleDecodeWord}, "the fleet knee", "the decode knee"},
		{fleetEval{heldBinds: rolePrefill, prefillBelowPoint: true}, "the TTFT's knee", "the decode knee"},
		{fleetEval{heldBinds: rolePrefill, prefillBelowPoint: true, decodeBelowPoint: true}, "the TTFT's knee", "the decode knee held at its safe edge"},
		{fleetEval{heldBinds: rolePrefill}, "the fleet knee", "the decode knee"},
		{fleetEval{heldBinds: roleDecodeWord, prefillBelowPoint: true}, "the fleet knee", "the decode knee"},
	} {
		assert.Equal(t, c.held, c.e.heldWords(), "%+v", c.e)
		assert.Equal(t, c.decodeHeld, c.e.decodeHeldWords(), "%+v", c.e)
	}
}

// With a TTFT target the report judges the prefill side at the TTFT's own
// knee rate (servedFleet.ttftKnee, whatifapi.TTFTKnee), the lower of the
// prefill knee and decode's part of the TTFT: the knee the planner's fleet
// limit is headroom times (fleetRate) and the plan's cap reads. On
// ttft-three-pods (a assumed at 20 ms, V_P as learned), at 3 prefill and 4
// or 8 decode, the TTFT's knee is 11.0 r/s against a prefill knee of
// 11.55, and prefill sets the held knee: its operating point (pOp) is
// headroom times the TTFT's knee, never above the fleet limit, and a load
// between headroom times the two is past the prefill side's operating
// point and is not held (the knee rests on a lower bound of V_P, so it is
// not judged: pastLowerBound). Judged at the prefill knee (served-floored,
// modelKnee), the report held loads the fleet limit refuses.
func TestReportJudgesPrefillAtTheTTFTsKnee(t *testing.T) {
	st := (&replayed{path: stair("ttft-three-pods")}).state(t)
	sh, err := whatifapi.ParseReportShape("measured")
	require.NoError(t, err)
	q := stairQuery(2, 2, 0)
	q.Assume = whatifapi.Assume{A: fp(0.02)}
	q.Shapes = []whatifapi.ReportShapeAsk{sh}
	r := &reporter{st: st, s: &servedState{st: st, decodeVariant: "variant-01"}, q: q, fleets: map[fleetKey]*servedFleet{}}
	r.resolveTargets()
	r.sh = sh
	require.NotNil(t, r.ttft)
	apart := 0
	for _, n := range [][2]int{{3, 4}, {3, 8}, {6, 8}} {
		np, nd := n[0], n[1]
		sf, err := r.fleet(np, nd, r.sloTTFTQ(), r.sloTPOTQ())
		require.NoError(t, err)
		pk, ok := sf.pf.modelKnee().(whatif.Answer)
		require.True(t, ok, "%d prefill: the prefill knee prices", np)
		tk, ok := sf.ttftKnee(r.ttft.Seconds).(whatif.Answer)
		require.True(t, ok, "%d prefill: the TTFT's knee prices", np)
		require.LessOrEqual(t, tk.Value, pk.Value, "%d prefill: premise, on this recording the TTFT's knee is not above the prefill knee", np)
		load := r.headroom * (tk.Value + pk.Value) / 2
		if tk.Value == pk.Value {
			load = r.headroom * tk.Value
		}
		e, err := r.evaluateAt(np, nd, load, false)
		require.NoError(t, err)
		require.True(t, e.kneeOK, "%d prefill: %s", np, e.reason)
		if e.heldBinds != rolePrefill {
			continue
		}
		if tk.Value < pk.Value {
			apart++
		}
		assert.InDelta(t, tk.Value, e.held, 1e-9*tk.Value, "%d prefill: held at the TTFT's knee", np)
		assert.InDelta(t, r.headroom*tk.Value, e.pOp, 1e-9*tk.Value, "%d prefill: the prefill side's operating point", np)
		assert.InDelta(t, r.headroom*tk.Value, e.op, 1e-9*tk.Value, "%d prefill: the operating point", np)
		lim := sf.Limits(r.ttft.Seconds, r.tpot.Seconds, r.headroom)
		if f, ok := lim.Fleet.(whatif.Answer); ok {
			assert.LessOrEqual(t, f.Value, e.op*(1+1e-9), "%d prefill: the fleet limit is never above the report's operating point", np)
		}
		if tk.Value < pk.Value {
			assert.False(t, e.prefillOK, "%d prefill at %.3f r/s: past headroom x the TTFT's knee %.3f r/s", np, load, r.headroom*tk.Value)
			// Past the operating point: known, or, on a knee priced from a
			// lower bound of V_P, not judged (pastLowerBound). Never held.
			assert.True(t, e.pastOperating || e.pastLowerBound, "%d prefill at %.3f r/s", np, load)
			assert.False(t, e.holds, "%d prefill at %.3f r/s", np, load)
		}
	}
	require.Positive(t, apart, "a fleet whose prefill side, at the TTFT's knee under its prefill knee, sets the held knee: the test reads the TTFT's knee")
}
