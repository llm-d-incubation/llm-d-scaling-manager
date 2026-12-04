package whatif

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The hold law's fleet: one prefill pod with a 6e9-byte CPU tier whose GPU
// serves 1% of the prompt, storing 5e8 bytes a second per request a second
// (T_tier = 12 / rate s), and a decode pod whose reuse gaps all fall between
// 40 and 60 s: the lab's shape (a small prefill GPU pool, multi-turn
// sessions with a 40 s gap), its figures made up.
const holdPrompt, holdGPUShare, holdReusable = 4000.0, 0.01, 0.7

// holdGapCDF is the share of holdGaps' gaps at or under g.
func holdGapCDF(g float64) float64 { return min(max((g-40)/20, 0), 1) }

// holdGaps is the decode pod's reuse-gap histogram, cumulative.
func holdGaps() []domain.LatencyBucket {
	return []domain.LatencyBucket{{UpperBound: 20, Rate: 0}, {UpperBound: 40, Rate: 0}, {UpperBound: 60, Rate: 1},
		{UpperBound: 120, Rate: 1}, {UpperBound: math.Inf(1), Rate: 1}}
}

// holdRows is one cycle at rate r: the prefill pod, its tier hit
// holdReusable G(T_tier), and the decode pod with the session gaps.
func holdRows(r, tierBytes float64) (prefillRows, decodeRows []domain.ReplicaMetrics) {
	store := 5e8 * r
	tier := holdReusable * holdGapCDF(tierBytes/store)
	hit := holdGPUShare + (1-holdGPUShare)*tier
	prefillRows = []domain.ReplicaMetrics{{PodName: "p", VariantName: "p", Ready: true, RequestRate: r, RequestRateKnown: true,
		PrefillComputedTokenRate: r * holdPrompt * (1 - hit), PrefillComputedTokenRateKnown: true, AvgInputTokensRecent: holdPrompt,
		ComputedTokensBuckets: []domain.LengthBucket{{UpperBound: 8000, Rate: r * 0.5}, {UpperBound: math.Inf(1), Rate: r}},
		CachedTokenRateBySource: []domain.SourceRate{{Source: SourceDevice, Rate: r * holdPrompt * holdGPUShare},
			{Source: SourceHost, Rate: r * holdPrompt * (1 - holdGPUShare) * tier}},
		TotalKvCapacityTokens: 21856, KVTierTokens: 21856 * tierBytes / 3.2e9, KVTierBytes: tierBytes,
		KVTransferRates: []domain.KVTransferRate{{Kind: domain.KVTransferOffloadStore, ByteRate: store, SecondsRate: 0.01}}}}
	decodeRows = []domain.ReplicaMetrics{{PodName: "d", VariantName: "d", Ready: true, KVReuseGapBuckets: holdGaps()}}
	return prefillRows, decodeRows
}

// holdSteps is the lab's staircase, r/s.
var holdSteps = []float64{0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.6, 0.8, 1, 1.5, 2, 3}

// holdStaircase is the window over the lab's staircase, five cycles a
// step, the decode's gaps noted where session is set.
func holdStaircase(tierBytes float64, session bool) *PromptWindow {
	return holdStaircaseOf(holdSteps, tierBytes, session)
}

// holdStaircaseOf is holdStaircase over the steps given, in order.
func holdStaircaseOf(steps []float64, tierBytes float64, session bool) *PromptWindow {
	w := &PromptWindow{}
	at := time.Unix(0, 0)
	i := 0
	for _, r := range steps {
		for range 5 {
			p, d := holdRows(r, tierBytes)
			w.Note(p, i, at.Add(time.Duration(i)*15*time.Second))
			if session {
				w.NoteSessionGaps(i, d)
			}
			i++
		}
	}
	return w
}

