package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A figure's band is read by its fleet's MoE class where the trends know
// it, beside the role axes, and by the role axes alone where they do not.
func TestTrendSet_ClassOfAddsTheMoEClass(t *testing.T) {
	v := 0.02
	f := Figure{Value: &v}
	ts := &trendSet{pd: true, moe: "moe-ep"}
	c := ts.classOf(f, whatif.EstimateTPOT, 4)
	assert.Equal(t, "moe-ep", c[whatif.ClassAxisMoE])
	assert.Equal(t, "pd", c[whatif.AxisRole])
	assert.Equal(t, "multi", c[whatif.AxisPrefillPods])
	agg := &trendSet{moe: "unknown"}
	assert.Equal(t, "unknown", agg.classOf(f, whatif.EstimateTPOT, 0)[whatif.ClassAxisMoE])
	none := &trendSet{pd: true}
	_, ok := none.classOf(f, whatif.EstimateTPOT, 4)[whatif.ClassAxisMoE]
	assert.False(t, ok, "no MoE class known: none is assumed")
}

// A band read from a row marked wide says so on the wire, whatever its
// factor, as does its calibration; a row not marked wide is wide only past
// whatif.EstimateWideFactor.
func TestRowBand_IsWideWhereItsRowIs(t *testing.T) {
	r := whatif.EstimateBandRow{Source: whatif.EstimateModel, Family: whatif.EstimateTPOT, Statistic: "mean", Cell: "M=moe-ep",
		Q: 0.2, Coverage: 0.8, Clusters: 3, Figures: 30, HeldOutCoverage: 0.77, Wide: true}
	b := rowBand(0.02, r.Q, "", r, "mean")
	require.NotNil(t, b)
	assert.True(t, b.Wide)
	assert.Equal(t, whatif.EstimateCalibratedClass, b.Calibration)
	assert.True(t, BandCalibrationOf(&r).Wide)
	r.Wide, r.Clusters = false, 6
	assert.False(t, rowBand(0.02, r.Q, "", r, "mean").Wide)
	assert.False(t, BandCalibrationOf(&r).Wide)
	assert.True(t, rowBand(0.02, 1.2, "", r, "mean").Wide, "past the wide factor")
}
