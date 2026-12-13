package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A decode priced on the class prior or the fallback line is not read past
// the most sequences a replica was measured to run, times the band it
// carries (whatif.Decode.Measured); one on its own line is held by FitTop,
// and carries none. Every decode knows the fleet its floor was read on.
func TestMeasuredSequences_ThePlannerSetsTheCeiling(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.9, Coverage: 0.9, Clusters: 7}},
		[]whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Coverage: 0.9, Clusters: 6}}})
	priced := func(prior bool, line itl.Model, tier string) pricedVariant {
		st := narrowFleetState(line, tier, true)
		st.DecodeFallbackBandByClass = true
		if prior {
			st.Variants[0].Readings.All = st.Variants[0].Readings.All[:2]
			st.DecodeClassPrior = true
		}
		st.Variants[0].MeasuredSequences = 6.5
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		return vs[0]
	}

	pv := priced(true, itl.Model{}, "")
	require.NotNil(t, pv.prior)
	assert.Equal(t, whatif.MeasuredSequences{Most: 6.5, Band: 2.2}, pv.decode.Measured, "the prior's band")
	assert.Equal(t, 11, pv.decode.BelowBand.Replicas)

	pv = priced(false, itl.Model{}, "")
	require.NotNil(t, pv.fallback)
	assert.Equal(t, whatif.MeasuredSequences{Most: 6.5, Band: 1.9}, pv.decode.Measured, "the fallback line's band")

	own := priced(false, itl.Model{A: 0.03, B: 0.01}, whatif.TierOLS)
	require.Nil(t, own.fallback)
	require.Nil(t, own.prior)
	assert.Zero(t, own.decode.Measured, "an own line carries no ceiling")
	assert.Equal(t, 11, own.decode.BelowBand.Replicas)
}
