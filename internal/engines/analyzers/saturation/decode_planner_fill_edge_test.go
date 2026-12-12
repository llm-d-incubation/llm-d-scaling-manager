package saturation

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A line's error that is no number (NaN or infinite) prices no edge, and
// the fill prices nothing (noFill): the k1/k2 path stands. Before, an
// infinite error read as none, and the replica was priced at the knee's
// point.
func TestDecodeAtPlannerFill_AnErrorThatIsNoNumberPricesNoFill(t *testing.T) {
	line := itl.Model{A: 0.04, B: 0.008}
	cfg := tpotFillPolicy(32 * time.Millisecond)
	for _, e := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		for _, tpot := range []float64{0, 0.025} {
			d := fillDecode(line, cfg, 376_480, 1250, 500, 256)
			d.FloorError = e
			fill, scale, refused := plannerFill(d, tpot, 0.85)
			assert.Equal(t, "NoFill", string(refused), "error %g, target %g s", e, tpot)
			assert.Zero(t, fill*scale, "error %g, target %g s", e, tpot)
		}
	}
}

// edgeUnreadDecode is a pinned-B line 4 ms + 40 ms x k whose error, 2 ms,
// raises it onto the default intercept (itl.DefaultBaselineSec): the point
// prices a knee, the raised line refuses it (whatif.PinnedDefaultB), so
// the knee's safe edge is not read.
func edgeUnreadDecode(t *testing.T) whatif.Decode {
	t.Helper()
	d := fillDecode(itl.Model{A: 0.04, B: 0.004}, tpotFillPolicy(32*time.Millisecond), 376_480, 1250, 500, 256)
	d.Tier = whatif.TierPinnedB
	d.FloorError = itl.DefaultBaselineSec - 0.004
	up := d
	up.Line.B += d.FloorError
	_, refused := whatif.KneeRate(up).(whatif.Unanswerable)
	require.True(t, refused, "premise: the raised line refuses its knee")
	_, priced := whatif.KneeRate(d).(whatif.Answer)
	require.True(t, priced, "premise: the point prices")
	return d
}

// Where the point prices a knee and its safe edge is not read, the fill
// is priced at the stricter of the reader's figures, flagged as a ceiling
// on k1/k2 (KneeEdgeUnread): with no target, the knee's point; with a
// target, its rate as RateForTPOT caps it. Before, the replica was
// refused (noFill) and stood on k1/k2 whatever k1/k2 was, which may sell
// more than the knee's point.
func TestDecodeAtPlannerFill_AnUnreadEdgeIsACeiling(t *testing.T) {
	d := edgeUnreadDecode(t)
	point, ok := whatif.KneeRate(d).(whatif.Answer)
	require.True(t, ok)
	fill, scale, refused := plannerFill(d, 0, 0.85)
	assert.Equal(t, "KneeEdgeUnread", string(refused))
	assert.InDelta(t, point.Basis.Fill, fill, 1e-12, "the knee's fill")
	assert.InDelta(t, 1.0, scale, 1e-12, "at the point")

	// 15 ms is met at fill 0.275, 11.0 r/s, under the operating point 11.4:
	// the target's fill, over the headroom the threshold takes back.
	target, ok := whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: 0.015}, Headroom: 0.85}).(whatif.Answer)
	require.True(t, ok)
	require.NotContains(t, target.Basis.BoundBy, whatif.BoundOperatingPoint, "premise: the target binds")
	fill, scale, refused = plannerFill(d, 0.015, 0.85)
	assert.Equal(t, "KneeEdgeUnread", string(refused))
	assert.InDelta(t, target.Basis.Fill, fill, 1e-12, "the target's fill")
	assert.InDelta(t, 1/0.85, scale, 1e-12)
}
