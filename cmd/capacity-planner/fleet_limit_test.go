package main

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// With no TPOT asked, decode's knee is all that bounds decode. A recording
// whose decode line is pinned on the default intercept (ttft-three-pods)
// prices no knee, so decode's limit and the fleet's
// are that refusal, never prefill's rate alone: slo-to-rate refuses both rows
// and exits 3, and /v1/plan refuses limits.decode, limits.fleet (with and
// without headroom), both +1 steps and the operating-point cap, while the
// prefill limit still prices. With no rate given, with a TPOT asked or not,
// the plan starts at headroom times the prefill knee and names it so
// (rateSource), not as an operating point. Before, each fleet figure was the
// prefill limit, read as bounded, and a plan with no rate called headroom
// times the prefill knee its operating point (9.33 r/s on ttft-three-pods)
// and priced the cap there; round 1 of the fix made that plan a 400, which
// the page, asking a TPOT on every load, showed as a failure.
func TestFleetLimitRefusesAnUnpricedDecodeKnee(t *testing.T) {
	pinnedLineNoPrior(t)
	for name, c := range map[string]struct{ recording, reason string }{
		"pinned line": {"ttft-three-pods", "PinnedDefaultB"},
	} {
		path := stair(c.recording)
		t.Run(name+"/slo-to-rate", func(t *testing.T) {
			out, code := runCmd(t, "slo-to-rate", "--recording", path, "--assume-a", "20ms", "--ttft", "2s@p90", "-o", "json")
			w := decodeOutput(t, out)
			fleet := role(t, w, "fleet").Results.Rate
			require.NotNil(t, fleet.Refused, "the fleet limit is prefill's alone: %+v", fleet.Answer)
			assert.Equal(t, c.reason, fleet.Refused.Reason)
			decode := role(t, w, roleDecode).Results.Rate
			require.NotNil(t, decode.Refused)
			assert.Equal(t, c.reason, decode.Refused.Reason)
			assert.NotNil(t, role(t, w, rolePrefill).Results.Rate.Answer, "the prefill limit still prices")
			assert.Equal(t, 3, code)
			text, _ := runCmd(t, "slo-to-rate", "--recording", path, "--assume-a", "20ms", "--ttft", "2s@p90")
			assert.Contains(t, text, "fleet    refused: "+c.reason)
		})
		t.Run(name+"/plan", func(t *testing.T) {
			h := servedOne(t, path)
			in, _ := apiInputs(t, h, "run.jsonl.gz", "")
			req := whatifapi.PlanRequest{InputsID: in.InputsID, Assume: &whatifapi.Assume{A: fp(0.02)},
				SLO: &whatifapi.SLORequest{TTFT: &whatifapi.Objective{Statistic: "p90", Target: fp(2)},
					TPOT: &whatifapi.Objective{Statistic: "none"}}}
			// No rate given, with or without a TPOT asked (the page always
			// asks one): a plan, started at headroom times the prefill knee
			// and named so, with the cap and the fleet still refused and
			// prefill's curve, limit and TTFT kept.
			for _, tpot := range []*whatifapi.Objective{{Statistic: "none"}, {Statistic: "mean", Target: fp(0.05)}, {Statistic: "p90", Target: fp(0.05)}} {
				first := req
				first.SLO = &whatifapi.SLORequest{TTFT: req.SLO.TTFT, TPOT: tpot}
				start, _ := apiPlan(t, h, first)
				pk := start.TTFT.Markers.PrefillKnee
				require.NotNil(t, pk.Value, "the prefill knee prices")
				assert.Equal(t, whatifapi.RateSourcePrefillKnee, start.Limits.Chosen.RateSource, tpot.Statistic)
				assert.InDelta(t, start.Scenario.Headroom**pk.Value, start.Limits.Chosen.Rate, 1e-9, tpot.Statistic)
				if oc := start.TTFT.Markers.OperatingCap; assert.NotNil(t, oc) {
					assert.Nil(t, oc.Value, "TPOT %s: a cap off prefill's knee alone", tpot.Statistic)
					if assert.NotNil(t, oc.Refused) {
						assert.Equal(t, c.reason, oc.Refused.Reason)
					}
				}
				assert.Nil(t, start.Limits.Fleet.Value, "TPOT %s: the fleet limit off prefill alone", tpot.Statistic)
				if assert.NotNil(t, start.Limits.Fleet.Refused) {
					assert.Equal(t, c.reason, start.Limits.Fleet.Refused.Reason)
				}
				assert.NotNil(t, start.Limits.Prefill.Value, "the prefill limit stays")
				assert.NotEmpty(t, start.TTFT.Line.Curve, "the prefill curve stays")
				assert.NotNil(t, start.TTFT.Line.AtRate.Figure.Value, "the TTFT at the starting rate stays")
			}

			req.Traffic = &whatifapi.Traffic{Classes: &whatifapi.Classes{Critical: &whatifapi.ClassRate{Rate: fp(3)}}}
			plan, _ := apiPlan(t, h, req)
			assert.Equal(t, 3.0, plan.Limits.Chosen.Rate)
			assert.Equal(t, "request", plan.Limits.Chosen.RateSource)
			oc := plan.TTFT.Markers.OperatingCap
			require.NotNil(t, oc)
			assert.Nil(t, oc.Value, "the cap priced off prefill's knee alone")
			if assert.NotNil(t, oc.Refused, "the cap") {
				assert.Equal(t, c.reason, oc.Refused.Reason)
			}
			assert.NotNil(t, plan.TTFT.Markers.PrefillKnee.Value, "the prefill knee still prices")
			l := plan.Limits
			for what, f := range map[string]whatifapi.Figure{"fleet": l.Fleet.Figure, "without headroom": l.Fleet.WithoutHeadroom,
				"+1 prefill": plan.Marginal.PrefillPlusOne.Limit, "+1 decode": plan.Marginal.DecodePlusOne.Limit} {
				if f.Value != nil {
					t.Errorf("%s: %.4g r/s, prefill's limit alone", what, *f.Value)
					continue
				}
				if assert.NotNil(t, f.Refused, what) {
					assert.Equal(t, c.reason, f.Refused.Reason, what)
				}
			}
			require.NotNil(t, l.Decode, "decode's limit is the knee's refusal")
			require.NotNil(t, l.Decode.Refused)
			assert.Equal(t, c.reason, l.Decode.Refused.Reason)
			assert.NotNil(t, l.Prefill.Value, "the prefill limit still prices: %+v", l.Prefill)
			assert.Equal(t, []string{roleDecode}, l.Fleet.Binding)
			assert.Nil(t, l.Chosen.Headroom.Value, "no headroom under a refused limit")
		})
	}
}

