package main

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// resampledVariant is a decode variant whose line carries resamples both
// sides of the point, so its knee's band has a lower edge under the point.
func resampledVariant() pricedVariant {
	line := itl.Model{A: 0.004438, B: 0.001557}
	pv := pricedVariant{decode: whatif.Decode{Line: line, Band: whatif.DefaultBand(), CapacityTokens: 131072,
		KVPerRequest: 1500, OutputTokens: 1000, ReplicaCap: 64, Replicas: 2, Tier: whatif.TierOLS}}
	for _, f := range []float64{0.5, 0.7, 0.9, 1, 1.1, 1.3, 1.6} {
		pv.lines.Lines = append(pv.lines.Lines, whatif.Resample{Line: itl.Model{A: f * line.A, B: line.B}})
	}
	pv.lines.Drawn = len(pv.lines.Lines)
	return pv
}

// decodeAtLeast, the at-least rate a refused decode or fleet rate is
// answered under (fleetAtLeast), is the rate decode's knee holds a fleet at
// (holdFor): the banded knee's safe edge, never the unbanded point, which
// is higher and would ask too few pods. So on the variant as read, and
// scaled to a TPOT anchor under 1 and over 1.
func TestDecodeAtLeastIsTheKneesSafeEdge(t *testing.T) {
	read := resampledVariant()
	for _, s := range []float64{1, 0.25, 2} {
		t.Run(fmt.Sprintf("scale %g", s), func(t *testing.T) {
			pv := read
			if s != 1 {
				pv = read.scaled(s)
			}
			k, ok := pv.bandedKnee().(whatif.Answer)
			require.True(t, ok)
			require.NotNil(t, k.Band)
			require.Less(t, k.Band.Lo, k.Value, "the steep resamples read a lower knee")
			got := decodeAtLeast(pv)
			assert.InDelta(t, k.Band.Lo, got, 1e-9*k.Band.Lo, "the band's safe edge, not the point %.6g", k.Value)
			assert.Equal(t, holdFor(pv).rate, got, "the rate the fleet is held at")
			a := rateAnswer{pv: pv, ttft: whatif.Answer{Value: 1e9}, fleet: &pricedFleet{pv: &pv}}
			assert.Equal(t, got, a.fleetAtLeast(), "the fleet's at-least rate under a cheap prefill")
		})
	}
}
