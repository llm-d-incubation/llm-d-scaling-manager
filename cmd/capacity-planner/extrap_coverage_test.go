package main

import (
	"encoding/json"
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// Each extrapolation coverage flag sets its replay switch only where it is
// given, either way; none given leaves every switch as the planner's.
func TestExtrapFlags_SetTheirSwitchesOnlyWhereGiven(t *testing.T) {
	want := map[string][2]string{
		"ttft-computed-hit":          {learnreplay.PackageSLO, slo.SwitchTTFTComputedHit},
		"ttft-fallback-below-floor":  {learnreplay.PackageSLO, slo.SwitchTTFTFallbackBelowFloor},
		"prefill-law-short-gate":     {learnreplay.PackageSaturation, saturation.SwitchPrefillLawShortGate},
		"decode-class-prior-stacked": {learnreplay.PackageSaturation, saturation.SwitchDecodeClassPriorStacked},
		"always-answer":              {learnreplay.PackageSLO, slo.SwitchAlwaysAnswer},
	}
	require.Len(t, extrapSwitches, len(want))
	for _, s := range extrapSwitches {
		w, ok := want[s.flag]
		require.True(t, ok, s.flag)
		assert.Equal(t, w, [2]string{s.pkg, s.name}, s.flag)
		assert.NotContains(t, learnreplay.PlannerSwitches()[s.pkg], s.name, "%s is off in the planner until scored", s.name)
	}

	for name, args := range map[string][]string{"on": {"--ttft-computed-hit", "--prefill-law-short-gate"}, "off": {"--ttft-computed-hit=false"}} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		v := extrapValues{}
		v.register(fs)
		require.NoError(t, fs.Parse(args), name)
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		sw := map[string]map[string]bool{}
		v.apply(sw, set)
		if name == "off" {
			got, ok := sw[learnreplay.PackageSLO][slo.SwitchTTFTComputedHit]
			assert.True(t, ok)
			assert.False(t, got)
			continue
		}
		assert.True(t, sw[learnreplay.PackageSLO][slo.SwitchTTFTComputedHit])
		assert.True(t, sw[learnreplay.PackageSaturation][saturation.SwitchPrefillLawShortGate])
		_, given := sw[learnreplay.PackageSLO][slo.SwitchTTFTFallbackBelowFloor]
		assert.False(t, given, "a flag not given sets nothing")
	}
}

// The fallback's law reaches -o json where it refused, so a refusal the
// fallback did not stand in for says why; a law read in full is left out.
func TestWire_FallbackLawSaysWhyItRefused(t *testing.T) {
	assert.Nil(t, fallbackLawOf(nil))
	assert.Nil(t, fallbackLawOf(&prefill.Law{S0: 0.2, Slope: 1e-4, VP: 9000, Minutes: 40}), "a law read in full")

	w := fallbackLawOf(&prefill.Law{Refused: prefill.TooFewTimedMinutes, Minutes: 12})
	require.NotNil(t, w)
	b, err := json.Marshal(wireTTFT{FallbackLaw: w})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"fallbackLaw":{"refused":"TooFewTimedMinutes","minutes":12}`)

	c := fallbackLawOf(&prefill.Law{S0Clamped: true, Minutes: 40, VP: 9000})
	require.NotNil(t, c)
	assert.True(t, c.S0Clamped)
	assert.Empty(t, c.Refused)
}
