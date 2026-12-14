package main

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A TTFT refused past capacity, on a fleet whose knee lies far past the
// load the source measured, reads at least the TTFT the model prices at
// that knee, never the measured trend at its highest load. The fleet is the
// never-queued one (2P/2D) with V_P stated at 500,000 tokens/s and a prompt
// 16 times the observed one: its knee per pod is past the highest load
// measured at that prompt. The model prices 17.6 s at the observed rate; the
// trend, read at its highest load whatever the load asked, reads 7.57 s.
// Before the raise, every rate past the knee read that 7.57 s, under the
// 17.6 s priced at a lower rate.
func TestWhatIf_PastAKneeBeyondTheMeasuredLoadTheBoundIsTheKnees(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(neverQueuedRecording(t))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "never-queued.jsonl.gz"), b, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}
	h := whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3", Estimates: true}).Handler()
	in, _ := apiInputs(t, h, "never-queued.jsonl.gz", "")
	obs := in.Observed
	require.NotNil(t, obs.Rate.Value)
	require.NotNil(t, obs.PromptTokens.Value)
	require.NotNil(t, obs.OutputTokens.Value)
	rate := *obs.Rate.Value
	prompt, output := 16*math.Round(*obs.PromptTokens.Value), math.Round(*obs.OutputTokens.Value)
	slo := map[string]any{"ttft": map[string]any{"statistic": "p90", "target": 3.0}, "tpot": map[string]any{"statistic": "mean", "target": 0.05}}
	plan := func(r float64) whatifapi.Figure {
		t.Helper()
		code, body := apiPost(t, h, "/v1/plan", map[string]any{"inputsId": in.InputsID, "fleet": map[string]any{"prefill": 2, "decode": 2},
			"slo": slo, "headroom": 0.85, "assume": map[string]any{"vp": 5e5},
			"traffic": map[string]any{"classes": map[string]any{"critical": map[string]any{"rate": r}},
				"mix": map[string]any{"promptTokens": prompt, "outputTokens": output}}})
		require.Equal(t, http.StatusOK, code, "%s", body)
		var out whatifapi.PlanResponse
		require.NoError(t, json.Unmarshal(body, &out))
		return out.TTFT.Line.AtRate.Figure
	}

	priced := plan(rate)
	require.NotNil(t, priced.Value, "the model prices the TTFT at the observed rate")
	past := []float64{4, 16, 64}
	bounds := make([]float64, 0, len(past))
	for _, x := range past {
		f := plan(rate * x)
		require.NotNil(t, f.Refused, "x%g: refused past capacity", x)
		require.True(t, whatif.PastCapacity(whatif.Reason(f.Refused.Reason)), "x%g: %s", x, f.Refused.Reason)
		e := f.Estimate
		require.NotNil(t, e, "x%g", x)
		require.NotNil(t, e.Value, "x%g: %s", x, e.Reason)
		t.Logf("x%g: %.4g s %s %s: %s", x, *e.Value, e.Source, e.Bound, e.Reason)
		assert.Equal(t, string(whatif.EstimateBound), e.Source, "x%g", x)
		assert.Equal(t, string(whatif.AtLeast), e.Bound, "x%g", x)
		assert.Contains(t, e.Reason, "the model prices", "x%g: raised to the knee's TTFT, not the trend's bound", x)
		assert.GreaterOrEqual(t, *e.Value, *priced.Value, "x%g: at least %.4g s is under the %.4g s priced at the observed rate", x, *e.Value, *priced.Value)
		if e.Band != nil {
			assert.GreaterOrEqual(t, e.Band.Lo, *e.Value, "x%g: the band reads under the bound", x)
		}
		bounds = append(bounds, *e.Value)
	}
	for _, v := range bounds[1:] {
		assert.InEpsilon(t, bounds[0], v, 1e-4, "the knee's TTFT, whatever the rate past it: the refusal edge is found by bisection, to a millionth of its bracket")
	}
}
