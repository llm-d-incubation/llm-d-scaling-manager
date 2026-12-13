package whatifapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// twoMixSeries is a source of two five-minute mixes, as the evening ran
// them: long prompts that mostly hit (110k whole, 4.5% computed: hit
// 0.955), then short ones that hit less (20k whole, 17% computed: hit
// 0.83).
func twoMixSeries() []SeriesSample {
	t0 := time.Date(2026, 12, 13, 17, 30, 0, 0, time.UTC)
	out := make([]SeriesSample, 0, 40)
	for i := range 40 {
		prompt, computed := 110000.0, 0.045*110000
		if i >= 20 {
			prompt, computed = 20000.0, 0.17*20000
		}
		out = append(out, SeriesSample{At: t0.Add(time.Duration(i) * 15 * time.Second), Rate: 6, RateKnown: true,
			Prefill: 5, Decode: 10, PromptTokens: prompt, OutputTokens: 1000, HasShape: true,
			PromptRequestRate: 6, PromptComputedRate: 6 * computed})
	}
	return out
}

// A plan or a size that states a prompt and no hit nets it by the hit
// measured nearest that prompt, not by the window's: a 122k-token prompt
// computes 4.5% of itself, as the 110k bucket measured, not the 17% of the
// window's short prompts; an 18.7k-token prompt computes the short
// bucket's 17%. A stated hit governs, and nothing is estimated. On the
// parent the prompt went to the planner with no computed prompt, netted by
// the window's hit: the evening's fit priced a 140k-token morning prompt
// past the knee and the TTFT was refused.
func TestPlan_AStatedPromptWithNoHitIsNettedByTheNearestBucketsHit(t *testing.T) {
	r := &stubResolver{series: twoMixSeries()}
	seen := knobsSeen(r)
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	computedFor := func(path string, mix Mix) map[float64]float64 {
		t.Helper()
		before := len(seen())
		req := PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(6)}}, Mix: &mix}}
		if path == "/v1/plan" {
			p, d := 5, 10
			req.Fleet = &FleetKnob{Prefill: &p, Decode: &d}
		}
		code, body := post(t, h, path, req)
		require.Equal(t, http.StatusOK, code, "%s", body)
		out := map[float64]float64{}
		for _, k := range seen()[before:] {
			if k.PromptTokens > 0 {
				out[k.PromptTokens] = k.PrefillComputedTokens
			}
		}
		require.NotEmpty(t, out, "a fleet was priced at the stated prompt")
		return out
	}
	for _, path := range []string{"/v1/plan", "/v1/size"} {
		t.Run(path, func(t *testing.T) {
			long := computedFor(path, Mix{PromptTokens: 122000, OutputTokens: 1100})
			assert.InDelta(t, 0.045*122000, long[122000], 0.05*0.045*122000, "the 110k bucket's hit, 0.955")
			short := computedFor(path, Mix{PromptTokens: 18693, OutputTokens: 202})
			assert.InDelta(t, 0.17*18693, short[18693], 0.05*0.17*18693, "the 20k bucket's hit, 0.83")
			hit := 0.9
			stated := computedFor(path, Mix{PromptTokens: 122000, OutputTokens: 1100, PrefixHitRate: &hit})
			assert.Zero(t, stated[122000], "a stated hit governs")
		})
	}
}
