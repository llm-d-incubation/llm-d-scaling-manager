package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"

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
