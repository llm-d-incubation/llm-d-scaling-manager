package prefill

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// mixRun runs 20 minutes of a cycle every 15 s: the router's streamed TTFT
// at 2.4 s and 10 r/s, its TPOT at 25 ms, the decode rows at 500 output
// tokens and a 20 ms ITL, and set to shape each cycle's router reading.
func mixRun(w *DecodeTermWindow, start time.Time, set func(r *domain.RouterLatency)) {
	at := start
	for range 20 * 4 {
		c := hopCycle(at, 2.4, 10, 8000)
		c.Decode[0].AvgITL, c.Decode[0].AvgITLKnown, c.Decode[0].AvgOutputTokens = 0.02, true, 500
		c.Router.TPOTSumRate, c.Router.TPOTCountRate = 0.025*9.9, 9.9
		set(c.Router)
		w.Observe(c)
		at = at.Add(15 * time.Second)
	}
}

// The streaming="false" series: s is the false count over both, and O the
// false mean less the true one over the router's TPOT. Neither is the rest's
// switch: the mix is read with RestLevel off.
func TestStreamMix_FromTheStreamingLabel(t *testing.T) {
	w := NewDecodeTermWindow()
	mixRun(w, termT0, func(r *domain.RouterLatency) {
		r.NonStreamedTTFTCountRate = 0.5                   // s = 0.5 / 10.5
		r.NonStreamedTTFTSumRate = 0.5 * (2.4 + 400*0.025) // 400 tokens past the streamed TTFT
	})
	m := w.Estimate().StreamMix
	require.True(t, m.Set(), "%+v", m)
	assert.InDelta(t, 0.5/10.5, m.Share, 1e-12)
	assert.InDelta(t, 400, m.OutputTokens, 1e-9)
	assert.InDelta(t, 2.4+400*0.025, m.MeasuredSeconds, 1e-9)
	assert.Equal(t, StreamMixFromLabel, m.Source)
	assert.Equal(t, DefaultRestHalfLife, m.HalfLife)
	assert.False(t, w.Estimate().Rest.Set(), "the rest is not read with RestLevel off")
}

// Without the router's TPOT the decode rows' ITL stands for it.
func TestStreamMix_TheDecodeITLWithNoRouterTPOT(t *testing.T) {
	w := NewDecodeTermWindow()
	mixRun(w, termT0, func(r *domain.RouterLatency) {
		r.TPOTSumRate, r.TPOTCountRate = 0, 0
		r.NonStreamedTTFTCountRate, r.NonStreamedTTFTSumRate = 1, 2.4+300*0.02
	})
	m := w.Estimate().StreamMix
	require.True(t, m.Set(), "%+v", m)
	assert.InDelta(t, 300, m.OutputTokens, 1e-9)
}

// Behind a coordinator that combines its phases, the decode-phase EPPs' own
// streamed series is the one the false series is set against.
func TestStreamMix_CombinedPhasesReadTheDecodePhase(t *testing.T) {
	w := NewDecodeTermWindow()
	mixRun(w, termT0, func(r *domain.RouterLatency) {
		r.TTFTSource = domain.TTFTSourceCombinedPhases
		r.DecodePhaseTTFTSumRate, r.DecodePhaseTTFTCountRate = 1.0*8, 8
		r.NonStreamedTTFTCountRate, r.NonStreamedTTFTSumRate = 2, 2*(1.0+200*0.025)
	})
	m := w.Estimate().StreamMix
	require.True(t, m.Set(), "%+v", m)
	assert.InDelta(t, 0.2, m.Share, 1e-12)
	assert.InDelta(t, 200, m.OutputTokens, 1e-9)
}

// Behind a coordinator's client TTFT, s is 1 - TPOT/TTFT and O the decode
// rows' output; a streaming="false" series there is not read, since an EPP
// serving both phases counts the prefill-phase calls in it.
func TestStreamMix_BehindACoordinator(t *testing.T) {
	w := NewDecodeTermWindow()
	mixRun(w, termT0, func(r *domain.RouterLatency) {
		r.TTFTSource = domain.TTFTSourceCoordinator
		r.TPOTCountRate = 0.96 * r.TTFTCountRate
		r.NonStreamedTTFTCountRate, r.NonStreamedTTFTSumRate = 5, 5
	})
	m := w.Estimate().StreamMix
	require.True(t, m.Set(), "%+v", m)
	assert.InDelta(t, 0.04, m.Share, 1e-9)
	assert.InDelta(t, 500, m.OutputTokens, 1e-9)
	assert.Zero(t, m.MeasuredSeconds)
	assert.Equal(t, StreamMixFromCoordinator, m.Source)
}

// On the router's own streamed TTFT with no streaming="false" series nothing
// is read: 1 - TPOT/TTFT there is the one-token streamed requests.
func TestStreamMix_NoneOnTheRoutersStreamedTTFTAlone(t *testing.T) {
	w := NewDecodeTermWindow()
	mixRun(w, termT0, func(r *domain.RouterLatency) {})
	m := w.Estimate().StreamMix
	assert.False(t, m.Set(), "%+v", m)
	assert.Zero(t, m.Windows)
}

// The mix forgets at the half-life the cycle names: the planner's is its
// fit window, so its figure is the window's mean; the controller's minutes
// follow the latest mix.
func TestStreamMix_ForgetsAtTheCyclesHalfLife(t *testing.T) {
	run := func(halfLife time.Duration) StreamMixFit {
		w := NewDecodeTermWindow()
		at := termT0
		for _, ns := range []float64{0.5, 2} {
			for range 60 * 4 {
				c := hopCycle(at, 2.4, 10, 8000)
				c.RestHalfLife = halfLife
				c.Router.TPOTSumRate, c.Router.TPOTCountRate = 0.25, 10
				c.Router.NonStreamedTTFTCountRate, c.Router.NonStreamedTTFTSumRate = ns, ns*(2.4+100*0.025)
				w.Observe(c)
				at = at.Add(15 * time.Second)
			}
		}
		return w.Estimate().StreamMix
	}
	controller := run(0)
	assert.InDelta(t, 2/12.0, controller.Share, 0.002, "the controller's figure is the latest hour's")
	planner := run(Retention)
	assert.Equal(t, Retention, planner.HalfLife)
	assert.InDelta(t, (0.5/10.5+2/12.0)/2, planner.Share, 0.01, "the planner's is the window's")
}
