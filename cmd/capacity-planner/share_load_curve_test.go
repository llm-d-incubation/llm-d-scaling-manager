package main

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// --rank-mixture-share-load-curve reaches the request as given; not given,
// the request leaves it to the planner's default
// (whatif.DefaultRankMixtureShareLoadCurve).
func TestBacktest_ShareLoadCurveFlagReachesTheRequest(t *testing.T) {
	on, off := true, false
	for _, given := range []*bool{nil, &on, &off} {
		f := backtestFlags{rankMixtureTTFT: true}
		if given != nil {
			require.NoError(t, optionalBool{&f.rankMixtureShareLoadCurve, whatif.DefaultRankMixtureShareLoadCurve}.Set(strconv.FormatBool(*given)))
		}
		var req whatifapi.BacktestRequest
		f.rankMixtureRequest(&req, &whatifapi.Resolved{})
		if given == nil {
			assert.Nil(t, req.RankMixtureShareLoadCurve)
			continue
		}
		require.NotNil(t, req.RankMixtureShareLoadCurve, *given)
		assert.Equal(t, *given, *req.RankMixtureShareLoadCurve, *given)
	}
}
