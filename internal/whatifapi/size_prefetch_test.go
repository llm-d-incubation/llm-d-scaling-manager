package whatifapi

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Until a fleet meets the scenario, a size prices each decode count's
// prefill column at once (sizer.prefetchColumn), not one fleet after the
// next: on the live P/D recording a size past the prefill knee priced 101
// fleets in turn, 0.72 s each, and took 73 s with none found. Its answer
// and its count of fleets priced are the search's in turn. The negative
// control is the search in turn: no two fleets are ever priced together.
func TestSizePricesAPrefillColumnAtOnce(t *testing.T) {
	ask := func(r *stubResolver) (SizeResponse, int64) {
		var inFlight, most atomic.Int64
		r.onFleet = func(Knobs) {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
		req := sizeAt(inputsOf(t, h), 15, 0.05)
		req.MaxReplicas = &FleetKnob{Prefill: intp(8), Decode: intp(2)}
		out, _ := sizeOf(t, h, req)
		return out, most.Load()
	}
	out, most := ask(&stubResolver{})
	assert.Equal(t, 5, out.Searched, "the fleets the search in turn priced: 5, the prefetched ones it never asked left out")
	require.NotNil(t, out.Unmet, "no fleet within 8 prefill and 2 decode serves 15 r/s")
	assert.Equal(t, rolePrefill, out.Unmet.Role)
	assert.Equal(t, ReasonReplicaBound, out.Unmet.Refused.Reason)
	assert.Equal(t, FleetCounts{Prefill: 8, Decode: 2}, out.Unmet.AtBound.Fleet)
	assert.GreaterOrEqual(t, most, int64(2), "the prefill column was priced in turn")
}
