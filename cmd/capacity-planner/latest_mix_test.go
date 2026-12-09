package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The grid and the What-if tab ask POST /v1/plan at the window's latest
// complete bucket's mix ("latest"), the shape the day plan sizes that
// bucket at: the fleet the day plan says the bucket needed then serves the
// bucket's sized rate on the plan too. Before "latest" the grid priced the
// whole window's mean shape at the bucket's rate, and the planner's own
// pick read as missing its target.
func TestServe_LatestMixPricesTheDayPlansBucket(t *testing.T) {
	h, src := servedAPI(t)
	b, err := os.ReadFile(stairBOn)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(src.recordings, "stair.jsonl.gz"), b, 0o644))
	in, _ := apiInputs(t, h, "stair.jsonl.gz", "")
	// The staircase learned no V_P or a for this target: both are assumed, on
	// the day plan and the plan alike.
	assume := map[string]any{"a": 0.05, "vp": 130000}
	slo := map[string]any{"ttft": map[string]any{"statistic": "p90", "target": 1.0}, "tpot": map[string]any{"statistic": "mean", "target": 0.05}}
	code, body := apiPost(t, h, "/v1/dayplan", map[string]any{"inputsId": in.InputsID, "latest": true, "step": "5m", "slo": slo, "headroom": 0.85, "assume": assume})
	require.Equal(t, http.StatusOK, code, "%s", body)
	var day struct {
		Buckets []struct {
			SizedRate *float64                       `json:"sizedRate"`
			Needed    *struct{ Prefill, Decode int } `json:"needed"`
		} `json:"buckets"`
	}
	require.NoError(t, json.Unmarshal(body, &day))
	var rate float64
	var p, d int
	for _, b := range day.Buckets {
		if b.SizedRate != nil && b.Needed != nil && b.Needed.Prefill > 0 {
			rate, p, d = *b.SizedRate, b.Needed.Prefill, b.Needed.Decode
		}
	}
	require.Positive(t, rate, "the latest bucket was sized: %s", body)
	plan := func(mix any) (int, []byte) {
		return apiPost(t, h, "/v1/plan", map[string]any{"inputsId": in.InputsID, "fleet": map[string]any{"prefill": p, "decode": d},
			"traffic": map[string]any{"classes": map[string]any{"critical": map[string]any{"rate": rate}}, "mix": mix},
			"slo":     slo, "headroom": 0.85, "assume": assume})
	}
	code, body = plan("latest")
	require.Equal(t, http.StatusOK, code, "%s", body)
	var out struct {
		Scenario struct {
			Mix any `json:"mix"`
		} `json:"scenario"`
		Limits struct {
			Fleet struct {
				Value *float64 `json:"value"`
			} `json:"fleet"`
		} `json:"limits"`
	}
	require.NoError(t, json.Unmarshal(body, &out))
	assert.Equal(t, "latest", out.Scenario.Mix)
	require.NotNil(t, out.Limits.Fleet.Value, "%s", body)
	assert.GreaterOrEqual(t, *out.Limits.Fleet.Value, rate*(1-1e-6),
		"the day plan sized %d/%d for %.4g r/s at the bucket's mix; the plan at that mix limits it to %.4g r/s", p, d, rate, *out.Limits.Fleet.Value)
	t.Logf("needed %d/%d at %.4g r/s; plan at the latest mix limits it to %.4g r/s", p, d, rate, *out.Limits.Fleet.Value)
	// A day plan prices each bucket at its own: "latest" is refused there.
	code, _ = apiPost(t, h, "/v1/dayplan", map[string]any{"inputsId": in.InputsID, "step": "5m", "slo": slo,
		"traffic": map[string]any{"mix": "latest"}})
	assert.Equal(t, http.StatusBadRequest, code)
	code, _ = plan("newest")
	assert.Equal(t, http.StatusBadRequest, code)
}
