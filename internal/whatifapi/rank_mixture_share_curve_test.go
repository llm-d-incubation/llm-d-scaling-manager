package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A backtest's rankMixtureShareLoadCurve reaches the shared fit as asked;
// absent, it is the planner's default, as the main view's fit always is.
func TestRankMixtureShareLoadCurve_ReachesTheFit(t *testing.T) {
	on, off := true, false
	assert.Equal(t, whatif.DefaultRankMixtureShareLoadCurve, rankMixtureSwitchesOf(BacktestRequest{}).shared().ShareLoadCurve)
	assert.True(t, rankMixtureSwitchesOf(BacktestRequest{RankMixtureShareLoadCurve: &on}).shared().ShareLoadCurve)
	assert.False(t, rankMixtureSwitchesOf(BacktestRequest{RankMixtureShareLoadCurve: &off}).shared().ShareLoadCurve)
	assert.True(t, rankMixtureSwitchesOf(BacktestRequest{RankMixtureShareLoadCurve: &on}).options(4).ShareLoadCurve, "v2 reads it")
	nl := BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureNLLine), RankMixtureShareLoadCurve: &on}
	assert.False(t, rankMixtureSwitchesOf(nl).options(4).ShareLoadCurve, "the variant does not")
	assert.Equal(t, whatif.DefaultRankMixtureShareLoadCurve, TTFTModelOptions{Model: string(whatif.QueueRankMixture)}.switches().shareLoadCurve)
}
