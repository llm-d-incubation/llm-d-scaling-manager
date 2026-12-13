package whatifapi

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// What a bucket measured holds at lengths stated beside it: the TTFT
// anchor and decode's TPOT scale and R_q always. A stated length moves the
// priced one by its ratio to the length the bucket shows, so the bucket's
// own length prices the bucket; a prompt-only move keeps the prompt a read
// one and scales the computed prompt with it; the served rate scales down
// with longer lengths and is dropped at a lower hit.
func TestStatedAtBucketKeepsWhatItMeasured(t *testing.T) {
	served := whatif.ServedRate{Replicas: 4, Rate: 6}
	// Priced on the shape grid (10250, 512); shown as read (10000, 500).
	held := Knobs{TTFTAnchor: &TTFTAnchor{Seconds: 1.2}, TPOTScale: 1.3, TPOTRatioAnchor: 1.6, DecodeServed: served,
		PromptTokens: 10250, PromptTokensRead: true, PrefillComputedTokens: 1025, OutputTokens: 512}
	h, p, o := 0.9, 10000.0, 500.0
	sr := dayShapeRead{prompt: p, output: o, shaped: true, shape: DayShape{PromptTokens: &p, OutputTokens: &o, PrefixHitRate: &h}}
	lower, higher := 0.5, 0.95
	for _, c := range []struct {
		name               string
		m                  Mix
		prompt, output     float64
		computed, served   float64
		read               bool
		statedHit          *float64
		wantScale          float64
		wantMiss           float64
		wantServedReplicas int
	}{
		{name: "the bucket's own output", m: Mix{OutputTokens: 500}, prompt: 10250, output: 512, computed: 1025, served: 6, read: true, wantScale: 1, wantServedReplicas: 4},
		{name: "a shorter output", m: Mix{OutputTokens: 400}, prompt: 10250, output: 409.6, computed: 1025, served: 6, read: true, wantScale: 1, wantServedReplicas: 4},
		{name: "a longer output", m: Mix{OutputTokens: 600}, prompt: 10250, output: 614.4, computed: 1025,
			served: 6 * (512.0 / 614.4) * (10250 + 512) / (10250 + 614.4), read: true, wantScale: 1, wantServedReplicas: 4},
		{name: "the bucket's own prompt", m: Mix{PromptTokens: 10000}, prompt: 10250, output: 512, computed: 1025, served: 6, read: true, wantScale: 1, wantServedReplicas: 4},
		{name: "a prompt 1% longer", m: Mix{PromptTokens: 10100}, prompt: 10352.5, output: 512, computed: 1035.25,
			served: 6 * (10250 + 512) / (10352.5 + 512), read: true, wantScale: 1.01, wantServedReplicas: 4},
		{name: "a shorter prompt", m: Mix{PromptTokens: 8000}, prompt: 8200, output: 512, computed: 820, served: 6, read: true, wantScale: 0.8, wantServedReplicas: 4},
		{name: "the bucket's own hit", m: Mix{PromptTokens: 10000, PrefixHitRate: &h}, prompt: 10250, output: 512, computed: 1025, served: 6, read: true, wantScale: 1, wantServedReplicas: 4},
		{name: "a higher hit", m: Mix{PromptTokens: 10000, PrefixHitRate: &higher}, prompt: 10250, output: 512, computed: 1025 * 0.5, served: 6, read: true, wantScale: 1, wantMiss: 0.5, wantServedReplicas: 4},
		{name: "a lower hit", m: Mix{PromptTokens: 10000, PrefixHitRate: &lower}, prompt: 10250, output: 512, computed: 1025 * 5, read: true, wantScale: 1, wantMiss: 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			k, scale := statedAtBucket(held, c.m, sr)
			assert.Same(t, held.TTFTAnchor, k.TTFTAnchor, "the TTFT anchor holds")
			assert.Equal(t, 1.3, k.TPOTScale, "the TPOT scale holds")
			assert.Equal(t, 1.6, k.TPOTRatioAnchor, "R_q holds")
			assert.InDelta(t, c.wantScale, scale, 1e-12, "the prompt's scale")
			assert.InDelta(t, c.wantMiss, k.PromptMissScale, 1e-12, "the ratio of misses a stated hit moves the computed prompt by")
			assert.InDelta(t, c.prompt, k.PromptTokens, 1e-9, "the prompt priced")
			assert.InDelta(t, c.output, k.OutputTokens, 1e-9, "the output priced")
			assert.InDelta(t, c.computed, k.PrefillComputedTokens, 1e-9, "the computed prompt")
			assert.Equal(t, c.read, k.PromptTokensRead, "a moved prompt or hit stays a read one")
			if c.statedHit != nil {
				require.NotNil(t, k.PrefixHit)
				assert.Equal(t, *c.statedHit, *k.PrefixHit)
			} else {
				assert.Nil(t, k.PrefixHit, "the bucket's computed share nets the prompt")
			}
			assert.Equal(t, c.wantServedReplicas, k.DecodeServed.Replicas)
			assert.InDelta(t, c.served, k.DecodeServed.Rate, 1e-9, "the served rate")
		})
	}
	t.Run("a length stated on a bucket priced at the window's shape is priced as stated", func(t *testing.T) {
		win := Knobs{DecodeServed: served}
		k, scale := statedAtBucket(win, Mix{PromptTokens: 9000, OutputTokens: 300}, dayShapeRead{})
		assert.Equal(t, 1.0, scale)
		assert.Equal(t, 9000.0, k.PromptTokens)
		assert.Equal(t, 300.0, k.OutputTokens)
		assert.False(t, k.PromptTokensRead)
		assert.Zero(t, k.DecodeServed, "carried at lengths the bucket did not read")
		hit := 0.6
		k, _ = statedAtBucket(win, Mix{PrefixHitRate: &hit}, dayShapeRead{})
		require.NotNil(t, k.PrefixHit, "no hit shown to move off: the hit is priced as stated")
		assert.Equal(t, hit, *k.PrefixHit)
		assert.Zero(t, k.PromptMissScale)
	})
}

