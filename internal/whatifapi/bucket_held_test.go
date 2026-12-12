package whatifapi

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
	t.Run("a step is refused without a bucket", func(t *testing.T) {
		_, err := scenarioOf(&e.doc, PlanRequest{InputsID: e.id, Traffic: &Traffic{Mix: &Mix{Step: "1h"}}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "traffic.mix.step")
	})
}
