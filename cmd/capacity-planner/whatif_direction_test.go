package main

import (
	"encoding/json"
	"fmt"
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

// whatIfState is one What-if slider state as the panel posts it: the
// fleet, the request rate and the mix.
type whatIfState struct {
	prefill, decode int
	rate            float64
	prompt, output  float64
}

func (s whatIfState) String() string {
	return fmt.Sprintf("%dP/%dD at %.4g r/s, I %.0f, O %.0f", s.prefill, s.decode, s.rate, s.prompt, s.output)
}

// whatIfTTFT is the TTFT a plan answers at its rate, as the panel reads it
// (panelFigValue): the figure's value, else its estimate's. bound is the
// estimate's side where it is a bound; ok is false with neither.
type whatIfTTFT struct {
	value float64
	bound string
	ok    bool
}

// whatIfPlanner serves plans with estimates on, as serve does
// (plannerLatencyEstimates), on the never-queued fleet: V_P only the served
// peak, so the TTFT fallback prices under its knee and refuses
// PastLowerBoundKnee past it, the client's evening fleet in miniature.
// base is the fleet as read, at its observed rate and mix.
func whatIfPlanner(t *testing.T) (price func(whatIfState) whatIfTTFT, base whatIfState) {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile(neverQueuedRecording(t))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "never-queued.jsonl.gz"), b, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}
	h := whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3", Estimates: true}).Handler()
	in, _ := apiInputs(t, h, "never-queued.jsonl.gz", "")
	require.NotNil(t, in.Fleet.Prefill, "the fleet has a prefill role")
	obs := in.Observed
	require.NotNil(t, obs.Rate.Value, "the fleet's rate is read")
	require.NotNil(t, obs.PromptTokens.Value, "the fleet's prompt is read")
	require.NotNil(t, obs.OutputTokens.Value, "the fleet's output is read")
	base = whatIfState{prefill: in.Fleet.Prefill.Replicas, decode: in.Fleet.Decode.Replicas, rate: *obs.Rate.Value,
		prompt: math.Round(*obs.PromptTokens.Value), output: math.Round(*obs.OutputTokens.Value)}
	slo := map[string]any{"ttft": map[string]any{"statistic": "p90", "target": 3.0}, "tpot": map[string]any{"statistic": "mean", "target": 0.05}}
	return func(s whatIfState) whatIfTTFT {
		t.Helper()
		fleet := map[string]any{"prefill": s.prefill, "decode": s.decode}
		code, body := apiPost(t, h, "/v1/plan", map[string]any{"inputsId": in.InputsID, "fleet": fleet, "slo": slo, "headroom": 0.85,
			"traffic": map[string]any{"classes": map[string]any{"critical": map[string]any{"rate": s.rate}},
				"mix": map[string]any{"promptTokens": s.prompt, "outputTokens": s.output}}})
		require.Equal(t, http.StatusOK, code, "%s: %s", s, body)
		var out whatifapi.PlanResponse
		require.NoError(t, json.Unmarshal(body, &out))
		f := out.TTFT.Line.AtRate.Figure
		switch {
		case f.Value != nil:
			return whatIfTTFT{value: *f.Value, ok: true}
		case f.Estimate != nil && f.Estimate.Value != nil:
			return whatIfTTFT{value: *f.Estimate.Value, bound: f.Estimate.Bound, ok: true}
		}
		return whatIfTTFT{}
	}, base
}

