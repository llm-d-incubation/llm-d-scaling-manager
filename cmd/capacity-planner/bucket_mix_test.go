package main

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Live tab draws a day plan's bucket beside the latency a plan prices
// at its fleets. The day plan sizes each bucket at its own shape and held
// to what it measured there (its TTFT, decode's TPOT scale and R_q, the
// rate decode served); a plan at the bucket's stated lengths holds none of
// that, so the two priced one fleet apart: on a live window the day plan
// said the fleet it needed at 16:20 carried 7.84 r/s, and the plan at the
// same fleet, rate and lengths 0.72. A plan at {"bucket": T} prices the
// bucket as the day plan does: at the fleet the day plan sized for it, and
// at the fleet that ran in it, the plan's fleet limit is the day plan's.
func TestServe_BucketMixPricesTheDayPlansLimit(t *testing.T) {
	h, src := servedAPI(t)
	b, err := os.ReadFile(stairBOn)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(src.recordings, "stair.jsonl.gz"), b, 0o644))
	in, _ := apiInputs(t, h, "stair.jsonl.gz", "")
	assume := map[string]any{"a": 0.05, "vp": 130000}
	slo := map[string]any{"ttft": map[string]any{"statistic": "p90", "target": 1.0}, "tpot": map[string]any{"statistic": "mean", "target": 0.05}}
	code, body := apiPost(t, h, "/v1/dayplan", map[string]any{"inputsId": in.InputsID, "step": "5m", "slo": slo, "headroom": 0.85, "assume": assume})
	require.Equal(t, http.StatusOK, code, "%s", body)
	type counts struct{ Prefill, Decode int }
	type limit struct {
		Value *float64 `json:"value"`
	}
	var day struct {
		Buckets []struct {
			Start     string   `json:"start"`
			SizedRate *float64 `json:"sizedRate"`
			Needed    *counts  `json:"needed"`
			Actual    *counts  `json:"actual"`
			Limit     *limit   `json:"limit"`
			HadLimit  *limit   `json:"hadLimit"`
			Flags     []string `json:"flags"`
			Shape     struct {
				PromptTokens  *float64 `json:"promptTokens"`
				OutputTokens  *float64 `json:"outputTokens"`
				PrefixHitRate *float64 `json:"prefixHitRate"`
			} `json:"shape"`
		} `json:"buckets"`
	}
	require.NoError(t, json.Unmarshal(body, &day))
	plan := func(f counts, rate float64, mix any) (int, []byte) {
		return apiPost(t, h, "/v1/plan", map[string]any{"inputsId": in.InputsID, "fleet": map[string]any{"prefill": f.Prefill, "decode": f.Decode},
			"traffic": map[string]any{"classes": map[string]any{"critical": map[string]any{"rate": rate}}, "mix": mix},
			"slo":     slo, "headroom": 0.85, "assume": assume})
	}
	var out struct {
		Scenario struct {
			Mix any `json:"mix"`
		} `json:"scenario"`
		Limits struct {
			Fleet limit `json:"fleet"`
		} `json:"limits"`
		Assumed []string `json:"assumed"`
	}
	fleetLimit := func(f counts, rate float64, mix any) *float64 {
		t.Helper()
		code, body := plan(f, rate, mix)
		require.Equal(t, http.StatusOK, code, "%s", body)
		out.Limits.Fleet.Value, out.Assumed = nil, nil
		require.NoError(t, json.Unmarshal(body, &out))
		return out.Limits.Fleet.Value
	}
	same := func(a, b *float64) bool {
		return (a == nil) == (b == nil) && (a == nil || math.Abs(*a-*b) <= 1e-9*math.Max(1, math.Abs(*b)))
	}
	const maxBuckets = 5
	checked, held, apart := 0, 0, 0
	start := ""
	for _, bk := range day.Buckets {
		if bk.SizedRate == nil || bk.Needed == nil || bk.Needed.Prefill < 1 || bk.Limit == nil {
			continue
		}
		if checked == maxBuckets {
			// Each bucket prices up to three fleets: a few show it.
			break
		}
		rate := *bk.SizedRate
		if start == "" {
			start = bk.Start
		}
		mix := map[string]any{"bucket": bk.Start}
		got := fleetLimit(*bk.Needed, rate, mix)
		assert.Equal(t, map[string]any{"bucket": bk.Start}, out.Scenario.Mix, "the scenario names the bucket")
		assertPromptFrom(t, out.Assumed, readPromptWords)
		if assert.True(t, same(got, bk.Limit.Value), "bucket %s: the day plan sized %d/%d on a limit of %v r/s; the plan at the bucket's mix reads %v",
			bk.Start, bk.Needed.Prefill, bk.Needed.Decode, deref(bk.Limit.Value), deref(got)) {
			checked++
		}
		if bk.Actual != nil && bk.Actual.Prefill >= 1 && bk.Actual.Decode >= 1 && bk.HadLimit != nil {
			had := fleetLimit(*bk.Actual, rate, mix)
			assert.True(t, same(had, bk.HadLimit.Value), "bucket %s: the day plan gave the %d/%d that ran a limit of %v r/s; the plan at the bucket's mix reads %v",
				bk.Start, bk.Actual.Prefill, bk.Actual.Decode, deref(bk.HadLimit.Value), deref(had))
		}
		if slices.Contains(bk.Flags, "FallbackAnchored") || slices.Contains(bk.Flags, "DecodeServedFloor") {
			held++
		}
		// What the page sent before: the bucket's lengths and hit, stated.
		if s := bk.Shape; s.PromptTokens != nil && s.OutputTokens != nil && s.PrefixHitRate != nil {
			stated := fleetLimit(*bk.Needed, rate, map[string]any{"promptTokens": math.Round(*s.PromptTokens), "outputTokens": math.Max(1, math.Round(*s.OutputTokens)),
				"prefixHitRate": math.Round(*s.PrefixHitRate*1000) / 1000})
			assertPromptFrom(t, out.Assumed, requestMixWords)
			if !same(stated, bk.Limit.Value) {
				apart++
			}
		}
	}
	require.Positive(t, checked, "the day plan sized a bucket: %s", body)
	assert.Positive(t, held, "a bucket was held to what it measured, so the anchors are under test")
	assert.Positive(t, apart, "at stated lengths a plan prices another limit, so the bucket is under test")
	t.Logf("%d buckets: the plan at the bucket's mix priced the day plan's limit; %d held to a measurement; %d apart at stated lengths", checked, held, apart)

	// A bucket states no lengths beside it, names a bucket of the window,
	// and is a plan's or a size's: a day plan prices each at its own.
	code, body = plan(counts{1, 1}, 1, map[string]any{"bucket": start, "promptTokens": 1000})
	assert.Equal(t, http.StatusBadRequest, code, "%s", body)
	code, body = plan(counts{1, 1}, 1, map[string]any{"bucket": "2001-01-01T00:00:00Z"})
	assert.Equal(t, http.StatusBadRequest, code, "%s", body)
	code, body = apiPost(t, h, "/v1/dayplan", map[string]any{"inputsId": in.InputsID, "step": "5m", "slo": slo,
		"traffic": map[string]any{"mix": map[string]any{"bucket": start}}})
	assert.Equal(t, http.StatusBadRequest, code, "%s", body)
	code, body = apiPost(t, h, "/v1/size", map[string]any{"inputsId": in.InputsID, "slo": slo, "headroom": 0.85, "assume": assume,
		"traffic": map[string]any{"classes": map[string]any{"critical": map[string]any{"rate": 1}}, "mix": map[string]any{"bucket": start}}})
	assert.Equal(t, http.StatusOK, code, "%s", body)
}

// assertPromptFrom asserts the plan's assumed words name where its
// prompt came from as from: a plan's prompt is never a flag's.
func assertPromptFrom(t *testing.T, assumed []string, from string) {
	t.Helper()
	named := false
	for _, w := range assumed {
		assert.NotContains(t, w, assumeInputTokensWords, "no flag states a plan's prompt")
		named = named || (strings.HasPrefix(w, "prompt ") && strings.Contains(w, from))
	}
	assert.True(t, named, "the prompt is named as %s: %q", from, assumed)
}

// deref is *x, NaN for nil.
func deref(x *float64) float64 {
	if x == nil {
		return math.NaN()
	}
	return *x
}
