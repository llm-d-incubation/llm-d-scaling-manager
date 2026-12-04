package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The bands are calibrated per MoE class (cells M=...): a figure of a class
// reads its class's cell at its statistic, then over every statistic, then
// the pooled rows; a cell of another class is never read, and a class cell
// is labelled class at its own statistic only.
func TestEnvelope_EstimateBandReadsTheMoEClassCell(t *testing.T) {
	row := func(stat, cell string, q float64) EstimateBandRow {
		return EstimateBandRow{Source: EstimateModel, Family: EstimateTPOT, Statistic: stat, Cell: cell, Q: q,
			Coverage: 0.8, Clusters: 6, Figures: 40, HeldOutCoverage: 0.8}
	}
	e := Envelope{EstimateBands: []EstimateBandRow{
		row("mean", "M=moe-ep", 0.2),
		row("", "M=moe-ep", 0.25),
		row("mean", "M=unknown", 0.6),
		row("mean", "", 0.4),
		row("", "", 0.45),
	}}
	moe := map[string]string{AxisRole: "pd", ClassAxisMoE: "moe-ep"}
	r, ok := e.EstimateBand(EstimateModel, "", EstimateTPOT, "mean", moe)
	require.True(t, ok)
	assert.Equal(t, 0.2, r.Q, "its class at its statistic")
	assert.Equal(t, EstimateCalibratedClass, r.Calibration("mean"))
	r, _ = e.EstimateBand(EstimateModel, "", EstimateTPOT, "p90", moe)
	assert.Equal(t, 0.25, r.Q, "its class over every statistic")
	assert.Equal(t, EstimateCalibratedPooled, r.Calibration("p90"), "pooled over statistics")
	r, _ = e.EstimateBand(EstimateModel, "", EstimateTPOT, "mean", map[string]string{AxisRole: "pd", ClassAxisMoE: "dense"})
	assert.Equal(t, 0.4, r.Q, "a class with no cell reads the pooled row, not another class's")
	r, _ = e.EstimateBand(EstimateModel, "", EstimateTPOT, "mean", map[string]string{AxisRole: "pd"})
	assert.Equal(t, 0.4, r.Q, "no MoE class read: the pooled row")
}

// A row of fewer than MinCalibrationClusters clusters is read only where it
// is marked wide, and then by its own class first; unmarked it is skipped
// for the pooled row, as before.
func TestEnvelope_EstimateBandReadsAWideRowOfFewClusters(t *testing.T) {
	few := EstimateBandRow{Source: EstimateModel, Family: EstimateTTFT, Statistic: "mean", Cell: "M=moe-ep", Q: 0.3,
		Coverage: 0.8, Clusters: 3, Figures: 20, HeldOutCoverage: 0.75}
	pooled := EstimateBandRow{Source: EstimateModel, Family: EstimateTTFT, Statistic: "mean", Q: 0.5, Coverage: 0.8,
		Clusters: 9, Figures: 90, HeldOutCoverage: 0.8}
	class := map[string]string{ClassAxisMoE: "moe-ep"}

	r, ok := Envelope{EstimateBands: []EstimateBandRow{few, pooled}}.EstimateBand(EstimateModel, "", EstimateTTFT, "mean", class)
	require.True(t, ok)
	assert.Equal(t, 0.5, r.Q, "unmarked, too few clusters: the pooled row")

	few.Wide = true
	r, ok = Envelope{EstimateBands: []EstimateBandRow{few, pooled}}.EstimateBand(EstimateModel, "", EstimateTTFT, "mean", class)
	require.True(t, ok)
	assert.Equal(t, 0.3, r.Q, "marked wide: its class's own figures")
	assert.True(t, r.Wide)
	assert.True(t, r.HeldOutTested(), "it names a held-out coverage")
}

// A row names a held-out test by its held-out coverage; with none, only a
// row of more than MinCalibrationClusters clusters was tested.
func TestEstimateBandRow_HeldOutTestedByItsCoverage(t *testing.T) {
	assert.False(t, EstimateBandRow{Clusters: MinCalibrationClusters}.HeldOutTested())
	assert.True(t, EstimateBandRow{Clusters: MinCalibrationClusters, HeldOutCoverage: 0.81}.HeldOutTested())
	assert.Equal(t, EstimateCalibratedClass,
		EstimateBandRow{Clusters: MinCalibrationClusters, HeldOutCoverage: 0.81, Cell: "M=moe-ep", Statistic: "p90"}.Calibration("p90"))
}

// A row marked wide must rest on fewer than MinCalibrationClusters clusters.
func TestParseEnvelope_RefusesAWideRowOfEnoughClusters(t *testing.T) {
	_, err := ParseEnvelope([]byte(`{"rows":[],"estimateBands":[{"source":"model","family":"tpot","cell":"M=moe-ep","logQuantile":0.1,"coverage":0.8,"clusters":5,"figures":3,"wide":true}]}`))
	assert.Error(t, err)
	_, err = ParseEnvelope([]byte(`{"rows":[],"estimateBands":[{"source":"model","family":"tpot","cell":"M=moe-ep","logQuantile":0.1,"coverage":0.8,"clusters":4,"figures":3,"wide":true}]}`))
	assert.NoError(t, err)
}