// The What-if tab's sliders each move the TTFT the way the physics does:
// more prefill pods never raise it; a higher request rate, a longer
// uncached prompt and more output tokens a second (G = λ·O, by λ or by O)
// never lower it. Past the prefill knee the model refuses the figure
// (PastLowerBoundKnee), and the TTFT read there is a bound from below:
// that bound is never under a figure priced at less load. Before the fix
// it was the measured trend at the highest load measured, one value
// whatever the load asked, under the figures priced short of the knee: on
// the client's evening recording, λ 16.86 to 47.4 r/s "lowered" the TTFT
// from 2.28 to 1.68 s, and so did a longer prompt, more output, and one
// prefill pod in place of three.
//
// No two slider states answer the same TTFT unless what it is read from
// does not change between them: a figure priced at a point moves with
// every input, and a bound read at the knee moves with the shape (the
// prompt and the output), not with the rate or the pods past it.
func TestWhatIf_EverySliderMovesTheTTFTTheWayThePhysicsDoes(t *testing.T) {
	ttft, in := whatIfPlanner(t)
	t.Logf("base %s", in)
	const tol = 1.005
	seen := map[whatIfState]whatIfTTFT{}
	read := func(s whatIfState) whatIfTTFT {
		if v, ok := seen[s]; ok {
			return v
		}
		v := ttft(s)
		seen[s] = v
		return v
	}
	type sweep struct {
		name  string
		move  func(x float64) whatIfState
		xs    []float64
		rises bool
	}
	sweeps := []sweep{
		{"prefill pods", func(x float64) whatIfState { s := in; s.prefill = int(x); return s }, []float64{1, 2, 3, 4, 6, 8}, false},
		{"request rate", func(x float64) whatIfState { s := in; s.rate = in.rate * x; return s }, []float64{0.25, 0.5, 1, 1.5, 2, 3, 5, 8}, true},
		{"uncached prompt", func(x float64) whatIfState { s := in; s.prompt = math.Round(in.prompt * x); return s }, []float64{0.25, 0.5, 1, 1.5, 2, 3, 5}, true},
		{"output tokens a second, by λ (O held)", func(x float64) whatIfState { s := in; s.rate = in.rate * x; return s }, []float64{1, 2, 4, 6, 10}, true},
		{"output tokens a second, by O (λ held)", func(x float64) whatIfState { s := in; s.output = math.Round(in.output * x); return s }, []float64{0.25, 1, 4, 16}, true},
	}
	bounds := 0
	for _, sw := range sweeps {
		var prev whatIfTTFT
		var prevAt whatIfState
		for i, x := range sw.xs {
			s := sw.move(x)
			v := read(s)
			t.Logf("%s x%g: %s -> TTFT %.6g s %s", sw.name, x, s, v.value, v.bound)
			if v.bound != "" {
				bounds++
			}
			if !v.ok {
				t.Errorf("%s: %s answers no TTFT at all", sw.name, s)
				continue
			}
			if i > 0 && prev.ok {
				if sw.rises {
					assert.GreaterOrEqual(t, v.value*tol, prev.value, "%s: %s -> %s lowered the TTFT %.6g -> %.6g s (%q)",
						sw.name, prevAt, s, prev.value, v.value, v.bound)
				} else {
					assert.LessOrEqual(t, v.value, prev.value*tol, "%s: %s -> %s raised the TTFT %.6g -> %.6g s (%q)",
						sw.name, prevAt, s, prev.value, v.value, v.bound)
				}
			}
			prev, prevAt = v, s
		}
	}
	require.Positive(t, bounds, "no slider state reached past the knee: the bound past it was never read")

	// Identical answers: only two bounds at the same shape may be equal.
	states := make([]whatIfState, 0, len(seen))
	for s := range seen {
		states = append(states, s)
	}
	for i, a := range states {
		for _, b := range states[i+1:] {
			va, vb := seen[a], seen[b]
			if !va.ok || !vb.ok || va.value != vb.value {
				continue
			}
			// The TTFT is the prefill pod's: at the same shape and the same
			// load per prefill pod it is one figure, at any pod count. A
			// bound read at the knee is one figure at the same shape.
			sameShape := a.prompt == b.prompt && a.output == b.output
			perPod := math.Abs(a.rate/float64(a.prefill)-b.rate/float64(b.prefill)) <= 1e-9*a.rate
			bothAtKnee := va.bound == string(whatif.AtLeast) && vb.bound == string(whatif.AtLeast)
			if sameShape && (perPod || bothAtKnee) {
				continue
			}
			t.Errorf("%s and %s answer the identical TTFT %.17g s (%q, %q): one of them was not priced for its inputs",
				a, b, va.value, va.bound, vb.bound)
		}
	}
}