// A prompt moved by a ratio moves every bound of the TTFT model's bucket
// histograms by it; the window's model is left as it is.
func TestScaledPromptsMovesTheBucketsHistograms(t *testing.T) {
	inf := math.Inf(1)
	mm := &mainMixture{bucket: true, pooled: whatif.MixtureStep{Prompt: map[float64]float64{1000: 2, inf: 3}, Computed: map[float64]float64{100: 1, inf: 3}}}
	m := &experimentalModels{ttft: mm}
	got := scaledPrompts(m, 1.5, 0)
	require.NotSame(t, m, got)
	assert.Equal(t, map[float64]float64{1500: 2, inf: 3}, got.ttft.pooled.Prompt)
	assert.Equal(t, map[float64]float64{150: 1, inf: 3}, got.ttft.pooled.Computed)
	assert.Equal(t, map[float64]float64{1000: 2, inf: 3}, mm.pooled.Prompt, "the bucket's own copy is not moved")
	assert.Same(t, m, scaledPrompts(m, 1, 0), "scale 1 moves nothing")
	assert.Same(t, m, scaledPrompts(m, 1, 1), "a ratio of misses of 1 moves nothing")
	hit := scaledPrompts(m, 1, 0.5)
	assert.Equal(t, map[float64]float64{1000: 2, inf: 3}, hit.ttft.pooled.Prompt, "a hit moves no whole prompt")
	assert.Equal(t, map[float64]float64{50: 1, inf: 3}, hit.ttft.pooled.Computed, "a hit moves the computed prompts by the ratio of misses")
	window := &experimentalModels{ttft: &mainMixture{pooled: mm.pooled}}
	assert.Same(t, window, scaledPrompts(window, 1.5, 0.5), "the window's model prices its own shape")
}

