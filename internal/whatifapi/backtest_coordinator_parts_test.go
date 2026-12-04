package whatifapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The coordinator parts change nothing on a source read from one router: a
// backtest of the variant answers byte for byte the same with
// rankMixtureCoordinatorParts on and off, and v2 refuses the switch.
func TestBacktest_CoordinatorPartsLeaveASingleRouterSourceAlone(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	ts, tl := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = btMixture(ts)
	req := BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4}
	off := btRun(t, fit, test, req)
	req.RankMixtureCoordinatorParts = true
	on := btRun(t, fit, test, req)
	require.NotNil(t, on.RankMixture)
	require.NotNil(t, on.RankMixture.ZParts)
	assert.Nil(t, on.RankMixture.ZParts.Coordinator, "no coordinator phases in the source")
	bOff, err := json.Marshal(off)
	require.NoError(t, err)
	bOn, err := json.Marshal(on)
	require.NoError(t, err)
	assert.Equal(t, string(bOff), string(bOn), "byte for byte")

	q, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4,
		RankMixtureCoordinatorParts: true}, time.Time{}, "")
	if err == nil {
		_, err = q.run(context.Background())
	}
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rankMixtureCoordinatorParts")
}