// The same question on a recording whose decode line prices: no decode row
// and no decode limit, and the fleet's limit is answered.
func TestFleetLimitWithAPricedDecodeKnee(t *testing.T) {
	out, code := runCmd(t, workedTTFT("slo-to-rate", "--ttft", "1s@p90", "-o", "json")...)
	require.Equal(t, 0, code, out)
	w := decodeOutput(t, out)
	for _, r := range w.Roles {
		assert.NotEqual(t, roleDecode, r.Role, "no TPOT asked and the knee priced: no decode row")
	}
	assert.NotNil(t, role(t, w, "fleet").Results.Rate.Answer)
}

// servedOne is the API on a directory holding one recording, as run.jsonl.gz.
func servedOne(t *testing.T, recording string) http.Handler {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile(recording)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "run.jsonl.gz"), b, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}
	return whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3"}).Handler()
}

// A cold start on the class prior (ttft-saturated: no decode line learned,
// the floor read below the band) asked no TPOT, with prefill made cheap
// (V_P assumed at 1e9 tokens/s on 400 pods): the fleet's limit is held at
// headroom times the safe (lower) edge of decode's knee band (bandedKnee),
// named the operating-point cap and flagged DecodeClassPrior, at every decode count,
// with headroom and without. Its TTFT prices decode's part on the decode
// engine's measured TTFT (DecodeEngineMeasured), so the TTFT's knee holds
// only prefill's; before, nothing held the fleet under decode's knee.
func TestFleetLimitHoldsANoTPOTFleetUnderTheDecodeKnee(t *testing.T) {
	pricer := saturatedPricer(t)
	const headroom = 0.85
	for _, d := range []int{1, 2, 4} {
		fl, err := pricer.Fleet(whatifapi.Knobs{Headroom: headroom, Prefill: 400, Decode: d,
			Assume: whatifapi.Assume{A: fp(0.02), VP: fp(1e9)}})
		require.NoError(t, err)
		k, ok := fl.DecodeKnee().(whatif.Answer)
		require.True(t, ok, "decode %d: the knee prices on the prior", d)
		require.True(t, k.HasFlag(whatif.DecodeClassPrior), "decode %d", d)
		// The prior's line is not bootstrapped (onLine), so its knee carries
		// no resample band: the safe edge is the point.
		safe := kneeSafeEdge(t, k)
		_, pre, plain := fl.PlainLimits(10, 0, headroom)
		ls := fl.Limits(10, 0, headroom)
		for name, c := range map[string]struct {
			r whatif.Result
			h float64
		}{"plain": {plain, headroom}, "limits": {ls.Fleet, headroom}, "without headroom": {ls.WithoutHeadroom, 1}} {
			a, ok := c.r.(whatif.Answer)
			require.True(t, ok, "decode %d %s: %+v", d, name, c.r)
			assert.InDelta(t, c.h*safe, a.Value, 1e-9*safe, "decode %d %s: the fleet at headroom times the knee's safe edge", d, name)
			assert.Contains(t, a.Basis.BoundBy, whatif.BoundOperatingPoint, "decode %d %s", d, name)
			assert.True(t, a.HasFlag(whatif.DecodeClassPrior), "decode %d %s: the prior bounds it", d, name)
			assert.True(t, a.HasFlag(whatif.DecodeEngineMeasured), "decode %d %s", d, name)
			// Held at the point, the prior's calibrated band rides along
			// so the fleet's figure shows the knee's uncertainty.
			assert.Equal(t, k.Basis.DecodeBand, a.Basis.DecodeBand, "decode %d %s: the prior's band", d, name)
		}
		require.NotNil(t, k.Basis.DecodeBand, "decode %d: the prior's knee carries its class band", d)
		if p, ok := pre.(whatif.Answer); assert.True(t, ok) {
			assert.Greater(t, p.Value, headroom*k.Value, "decode %d: prefill alone would carry more", d)
		}
	}
}

