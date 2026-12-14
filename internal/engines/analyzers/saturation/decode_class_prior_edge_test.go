package saturation

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// withFallbackBands runs t with the per-class decode fallback bands set.
func withFallbackBands(t *testing.T, bs []whatif.FallbackBand) {
	t.Helper()
	old := whatif.DecodeFallbackBands
	whatif.DecodeFallbackBands = bs
	t.Cleanup(func() { whatif.DecodeFallbackBands = old })
}

// The controller's mu on the class prior is held to the class's edge
// (whatif.MeasuredSequencesBand), the one the planner reads on the prior
// and on the fallback line alike: here the fallback band, 1.25, narrower
// than the prior's 1.5. Four sequences a replica measured hold mu at
// floor(4 x 1.25) = 5 a replica, not floor(4 x 1.5) = 6.
func TestDecodeClassPrior_MuHeldToTheClassEdge(t *testing.T) {
	withPriors(t, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 1.5, Clusters: 6},
		Mu: whatif.FallbackBand{Factor: 1.5, Clusters: 6}}})
	withFallbackBands(t, []whatif.FallbackBand{{Cell: "", Factor: 1.25, Coverage: 0.9, Clusters: 5}})
	four := priorDecodeRunning(t, 4)
	// As TestDecodeClassPrior_MuHeldToTheMeasuredSequences: n sequences a
	// replica, n / ITL / 1000 tokens, the prior read at the band's bottom.
	b := 0.012 / (1 + 3*0.30)
	assert.InDelta(t, 5/(b*(1+3*0.15))/1000, four, 1e-3, "mu at the class's edge, 5 sequences a replica")
}

// The controller's mu is held at the band, not at ceil(Most). Most is a
// Little's-law mean (itl.RowSequences): 87.5 tokens a second at 12 ms is
// 1.05 sequences a replica. At the moe-ep-like band of 1.152 mu stops at
// 1.05 x 1.152 = 1.21 sequences a replica; ceil(1.05) = 2 priced it 1.65
// times further, past anything the band allows.
func TestDecodeClassPrior_MuHeldAtTheBandNotTheWholeCount(t *testing.T) {
	withPriors(t, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 1.152, Clusters: 6},
		Mu: whatif.FallbackBand{Factor: 1.5, Clusters: 6}}})
	withFallbackBands(t, []whatif.FallbackBand{{Cell: "", Factor: 2, Coverage: 0.9, Clusters: 5}})
	mu := priorDecodeWith(t, func(rm *domain.ReplicaMetrics) { rm.GenerationTokenRate = 1.05 / 0.012 })
	b := 0.012 / (1 + 3*0.30)
	at := func(seqs float64) float64 { return seqs / (b * (1 + 3*0.15)) / 1000 }
	assert.InDelta(t, at(1.05*1.152), mu, 1e-3, "mu at 1.21 sequences a replica, not at %.4g (2)", at(2))
}

// With no calibrated band left (a NaN fallback band, a prior's band of 1),
// the edge stands at the most measured, and a fleet held there never moves
// it. The controller logs it once per variant per cycle, not once per pod:
// four pods here, one line, naming the class, the edge and both bands. With
// no sequences read there is no edge, and with a calibrated band nothing is
// wrong: neither is logged.
func TestDecodeClassPrior_AnUncalibratedEdgeIsLogged(t *testing.T) {
	logged := func(fallback, prior float64, running int) []map[string]any {
		withPriors(t, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: prior, Clusters: 6},
			Mu: whatif.FallbackBand{Factor: 1.5, Clusters: 6}}})
		withFallbackBands(t, []whatif.FallbackBand{{Cell: "", Factor: fallback, Coverage: 0.9, Clusters: 5}})
		_, logs := priorDecodeLogged(t, func(rm *domain.ReplicaMetrics) {
			if running > 0 {
				rm.RunningRequests, rm.RunningRequestsKnown = running, true
			}
		})
		entries := logs.FilterMessage("measured-sequences-edge-uncalibrated").All()
		out := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			out = append(out, e.ContextMap())
		}
		return out
	}
	got := logged(math.NaN(), 1, 4)
	require.Len(t, got, 1, "four pods, one variant: one line")
	assert.Equal(t, "decode", got[0]["variant"])
	assert.Equal(t, whatif.ClassUnknown, got[0]["class"])
	assert.InDelta(t, 4.0, got[0]["most"], 0)
	assert.InDelta(t, 4.0, got[0]["edge"], 0)
	assert.Empty(t, logged(math.NaN(), 1, 0), "no sequences read: no edge to log")
	assert.Empty(t, logged(1.25, 1.5, 4), "a calibrated edge is not logged")
}
