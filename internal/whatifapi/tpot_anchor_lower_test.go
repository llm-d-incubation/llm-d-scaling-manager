package whatifapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Where the router's R_q is read inside a bucket too wide to place the
// percentile, the bucket's lower edge over the mean comes with it: the
// least R_q the histogram allows. A placed percentile and the mean asked
// carry none. The negative control is no lower edge read: the anchored
// percentile is priced as if measured, and a 12 ms p90 inside the router's
// 10-15 ms bucket read "not reachable" on every slot of the live P/D day.
func TestMeasuredTPOT_CarriesTheBucketsLowerEdge(t *testing.T) {
	at := time.Unix(1796887800, 0)
	samples, q := tpotBucketAt(at)
	lat := func(l LatencySample) map[time.Time]LatencySample { return map[time.Time]LatencySample{at: l} }
	m := q.measuredTPOT(samples, lat(measuredRouterTPOT(5.7, 0.0106, 0.010, 0.015)))
	require.NotNil(t, m)
	require.Positive(t, m.ratio)
	assert.InDelta(t, 0.010/0.0106, m.lower, 1e-9, "the 10 ms lower edge over the 10.6 ms mean")
	assert.Less(t, m.lower, m.ratio)

	m = q.measuredTPOT(samples, lat(measuredRouterTPOT(5.7, 0.0106, 0.0120, 0.0125)))
	require.NotNil(t, m)
	assert.Zero(t, m.lower, "a placed p90 carries no lower edge")

	q.k.TPOTPercentile = 0
	m = q.measuredTPOT(samples, lat(measuredRouterTPOT(5.7, 0.0106, 0.010, 0.015)))
	require.NotNil(t, m)
	assert.Zero(t, m.lower, "the mean asked")
}
