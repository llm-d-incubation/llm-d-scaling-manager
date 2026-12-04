package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// ttftFallbackOff is the replay switches with the TTFT fallback off, for a test
// of the TTFT model's own refusals (testReplaySwitches).
func ttftFallbackOff() map[string]map[string]bool {
	return map[string]map[string]bool{learnreplay.PackageSLO: {slo.SwitchTTFTFallbackBand: false}}
}

// On the never-queued fleet the TTFT model refuses every TTFT (V_P is only
// the served peak); with the fallback on, as the planner runs, every one the
// backtest judges is answered by the fallback, flagged with the refusal it
// stands in for and with its band, or past the fallback's knee refused
// PastLowerBoundKnee with the fallback named: never silently, and never
// Saturated.
func TestNeverQueued_TheFallbackPricesWhatTheModelRefuses(t *testing.T) {
	rec := neverQueuedRecording(t)
	bt, _ := runCmd(t, "backtest", "--recording", rec, "--split", "50%", "-o", "json")
	var resp struct {
		Steps []struct {
			Excluded string `json:"excluded"`
			TTFT     []struct {
				Predicted struct {
					Value    *float64 `json:"value"`
					Flags    []string `json:"flags"`
					Estimate *struct {
						Source       string `json:"source"`
						ModelRefused string `json:"modelRefused"`
						Band         *struct {
							Lo float64  `json:"lo"`
							Hi *float64 `json:"hi"`
						} `json:"band"`
					} `json:"estimate"`
					Refused *struct {
						Reason string `json:"reason"`
						Detail string `json:"detail"`
					} `json:"refused"`
				} `json:"predicted"`
			} `json:"ttft"`
		} `json:"steps"`
	}
	require.NoError(t, json.Unmarshal([]byte(bt), &resp))
	priced := 0
	for _, st := range resp.Steps {
		if st.Excluded != "" {
			continue
		}
		for _, p := range st.TTFT {
			f := p.Predicted
			if f.Value == nil {
				require.NotNil(t, f.Refused)
				assert.Equal(t, string(whatif.PastLowerBoundKnee), f.Refused.Reason)
				assert.Contains(t, f.Refused.Detail, "the TTFT fallback, in place of NoPrefillCapacity")
				continue
			}
			priced++
			assert.True(t, slices.Contains(f.Flags, string(whatif.TTFTFallback)), "%v", f.Flags)
			assert.True(t, slices.Contains(f.Flags, string(whatif.FallbackForNoPrefillCapacity)), "%v", f.Flags)
			require.NotNil(t, f.Estimate)
			assert.Equal(t, string(whatif.EstimateTTFTFallback), f.Estimate.Source)
			assert.Equal(t, string(whatif.NoPrefillCapacity), f.Estimate.ModelRefused)
			require.NotNil(t, f.Estimate.Band)
			require.NotNil(t, f.Estimate.Band.Hi)
			assert.Greater(t, *f.Estimate.Band.Hi, *f.Value)
		}
	}
	require.Positive(t, priced, "the fallback priced nothing")
}

// On the lower-bound fleet, with the fallback on, no step is called
// overloaded on TTFT either: past the fallback's knee nothing is priced.
func TestLowerBoundKnee_TheFallbackCallsNoStepOverloaded(t *testing.T) {
	rec := lowerBoundRecording(t)
	bt, _ := runCmd(t, "backtest", "--recording", rec, "--split", "50%")
	ttft := 0
	for _, line := range strings.Split(bt, "\n") {
		if strings.HasPrefix(line, "TTFT ") {
			ttft++
			assert.NotContains(t, line, "refused Saturated", line)
		}
	}
	require.Positive(t, ttft, "no TTFT line in the backtest:\n%s", bt)
}