// A fleet asked no TPOT is held under the knee of the decode it is priced
// on: scaled to a TPOT anchor over 1 (Knobs.TPOTScale), which lowers the
// knee, and held to a served rate (Knobs.DecodeServed), which lifts it.
// The fleet's limit is headroom times the safe edge of that decode's knee,
// the one DecodeKnee reports, never the knee of the decode as read: that
// one is higher, and the fleet would be asked too few pods.
func TestFleetLimitHoldsAScaledFleetUnderItsOwnKnee(t *testing.T) {
	pricer := saturatedPricer(t)
	const headroom, scale = 0.85, 2.0
	knobs := func(d int) whatifapi.Knobs {
		return whatifapi.Knobs{Headroom: headroom, Prefill: 400, Decode: d, Assume: whatifapi.Assume{A: fp(0.02), VP: fp(1e9)}}
	}
	knee := func(t *testing.T, k whatifapi.Knobs) whatif.Answer {
		t.Helper()
		fl, err := pricer.Fleet(k)
		require.NoError(t, err)
		a, ok := fl.DecodeKnee().(whatif.Answer)
		require.True(t, ok, "%+v", fl.DecodeKnee())
		return a
	}
	for _, d := range []int{1, 3} {
		read := knee(t, knobs(d))
		k := knobs(d)
		k.TPOTScale = scale
		scaled := knee(t, k)
		require.Less(t, scaled.Value, read.Value, "decode %d: a scale over 1 lowers the knee", d)
		for name, served := range map[string]float64{"no served rate": 0, "a served rate": (scaled.Value + read.Value) / 2} {
			t.Run(fmt.Sprintf("decode %d %s", d, name), func(t *testing.T) {
				k := k
				if served > 0 {
					k.DecodeServed = whatif.ServedRate{Replicas: d, Rate: served}
				}
				fl, err := pricer.Fleet(k)
				require.NoError(t, err)
				own, ok := fl.DecodeKnee().(whatif.Answer)
				require.True(t, ok)
				if served > 0 {
					assert.InDelta(t, served, own.Value, 1e-9*served, "the served rate lifts the knee")
				}
				require.Less(t, own.Value, read.Value, "the knee priced is under the knee as read")
				safe := kneeSafeEdge(t, own)
				_, _, plain := fl.PlainLimits(10, 0, headroom)
				ls := fl.Limits(10, 0, headroom)
				for name, c := range map[string]struct {
					r whatif.Result
					h float64
				}{"plain": {plain, headroom}, "limits": {ls.Fleet, headroom}, "without headroom": {ls.WithoutHeadroom, 1}} {
					a, ok := c.r.(whatif.Answer)
					require.True(t, ok, "%s: %+v", name, c.r)
					assert.LessOrEqual(t, a.Value, c.h*own.Value*(1+1e-9), "%s: under headroom times the knee priced", name)
					assert.InDelta(t, c.h*safe, a.Value, 1e-9*safe, "%s: headroom times its safe edge", name)
				}
			})
		}
	}
}

