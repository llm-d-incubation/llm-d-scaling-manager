package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"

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
