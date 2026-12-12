package whatifapi

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// What a bucket measured holds at lengths stated beside it: the TTFT
// anchor and decode's TPOT scale and R_q always, the served rate while no
// stated value asks more work of a request than the bucket carried.
func TestStatedAtBucketKeepsWhatItMeasured(t *testing.T) {
	served := whatif.ServedRate{Replicas: 4, Rate: 6}
	held := Knobs{TTFTAnchor: &TTFTAnchor{Seconds: 1.2}, TPOTScale: 1.3, TPOTRatioAnchor: 1.6, DecodeServed: served,
		PromptTokens: 10000, PromptTokensRead: true, PrefillComputedTokens: 900, OutputTokens: 500}
	h := 0.9
	sr := dayShapeRead{prompt: 10000, output: 500, shaped: true, shape: DayShape{PrefixHitRate: &h}}
	lower, higher := 0.5, 0.95
	for _, c := range []struct {
		name       string
		m          Mix
		keepServed bool
	}{
		{"a shorter output", Mix{OutputTokens: 400}, true},
		{"a longer output", Mix{OutputTokens: 600}, false},
		{"a shorter prompt", Mix{PromptTokens: 8000}, true},
		{"a longer prompt", Mix{PromptTokens: 12000}, false},
		{"a higher hit", Mix{PromptTokens: 10000, PrefixHitRate: &higher}, true},
		{"a lower hit", Mix{PromptTokens: 10000, PrefixHitRate: &lower}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := statedAtBucket(held, c.m, sr)
			assert.Same(t, held.TTFTAnchor, k.TTFTAnchor, "the TTFT anchor holds")
			assert.Equal(t, 1.3, k.TPOTScale, "the TPOT scale holds")
			assert.Equal(t, 1.6, k.TPOTRatioAnchor, "R_q holds")
			if c.keepServed {
				assert.Equal(t, served, k.DecodeServed)
			} else {
				assert.Zero(t, k.DecodeServed, "no measurement says the fleet carries the rate at more work a request")
			}
			if c.m.OutputTokens != 0 {
				assert.Equal(t, c.m.OutputTokens, k.OutputTokens)
				assert.True(t, k.PromptTokensRead, "the prompt not stated stays the bucket's read one")
			}
			if c.m.PromptTokens != 0 {
				assert.Equal(t, c.m.PromptTokens, k.PromptTokens)
				assert.False(t, k.PromptTokensRead, "a stated prompt is priced as stated")
				assert.Zero(t, k.PrefillComputedTokens, "no computed prompt beside a stated one")
				require.NotNil(t, k.PrefixHit)
				want := h
				if c.m.PrefixHitRate != nil {
					want = *c.m.PrefixHitRate
				}
				assert.Equal(t, want, *k.PrefixHit, "the hit stated, else the bucket's")
			}
		})
	}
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
		assert.Equal(t, 333.0, k.OutputTokens)
		assert.Equal(t, second.PromptTokens, k.PromptTokens, "the prompt not stated is the bucket's")
	})
	t.Run("a step is refused without a bucket", func(t *testing.T) {
		_, err := scenarioOf(&e.doc, PlanRequest{InputsID: e.id, Traffic: &Traffic{Mix: &Mix{Step: "1h"}}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "traffic.mix.step")
	})
}
