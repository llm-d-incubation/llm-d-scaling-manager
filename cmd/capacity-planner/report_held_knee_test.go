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