// saturatedPricer is the API's pricer on ttft-saturated, a cold start on
// the class prior: no decode line learned, the floor read below the band.
func saturatedPricer(t *testing.T) whatifapi.Pricer {
	t.Helper()
	return recordingPricer(t, "ttft-saturated")
}

// kneeSafeEdge is the rate holdFor holds a fleet with no TPOT asked at,
// read off the knee by hand, not through whatif.KneeEdge: the point with no
// band, else k.Band.Lo, never above the point. A band whose lower edge is
// 0, NaN or infinite has no safe edge (the fleet is then held as under a
// refused knee), and fails the test: read as the point, it would agree with
// a hold that under-asks.
func kneeSafeEdge(t *testing.T, k whatif.Answer) float64 {
	t.Helper()
	require.False(t, math.IsNaN(k.Value) || math.IsInf(k.Value, 0) || k.Value <= 0, "the knee %g is no rate", k.Value)
	if k.Band == nil {
		return k.Value
	}
	lo := k.Band.Lo
	require.False(t, math.IsNaN(lo) || math.IsInf(lo, 0) || lo <= 0, "the knee's band %+v has no safe edge", *k.Band)
	return math.Min(lo, k.Value)
}

// A recording that learned no decode line (ttft-saturated), whose window
// read decode's floor below the band, prices decode's knee on its class
// prior through that floor (DecodeClassPrior), where it once refused
// NoLine: slo-to-rate answers the fleet, flagged, never above prefill's
// limit, with no decode row (no TPOT asked and the knee priced), and exits
// 0; /v1/plan prices the fleet's limit and starts there, under its cap.
// The fleet's TTFT prices decode's part on the decode engine's measured
// TTFT (DecodeEngineMeasured), not on the prior's line: a measurement
// wins over the prior where one was read.
func TestFleetLimitPricesAMissingDecodeLineOnTheClassPrior(t *testing.T) {
	pinnedLineOff(t)
	path := stair("ttft-saturated")
	out, code := runCmd(t, "slo-to-rate", "--recording", path, "--assume-a", "20ms", "--ttft", "2s@p90", "-o", "json")
	assert.Equal(t, 0, code, out)
	w := decodeOutput(t, out)
	fleet, pre := role(t, w, "fleet").Results.Rate, role(t, w, rolePrefill).Results.Rate
	require.NotNil(t, fleet.Answer, "the fleet is answered: %+v", fleet.Refused)
	require.NotNil(t, pre.Answer)
	assert.False(t, slices.ContainsFunc(w.Roles, func(r wireRole) bool { return r.Role == roleDecode }), "a decode row is a refusal of its knee")
	assert.Contains(t, fleet.Answer.Flags, string(whatif.DecodeEngineMeasured))
	assert.LessOrEqual(t, fleet.Answer.Value, pre.Answer.Value, "the fleet's limit is never above prefill's")

	h := servedOne(t, path)
	in, _ := apiInputs(t, h, "run.jsonl.gz", "")
	plan, _ := apiPlan(t, h, whatifapi.PlanRequest{InputsID: in.InputsID, Assume: &whatifapi.Assume{A: fp(0.02)},
		SLO: &whatifapi.SLORequest{TTFT: &whatifapi.Objective{Statistic: "p90", Target: fp(2)}, TPOT: &whatifapi.Objective{Statistic: "none"}}})
	// The fleet's limit (its TTFT end to end) is under the cap: the plan
	// starts there, never over it.
	require.NotNil(t, plan.Limits.Fleet.Value, "the fleet limit: %+v", plan.Limits.Fleet.Refused)
	require.NotNil(t, plan.TTFT.Markers.OperatingCap.Value, "the cap: %+v", plan.TTFT.Markers.OperatingCap.Refused)
	require.Less(t, *plan.Limits.Fleet.Value, *plan.TTFT.Markers.OperatingCap.Value)
	assert.Equal(t, whatifapi.RateSourceFleetLimit, plan.Limits.Chosen.RateSource)
	assert.Equal(t, *plan.Limits.Fleet.Value, plan.Limits.Chosen.Rate)
	assert.Nil(t, plan.Limits.Decode, "no TPOT asked and the decode knee priced: no decode limit, as no decode row")
	assert.Contains(t, plan.Limits.Fleet.Flags, string(whatif.DecodeEngineMeasured))
	assert.NotNil(t, plan.Limits.Prefill.Value)
}