// The small tier end to end: the window reads the tier's bytes, its store
// line, the decode's session gaps and the reusable share, and the law gives
// back the hit at every step of the staircase and the collapse once T_tier
// is under the 40 s gap. The GPU residency law does not close here (no
// residency on the prefill pod): TierHit, the law this replaces, gives no
// tier law at all.
func TestTierHoldHit_SmallTierCollapsesUnderTheGap(t *testing.T) {
	w := holdStaircase(6e9, true)
	assert.Nil(t, w.TierHit(1), "the GPU residency law does not close: no tier law")
	tier := w.TierHoldHit(1)
	require.NotNil(t, tier)
	require.NotNil(t, tier.Hold)
	assert.Nil(t, tier.Model, "no GPU residency law")
	assert.Equal(t, GapSourceSession, tier.Hold.GapSource)
	assert.InDelta(t, holdReusable, tier.Hold.Reusable, 1e-9)
	assert.InDelta(t, 5e8, tier.Hold.StorePerRate, 1e-3)
	assert.InDelta(t, 0, tier.Hold.StoreBase, 1e-3)
	assert.True(t, tier.Onset.Reached, "the computed share rose with the store rate")
	assert.True(t, tier.Measured)

	prompt, _, _, _ := w.Prompt()
	low, ok := tier.PricedAt(1, 0.1, prompt)
	require.True(t, ok)
	for _, r := range []float64{0.1, 0.2, 0.25, 0.3, 0.4, 1, 3} {
		got, ok := tier.PricedAt(1, r, prompt)
		require.True(t, ok)
		want := holdReusable * holdGapCDF(12/r)
		assert.InDelta(t, want, got.TierHit, 1e-6, "tier hit at %v r/s", r)
		assert.InDelta(t, 12/r, got.HoldSeconds, 1e-3)
		// The priced prompt moves by the law from the window's own hit, so
		// the level is the window's, and the ratio between two rates the
		// law's.
		assert.InDelta(t, holdPrompt*(1-holdGPUShare)*(1-want), got.ComputedTokens, 0.1*holdPrompt,
			"computed tokens a request at %v r/s", r)
		assert.InDelta(t, (1-got.TotalHit)/(1-low.TotalHit), got.ComputedTokens/low.ComputedTokens, 1e-9)
	}

	// Priced where the prompt was read collapsed (the window's last five
	// minutes are 1.5-3 r/s), the knee is today's: the tier has nothing
	// left to lose past it.
	p := Prefill{VP: 12000, FixedLatency: 0.05, Imbalance: 1, Replicas: 1, PromptTokens: prompt}
	today := PrefillKnee(p)
	p.Tier = tier
	assert.Equal(t, today, PrefillKnee(p))

	// Read at low load (the staircase walked down, its last five minutes at
	// 0.1 r/s, where the tier serves 0.7 of the prompt), the knee priced at
	// that prompt is past the collapse, so the tier lowers it.
	down := slices.Clone(holdSteps)
	slices.Reverse(down)
	w = holdStaircaseOf(down, 6e9, true)
	tier = w.TierHoldHit(1)
	require.NotNil(t, tier)
	require.True(t, tier.Measured)
	prompt, _, _, _ = w.Prompt()
	p = Prefill{VP: 12000, FixedLatency: 0.05, Imbalance: 1, Replicas: 1, PromptTokens: prompt}
	atLow, ok := PrefillKnee(p).(Answer)
	require.True(t, ok)
	p.Tier = tier
	got, ok := PrefillKnee(p).(Answer)
	require.True(t, ok)
	t.Logf("prefill knee at the low-load prompt %.4g r/s, with the tier's hold law %.4g r/s", atLow.Value, got.Value)
	assert.Less(t, got.Value, atLow.Value*0.5, "the computed tokens a request triple past the collapse")
	assert.Equal(t, []Bound{BoundKVTier}, got.Basis.BoundBy)
}

// The control: a tier sixteen times larger holds every gap at every step.
// Its hit is the reusable share throughout, nothing rises with the store
// rate, and the prefill knee does not move, to the bit.
func TestTierHoldHit_LargeTierHoldsTheKnee(t *testing.T) {
	w := holdStaircase(96e9, true)
	tier := w.TierHoldHit(1)
	require.NotNil(t, tier)
	prompt, _, _, _ := w.Prompt()
	for _, r := range []float64{0.1, 0.4, 1, 3} {
		got, ok := tier.PricedAt(1, r, prompt)
		require.True(t, ok)
		assert.InDelta(t, holdReusable, got.TierHit, 1e-9, "rate %v", r)
	}
	assert.False(t, tier.Measured)
	p := Prefill{VP: 12000, FixedLatency: 0.05, Imbalance: 1, Replicas: 1, PromptTokens: prompt}
	today := PrefillKnee(p)
	p.Tier = tier
	assert.Equal(t, today, PrefillKnee(p))
}

// The fallback: with no decode gaps noted, the tier pod's own GPU reuse
// gaps are the law's, named as read short.
func TestTierHoldHit_FallsBackToTheTierPodsGaps(t *testing.T) {
	w := &PromptWindow{}
	at := time.Unix(0, 0)
	for i, r := range []float64{0.1, 0.1, 0.1, 0.15, 0.2, 0.3, 0.4, 1, 2, 3} {
		p, _ := holdRows(r, 6e9)
		p[0].KVReuseGapBuckets = holdGaps()
		w.Note(p, i, at.Add(time.Duration(i)*15*time.Second))
	}
	tier := w.TierHoldHit(1)
	require.NotNil(t, tier)
	assert.Equal(t, GapSourceTierPod, tier.Hold.GapSource)
}

// Negative controls: no gap histogram from any source, no stated tier, or
// a store rate that does not rise with the rate: no hold law.
func TestTierHoldHit_NoInputNoLaw(t *testing.T) {
	assert.Nil(t, holdStaircase(6e9, false).TierHoldHit(1), "no gaps read")

	w := &PromptWindow{}
	at := time.Unix(0, 0)
	for i, r := range []float64{0.1, 0.2, 0.4, 1, 2, 3} {
		p, d := holdRows(r, 6e9)
		p[0].KVTierTokens, p[0].KVTierBytes = 0, 0
		w.Note(p, i, at.Add(time.Duration(i)*15*time.Second))
		w.NoteSessionGaps(i, d)
	}
	assert.Nil(t, w.TierHoldHit(1), "no stated tier")

	w = &PromptWindow{}
	for i, r := range []float64{0.1, 0.2, 0.4, 1, 2, 3} {
		p, d := holdRows(r, 6e9)
		p[0].KVTransferRates[0].ByteRate = 1e8
		w.Note(p, i, at.Add(time.Duration(i)*15*time.Second))
		w.NoteSessionGaps(i, d)
	}
	assert.Nil(t, w.TierHoldHit(1), "a store rate flat in the rate")

	var nilWindow *PromptWindow
	nilWindow.NoteSessionGaps(0, nil)
	assert.Nil(t, nilWindow.HoldPoints())
}

// NoteSessionGaps reaches only the cycle the hold history kept.
func TestNoteSessionGaps_OnlyTheCycleNoted(t *testing.T) {
	w := &PromptWindow{}
	p, d := holdRows(0.2, 6e9)
	w.Note(p, 3, time.Unix(0, 0))
	w.NoteSessionGaps(4, d)
	assert.Nil(t, w.hold[0].sessionGap, "another cycle")
	w.NoteSessionGaps(3, d)
	assert.Equal(t, 1.0, w.hold[0].sessionGap[60])
}
