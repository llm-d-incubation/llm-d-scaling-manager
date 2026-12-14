package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The controller's reader takes the planner's sequences ceiling
// (whatif.Decode.Measured): on the evening GLM-5.3 decode (the moe-ep
// class prior through a floor of 7.9 ms, 20.6k tokens a request of a
// replica's 31.6M, 202 output tokens), a mean TPOT of 11 ms is met at a
// fill of 0.13, 200 sequences a replica, where the most measured, 8.8,
// times the class's edge band, the prior's 1.152, allows 10. With the ceiling the replica
// is held at the rate 10 sequences carry, named so, and read at the
// floor's fill; with none, at the target's fill, as before. The same
// whatif.Decode prices the planner's count, so the controller's replica
// and the planner's agree on where the line stops.
func TestDecodeAtPlannerFill_TheMeasuredSequencesHoldTheFill(t *testing.T) {
	line := itl.Model{A: 0.025168866319817847, B: 0.0076385026767277235}
	cfg := tpotFillPolicy(11 * time.Millisecond)
	const capTokens, kvReq = 3.1616736e7, 20557.687
	d := fillDecode(line, cfg, capTokens, kvReq, 202, 256)
	d.Tier = whatif.TierFallback
	d.BelowBand = whatif.BelowBand{Read: true, LeastITL: 0.007882400689080984}

	open, _, ok := fillOK(plannerFill(d, 0.011, 1))
	require.True(t, ok)
	assert.Greater(t, open*capTokens/kvReq, 150.0, "the control: no ceiling, the target's fill")

	d.Measured = whatif.MeasuredSequences{Most: 8.8066, Band: 1.152}
	held, _, ok := fillOK(plannerFill(d, 0.011, 1))
	require.True(t, ok)
	// Ten sequences fill 0.0065, under the floor's own fill, (7.88 - 7.64) / 25.2
	// = 0.0097, where the line is read (whatif.Decode.full): the fill a
	// knee below the floor is priced at, as one the batch cap sets there is.
	assert.InDelta(t, (d.BelowBand.LeastITL-line.B)/line.A, held, 1e-12, "the knee's fill, at the floor")
	assert.Less(t, held, open/10)
	r, ok := whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: 0.011}, Headroom: 1}).(whatif.Answer)
	require.True(t, ok)
	assert.Equal(t, []whatif.Bound{whatif.BoundMeasuredSequences}, r.Basis.BoundBy)
	// The ceiling is an edge of the data, not a knee: the knee stays the
	// slots' own, so the controller's headroom scales that knee only.
	k, ok := whatif.KneeRate(d).(whatif.Answer)
	require.True(t, ok)
	assert.NotEqual(t, []whatif.Bound{whatif.BoundMeasuredSequences}, k.Basis.BoundBy)
}