// The planner's fleet limit and the plan's operating-point cap read
// decode's knee by one rule and agree on every knee: fed the same knee, the
// same served rate and the same always-answer switch, the fleet limit
// where the cap binds (no TPOT asked, the TTFT's end-to-end rate far
// above) is the cap's value with the same AnsweredRefusal flag, or both are
// refused for the same reason, the limit as the plan writes it
// (whatifapi.FleetLimitFigure). Prefill's knee 20 r/s, headroom 0.85,
// decode's served rate 15 r/s where one is served.
func TestFleetLimitAndPlanCapAgreeOnEveryKnee(t *testing.T) {
	const headroom, prefill, served = 0.85, 20.0, 15.0
	q := ttftQuestion{q: 0.95}
	ttft := whatif.Answer{Value: 1000, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{KneeRate: prefill}}}
	pinned := whatif.Unanswerable{Reason: whatif.PinnedDefaultB, Flags: []whatif.Flag{whatif.BelowFittedBand}}
	knees := map[string]whatif.Result{
		"known, binding":     whatif.Answer{Value: 12, Band: &whatif.Interval{Lo: 8, Hi: 14}, Flags: []whatif.Flag{whatif.DecodeClassPrior}},
		"known, not binding": whatif.Answer{Value: 40, Flags: []whatif.Flag{whatif.DecodeClassPrior}},
		"refused":            pinned,
		"answered refusal": whatif.Answer{Value: 0, Band: &whatif.Interval{},
			Flags: []whatif.Flag{"BelowFittedBand", "AnsweredRefusal", "RefusedPinnedDefaultB", "NothingKnown"}},
		"band from 0":      whatif.Answer{Value: 12, Band: &whatif.Interval{Lo: 0, Hi: 14}},
		"band from NaN":    whatif.Answer{Value: 12, Band: &whatif.Interval{Lo: math.NaN(), Hi: 14}},
		"band from +Inf":   whatif.Answer{Value: 12, Band: &whatif.Interval{Lo: math.Inf(1), Hi: math.Inf(1)}},
		"point NaN":        whatif.Answer{Value: math.NaN(), Band: &whatif.Interval{Lo: 8, Hi: 14}},
		"point 0":          whatif.Answer{Value: 0},
		"a refusal stands": whatif.Unanswerable{Reason: whatif.InvalidInput},
		"no knee":          nil,
	}
	for name, knee := range knees {
		for _, sv := range []float64{0, served, 100} {
			for _, always := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, served %g, always answer %t", name, sv, always), func(t *testing.T) {
					reading := whatif.KneeEdge(knee, sv, always)
					fleet := fleetRate(q, headroom, nil, kneeHold(knee, sv, always), ttft)
					limit := whatifapi.FleetLimitFigure(fleet)
					capFig := whatifapi.OperatingCap(whatif.Answer{Value: prefill}, true, reading, headroom)
					if capFig.Refused != nil {
						require.NotNil(t, limit.Refused, "the cap is refused %s, the fleet limit is %v", capFig.Refused.Reason, limit.Value)
						assert.Equal(t, capFig.Refused.Reason, limit.Refused.Reason)
						assert.Nil(t, limit.Value)
						return
					}
					require.NotNil(t, capFig.Value)
					require.NotNil(t, limit.Value, "the cap is %g, the fleet limit refused %+v", *capFig.Value, limit.Refused)
					assert.InDelta(t, *capFig.Value, *limit.Value, 1e-12)
					assert.Equal(t, slices.Contains(limit.Flags, string(whatif.AnsweredRefusal)), slices.Contains(capFig.Flags, string(whatif.AnsweredRefusal)),
						"AnsweredRefusal: fleet %v, cap %v", limit.Flags, capFig.Flags)
					assert.Equal(t, slices.Contains(limit.Flags, string(whatif.DecodeClassPrior)), slices.Contains(capFig.Flags, string(whatif.DecodeClassPrior)),
						"DecodeClassPrior: fleet %v, cap %v", limit.Flags, capFig.Flags)
				})
			}
		}
	}
}

