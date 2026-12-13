package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The TPOT curve runs to decode's own knee, not the prefill knee (9q review
// m6): at a low hit fraction the prefill knee fell to 0.44 r/s, the TPOT
// curve shared its grid, and the What-if's TPOT chart, drawn over 1.8-9.5
// r/s, read "no curve in this range" though the TPOT at the rate was 11 ms.
// Here prefill knees at 10 r/s and decode at 48: the TPOT curve reaches 40.
func TestTheTPOTCurveRunsToDecodesKnee(t *testing.T) {
	r := &stubResolver{}
	fl, err := r.Fleet(Knobs{Prefill: 1, Decode: 4})
	require.NoError(t, err)
	cs, err := priceCurves(t.Context(), fl, true, true)
	require.NoError(t, err)
	require.NotEmpty(t, cs.tpot)
	most := 0.0
	for _, p := range cs.tpot {
		if p.Figure.Value != nil {
			most = max(most, p.Rate)
		}
	}
	require.Greater(t, most, 40.0, "the TPOT curve's last priced rate, decode's knee 48 r/s, prefill's 10")
	last := cs.ttft[len(cs.ttft)-1].Rate
	require.Less(t, last, 12.0, "the TTFT curve stays on the prefill knee's grid")
}