// A bucket's mix names the step of the day plan it is one of: a plan of
// the bucket prices what the day plan at that step priced there. Read at
// AnchorStep, a 10m day plan's bucket of 1000- then 8000-token prompts was
// priced at its first five minutes' 1000 tokens, and a 1m day plan's bucket
// starting at 10:01 matched no bucket and was refused.
func TestBucketMixPricesTheDayPlansOwnStep(t *testing.T) {
	res, err := (&stubResolver{}).Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	res.Series = slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 8000))
	doc := res.Inputs
	doc.InputsID = contentID("inputs", res.Content)
	e := &inputsEntry{id: doc.InputsID, doc: doc, pricer: res.Pricer, series: res.Series, latency: res.Latency}

	held := func(at time.Time, step string) (Knobs, error) {
		sc, err := scenarioOf(&e.doc, PlanRequest{InputsID: e.id, Traffic: &Traffic{Mix: &Mix{Bucket: &at, Step: step}}})
		require.NoError(t, err)
		k, err := sc.knobs()
		require.NoError(t, err)
		k, _, _, err = e.heldAtBucket(sc, k, *sc.Mix.Bucket, sc.Mix.bucketStep())
		return k, err
	}

	first, err := held(t0, "")
	require.NoError(t, err)
	second, err := held(t0.Add(5*time.Minute), "")
	require.NoError(t, err)
	require.Less(t, first.PromptTokens, second.PromptTokens, "the two 5m buckets are priced apart")

	t.Run("a 10m bucket is priced at both its halves", func(t *testing.T) {
		day, err := DayPlan(t.Context(), res, DayPlanRequest{Step: "10m"}, "schema-v3")
		require.NoError(t, err)
		require.Len(t, day.Buckets, 1, "the day plan at 10m has one bucket")
		require.True(t, day.Buckets[0].Start.Equal(t0))
		k, err := held(t0, "10m")
		require.NoError(t, err)
		assert.Greater(t, k.PromptTokens, first.PromptTokens, "not the first 5m alone")
		assert.Less(t, k.PromptTokens, second.PromptTokens, "not the second 5m alone")
	})
	t.Run("a 1m bucket off the 5m grid resolves", func(t *testing.T) {
		_, err := held(t0.Add(time.Minute), "1m")
		require.NoError(t, err)
	})
	t.Run("absent, the step is AnchorStep", func(t *testing.T) {
		k, err := held(t0.Add(5*time.Minute), "5m")
		require.NoError(t, err)
		assert.Equal(t, second, k)
	})
	t.Run("lengths stated beside the bucket replace its own", func(t *testing.T) {
		at := t0.Add(5 * time.Minute)
		sc, err := scenarioOf(&e.doc, PlanRequest{InputsID: e.id, Traffic: &Traffic{Mix: &Mix{Bucket: &at, OutputTokens: 333}}})
		require.NoError(t, err)
		require.True(t, sc.Mix.stated(), "the stated length is kept beside the bucket")
		k, err := sc.knobs()
		require.NoError(t, err)
		k, _, _, err = e.heldAtBucket(sc, k, *sc.Mix.Bucket, sc.Mix.bucketStep())
		require.NoError(t, err)
		// The bucket shows the 200 tokens its cycles read and is priced on
		// the shape grid: 333 moves the priced output by 333/200.
		assert.InDelta(t, second.OutputTokens*333/200, k.OutputTokens, 1e-9)
		assert.Equal(t, second.PromptTokens, k.PromptTokens, "the prompt not stated is the bucket's")
	})
	t.Run("a step is refused without a bucket", func(t *testing.T) {
		_, err := scenarioOf(&e.doc, PlanRequest{InputsID: e.id, Traffic: &Traffic{Mix: &Mix{Step: "1h"}}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "traffic.mix.step")
	})
}