// A fleet bound at no rate leaves the fleet's limit unknown: fleetRate
// refuses it NoCapacity, never carrying a NaN through min as the limit,
// and the plan never writes a limit at no finite rate as a figure
// (whatifapi.FleetLimitFigure). A TTFT knee rate of NaN gave a fleet limit
// of NaN, which the plan wrote as its value.
func TestFleetRateRefusesABoundAtNoRate(t *testing.T) {
	q := ttftQuestion{q: 0.95}
	ttft := func(v, knee float64) whatif.Answer {
		return whatif.Answer{Value: v, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{KneeRate: knee}}}
	}
	nan, inf := math.NaN(), math.Inf(1)
	for name, c := range map[string]struct {
		ttft   whatif.Answer
		decode whatif.Result
		hold   decodeHold
	}{
		"TTFT knee NaN":                     {ttft(9.5, nan), nil, decodeHold{}},
		"TTFT knee NaN, decode's knee held": {ttft(9.5, nan), nil, kneeHold(whatif.Answer{Value: 12}, 0, false)},
		"TTFT NaN end to end":               {ttft(nan, 10), nil, decodeHold{}},
		"decode NaN":                        {ttft(9.5, 10), whatif.Answer{Value: nan}, decodeHold{}},
		"every bound infinite":              {ttft(inf, inf), nil, decodeHold{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := fleetRate(q, 0.85, c.decode, c.hold, c.ttft)
			u, ok := r.(whatif.Unanswerable)
			require.True(t, ok, "%+v", r)
			assert.Equal(t, whatif.NoCapacity, u.Reason)
			f := whatifapi.FleetLimitFigure(r)
			assert.Nil(t, f.Value)
			if assert.NotNil(t, f.Refused) {
				assert.Equal(t, string(whatif.NoCapacity), f.Refused.Reason)
			}
		})
	}
	for _, v := range []float64{nan, inf, math.Inf(-1)} {
		f := whatifapi.FleetLimitFigure(whatif.Answer{Value: v})
		assert.Nil(t, f.Value, "%g written as a figure", v)
		if assert.NotNil(t, f.Refused, "%g", v) {
			assert.Equal(t, string(whatif.NoCapacity), f.Refused.Reason)
		}
	}
}
