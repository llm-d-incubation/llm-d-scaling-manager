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
// the plan starts at headroom times the TTFT's own knee on the prefill side
// (the prefill knee where that carries none) and names it so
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
			pricer := recordingPricer(t, c.recording)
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
				// The TTFT's own knee, which the planner's fleet limit reads, under
				// the prefill knee here: decode's part of the TTFT binds first.
				fl, err := pricer.Fleet(whatifapi.Knobs{Prefill: start.Scenario.Fleet.Prefill, Decode: start.Scenario.Fleet.Decode,
					Headroom: start.Scenario.Headroom, TTFTPercentile: 0.9, Assume: whatifapi.Assume{A: fp(0.02)}})
				require.NoError(t, err)
				tk, ok := whatifapi.TTFTKnee(fl.Limits(2, 0, start.Scenario.Headroom).Prefill).(whatif.Answer)
				require.True(t, ok, "the TTFT's knee prices")
				require.Less(t, tk.Value, *pk.Value, "decode's part of the TTFT binds first")
				assert.InDelta(t, start.Scenario.Headroom*tk.Value, start.Limits.Chosen.Rate, 1e-9, tpot.Statistic)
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

// agreeKnees are decode's knees the agreement table feeds both sides.
func agreeKnees() map[string]whatif.Result {
	pinned := whatif.Unanswerable{Reason: whatif.PinnedDefaultB, Flags: []whatif.Flag{whatif.BelowFittedBand}}
	return map[string]whatif.Result{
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
}

// agreeSide is a prefill side of the agreement table: the TTFT answer the
// fleet limit reads its knee rate off (fleetRate) and the cap reads it from
// (whatifapi.CapInput.TTFT, through withTTFTKnee), its end to end far
// above; and the prefill knee (whatifapi.CapInput.Prefill).
type agreeSide struct {
	ttft    whatif.Answer
	prefill whatif.Result
}

// agreeTTFT is a TTFT answer at 1000 r/s end to end, its knee at knee.
func agreeTTFT(knee float64, flags ...whatif.Flag) whatif.Answer {
	return whatif.Answer{Value: 1000, Flags: flags, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{KneeRate: knee}}}
}

// zeroPrefill is a prefill knee always answer answered at 0 in place of a
// refusal, its flags written out.
var zeroPrefill = []whatif.Flag{"UnvalidatedTTFT", "AnsweredRefusal", "RefusedNoPrefillCapacity", "NothingKnown"}

// agreeSides are the prefill sides: a knee at 20 r/s, the TTFT's knee at
// the same rate, at 25 or at 15; a knee answered at 0, at NaN, and at 0
// for no refusal, the TTFT's knee with it; and the TTFT's knee at 0 and at
// NaN beside a prefill knee at 20, which both sides read in its place
// (whatifapi.HeldPrefillKnee).
func agreeSides() map[string]agreeSide {
	return map[string]agreeSide{
		"TTFT knee 0, prefill 20":   {agreeTTFT(0), whatif.Answer{Value: 20}},
		"TTFT knee NaN, prefill 20": {agreeTTFT(math.NaN()), whatif.Answer{Value: 20}},
		"prefill 20":                {agreeTTFT(20), whatif.Answer{Value: 20}},
		"prefill 20, TTFT knee 25":  {agreeTTFT(25), whatif.Answer{Value: 20}},
		"prefill 20, TTFT knee 15":  {agreeTTFT(15), whatif.Answer{Value: 20}},
		"prefill answered at 0":     {agreeTTFT(0, zeroPrefill...), whatif.Answer{Value: 0, Flags: zeroPrefill}},
		"prefill NaN":               {agreeTTFT(math.NaN()), whatif.Answer{Value: math.NaN()}},
		"prefill at 0":              {agreeTTFT(0), whatif.Answer{Value: 0}},
	}
}

// tpotAtZero is decode's TPOT rate always answer answered at 0 in place of
// TargetBelowFloor, its flags written out.
var tpotAtZero = whatif.Answer{Value: 0, Band: &whatif.Interval{}, Flags: []whatif.Flag{"AnsweredRefusal", "RefusedTargetBelowFloor", "SLOBelowFloor"}}

// agreeTPOTs are decode's own rates the fleet limit is fed: none asked, a
// TPOT rate under every cap here (5 r/s), one above them (100), one
// answered at 0 (always answer on only) and one refused (off only).
func agreeTPOTs() map[string]whatif.Result {
	return map[string]whatif.Result{
		"no TPOT":            nil,
		"TPOT 5 r/s":         whatif.Answer{Value: 5, Basis: whatif.Basis{BoundBy: []whatif.Bound{whatif.BoundTPOT}}},
		"TPOT 100 r/s":       whatif.Answer{Value: 100, Basis: whatif.Basis{BoundBy: []whatif.Bound{whatif.BoundTPOT}}},
		"TPOT answered at 0": tpotAtZero,
		"TPOT refused":       whatif.Unanswerable{Reason: whatif.TargetBelowFloor},
	}
}

// agreeAt is the fleet limit as the plan writes it (FleetLimitFigure) and
// the plan's cap, fed one knee, served rate, switch, prefill side and
// decode rate, at headroom 0.85.
func agreeAt(knee whatif.Result, served float64, always bool, p agreeSide, tpot whatif.Result) (limit, capFig whatifapi.Figure) {
	const headroom = 0.85
	limit = whatifapi.FleetLimitFigure(fleetRate(ttftQuestion{q: 0.95}, headroom, agreeDecode(knee, tpot), kneeHold(knee, served, always), p.ttft, p.prefill))
	capFig = whatifapi.OperatingCap(whatifapi.CapInput{Prefill: p.prefill, TTFT: p.ttft, PrefillRole: true, DecodeKnee: knee,
		Decode: whatif.KneeEdge(knee, served, always), TPOTAsked: tpot != nil}, headroom)
	return limit, capFig
}

// agreeDecode is decode's rate as the planner feeds it to the fleet limit:
// the TPOT's where one is asked; with none, what kneeRefusal reads off the
// knee (kneeRefusalOf): its refusal where it is refused, else nil.
func agreeDecode(knee, tpot whatif.Result) whatif.Result {
	if tpot != nil {
		return tpot
	}
	if u, ok := kneeRefusalOf(knee); ok {
		return u
	}
	return nil
}

// The planner's fleet limit and the plan's operating-point cap read
// decode's knee by one rule, and refuse in one order: decode's knee first
// (refused, or held as refused at 0 with nothing served), then the prefill
// knee. Fed the same knee, served rate (0, 15, 100 r/s) and always-answer
// switch, a prefill side and decode's own rate (agreeSides, agreeTPOTs; with
// no TPOT, the knee's refusal where it is refused, as the planner feeds it:
// agreeDecode), at headroom 0.85:
//   - where the cap is refused, the fleet limit as the plan writes it
//     (whatifapi.FleetLimitFigure) is refused for the same reason. The one
//     exception is a TPOT refused outright (always answer off) with decode's
//     knee holding: the cap reads no TPOT, and the fleet's refusal is the
//     TPOT's. With no TPOT asked and decode's knee refused, both are the
//     knee's refusal, a rate served or not.
//   - where the cap is answered, a TPOT answered at 0 or refused refuses
//     the fleet for its own reason; else the fleet limit is answered with
//     the cap's AnsweredRefusal and DecodeClassPrior flags, and its value
//     is the cap's, or the TPOT rate where that is lower (the TTFT's end to
//     end is far above): both read the TTFT's own knee rate on the prefill
//     side (whatifapi.TTFTKnee), which carries decode's part of the TTFT,
//     held to the prefill knee and read as it where the TTFT's is at no
//     rate (whatifapi.HeldPrefillKnee).
func TestFleetLimitAndPlanCapAgreeOnEveryKnee(t *testing.T) {
	for pn, p := range agreeSides() {
		for tn, tpot := range agreeTPOTs() {
			t.Run(pn+", "+tn, func(t *testing.T) {
				_, tpotRefused := tpot.(whatif.Unanswerable)
				tpotAtNothing := tn == "TPOT answered at 0"
				for kn, knee := range agreeKnees() {
					for _, sv := range []float64{0, 15, 100} {
						for _, always := range []bool{false, true} {
							if (tpotRefused && always) || (tpotAtNothing && !always) {
								continue
							}
							name := fmt.Sprintf("%s, served %g, always answer %t", kn, sv, always)
							reading := whatif.KneeEdge(knee, sv, always)
							decodeHolds := reading.How != whatif.KneeRefused && reading.Edge > 0
							limit, capFig := agreeAt(knee, sv, always, p, tpot)
							if capFig.Refused != nil {
								if !assert.NotNil(t, limit.Refused, "%s: the cap is refused %s, the fleet limit is %v", name, capFig.Refused.Reason, limit.Value) {
									continue
								}
								assert.Nil(t, limit.Value, name)
								want := capFig.Refused.Reason
								if tpotRefused && decodeHolds {
									want = string(whatif.TargetBelowFloor)
								}
								assert.Equal(t, want, limit.Refused.Reason, name)
								continue
							}
							if !assert.NotNil(t, capFig.Value, name) {
								continue
							}
							if tpotRefused || tpotAtNothing {
								if assert.NotNil(t, limit.Refused, "%s: the cap is %g", name, *capFig.Value) {
									assert.Equal(t, string(whatif.TargetBelowFloor), limit.Refused.Reason, name)
								}
								continue
							}
							if !assert.NotNil(t, limit.Value, "%s: the cap is %g, the fleet limit refused %+v", name, *capFig.Value, limit.Refused) {
								continue
							}
							want := *capFig.Value
							if a, ok := tpot.(whatif.Answer); ok {
								want = min(want, a.Value)
							}
							assert.InDelta(t, want, *limit.Value, 1e-12, name)
							assert.Equal(t, slices.Contains(limit.Flags, string(whatif.AnsweredRefusal)), slices.Contains(capFig.Flags, string(whatif.AnsweredRefusal)),
								"%s: AnsweredRefusal: fleet %v, cap %v", name, limit.Flags, capFig.Flags)
							assert.Equal(t, slices.Contains(limit.Flags, string(whatif.DecodeClassPrior)), slices.Contains(capFig.Flags, string(whatif.DecodeClassPrior)),
								"%s: DecodeClassPrior: fleet %v, cap %v", name, limit.Flags, capFig.Flags)
						}
					}
				}
			})
		}
	}
}

// A few rows of the agreement table, worked by hand at headroom 0.85 and
// the factor 1.57 a refused knee is held at (served over its square).
func TestFleetLimitAndPlanCapByHand(t *testing.T) {
	knees, sides, tpots := agreeKnees(), agreeSides(), agreeTPOTs()
	value := func(t *testing.T, f whatifapi.Figure) float64 {
		t.Helper()
		require.NotNil(t, f.Value, "refused %+v", f.Refused)
		return *f.Value
	}
	reason := func(t *testing.T, f whatifapi.Figure) string {
		t.Helper()
		require.Nil(t, f.Value)
		require.NotNil(t, f.Refused)
		return f.Refused.Reason
	}
	for _, c := range []struct {
		name, knee string
		served     float64
		always     bool
		side, tpot string
		// capV and limitV are the values; a refusal's reason where they
		// are refused.
		capV, limitV     float64
		capWhy, limitWhy string
	}{
		// The band's safe edge, 8 r/s, sets both: 0.85 x 8.
		{name: "safe edge", knee: "known, binding", side: "prefill 20", tpot: "no TPOT", capV: 6.8, limitV: 6.8},
		// The prefill knee sets both: 0.85 x 20.
		{name: "prefill knee", knee: "known, not binding", side: "prefill 20", tpot: "no TPOT", capV: 17, limitV: 17},
		// A TPOT rate of 5 r/s under the cap's 6.8 sets the limit.
		{name: "TPOT under the cap", knee: "known, binding", side: "prefill 20", tpot: "TPOT 5 r/s", capV: 6.8, limitV: 5},
		// A refused knee held at the rate served, with a TPOT asked:
		// 0.85 x 15 / 1.57^2, under the TPOT's 100 r/s.
		{name: "held at the rate served", knee: "refused", served: 15, side: "prefill 20", tpot: "TPOT 100 r/s", capV: 5.17262, limitV: 5.17262},
		// With no TPOT asked, decode's knee alone bounds decode: refused,
		// it is the fleet's refusal before its hold (kneeRefusal), always
		// answer off, a rate served or not. The cap refuses it too.
		{name: "refused, no TPOT, a rate served", knee: "refused", served: 15, side: "prefill 20", tpot: "no TPOT",
			capWhy: string(whatif.PinnedDefaultB), limitWhy: string(whatif.PinnedDefaultB)},
		// The TTFT's own knee (25 r/s) above the prefill knee (20), as on a
		// rate fallback or an always-answer at-least rate: both are held to
		// the prefill knee (whatifapi.HeldPrefillKnee), 0.85 x 20. They
		// read the TTFT's 21.25, past the prefill knee.
		{name: "TTFT knee above the prefill knee", knee: "known, not binding", side: "prefill 20, TTFT knee 25", tpot: "no TPOT", capV: 17, limitV: 17},
		// The TTFT's own knee (15 r/s) under the prefill knee (20), as a
		// priced TTFT reads it: both read the TTFT's, which carries
		// decode's part of the TTFT, 0.85 x 15.
		{name: "TTFT knee under the prefill knee", knee: "known, not binding", side: "prefill 20, TTFT knee 15", tpot: "no TPOT", capV: 12.75, limitV: 12.75},
		// Decode's safe edge (8 r/s) under both: 0.85 x 8 each.
		{name: "knees apart, decode's edge binds", knee: "known, binding", side: "prefill 20, TTFT knee 25", tpot: "no TPOT", capV: 6.8, limitV: 6.8},
		// Decode's knee held at 0 with nothing served, the prefill knee and
		// the TPOT answered at 0 too: both name decode's refusal first.
		{name: "all at nothing", knee: "refused", always: true, side: "prefill answered at 0", tpot: "TPOT answered at 0",
			capWhy: string(whatif.PinnedDefaultB), limitWhy: string(whatif.PinnedDefaultB)},
		// Decode's knee holds; the prefill knee answered at 0 holds the
		// fleet there before the TPOT answered at 0.
		{name: "prefill at nothing", knee: "known, binding", always: true, side: "prefill answered at 0", tpot: "TPOT answered at 0",
			capWhy: string(whatif.NoPrefillCapacity), limitWhy: string(whatif.NoPrefillCapacity)},
		// The TTFT's knee at 0 or NaN beside a prefill knee at 20: both
		// read the prefill knee, 0.85 x 20. The cap refused it and the
		// fleet limit read 0 or no rate, while the report judged at 20.
		{name: "TTFT knee 0", knee: "known, not binding", side: "TTFT knee 0, prefill 20", tpot: "no TPOT", capV: 17, limitV: 17},
		{name: "TTFT knee NaN", knee: "known, not binding", side: "TTFT knee NaN, prefill 20", tpot: "no TPOT", capV: 17, limitV: 17},
		// A prefill knee at no rate: NoCapacity on both sides.
		{name: "prefill NaN", knee: "known, binding", side: "prefill NaN", tpot: "no TPOT",
			capWhy: string(whatif.NoCapacity), limitWhy: string(whatif.NoCapacity)},
	} {
		t.Run(c.name, func(t *testing.T) {
			limit, capFig := agreeAt(knees[c.knee], c.served, c.always, sides[c.side], tpots[c.tpot])
			if c.capWhy != "" {
				assert.Equal(t, c.capWhy, reason(t, capFig), "the cap")
			} else {
				assert.InDelta(t, c.capV, value(t, capFig), 1e-4, "the cap")
			}
			if c.limitWhy != "" {
				assert.Equal(t, c.limitWhy, reason(t, limit), "the fleet limit")
			} else {
				assert.InDelta(t, c.limitV, value(t, limit), 1e-4, "the fleet limit")
			}
		})
	}
}

// With always answer on and no TPOT asked, decode's knee refused at its
// point (PinnedDefaultB) refuses the fleet's rate before its hold
// (kneeRefusal, fleetRate), and always answer answers that refusal
// (answeredFleet), as slo-to-rate's fleet row and the API's fleet limit do.
// The answer is held at headroom times the knee held as refused at the
// rate served: the cap the plan writes on the same input
// (whatifapi.OperatingCap, fed the knee as the plan reads it with always
// answer on, answered: servedFleet.DecodeKnee). Where that hold binds the
// two are equal; where it does not, the fleet is the prefill answer over
// the factor, under the cap; with nothing served both refuse
// PinnedDefaultB. Before, the hold was never read there: the fleet was
// answered at the prefill rate over the factor alone, 20/1.57 = 12.7 r/s
// against a cap of 0.85 x 15/1.57^2 = 5.17 (served 15 r/s), too few pods.
func TestAlwaysAnsweredFleetIsHeldAtTheCap(t *testing.T) {
	const headroom = 0.85
	f := whatif.AlwaysAnswerFactor
	pinned := agreeKnees()["refused"]
	for _, c := range []struct {
		name                     string
		served, ttftRate, ttftKn float64
		// equal says the hold binds, and the fleet is the cap; else it is
		// want, under the cap. refused is the reason both refuse.
		equal   bool
		want    float64
		refused string
	}{
		{name: "the reported case", served: 15, ttftRate: 20, ttftKn: 20, equal: true},
		{name: "the TTFT's knee above", served: 15, ttftRate: 20, ttftKn: 25, equal: true},
		{name: "a TTFT rate under the hold", served: 100, ttftRate: 20, ttftKn: 25, want: 20 / f},
		{name: "nothing served", served: 0, ttftRate: 20, ttftKn: 20, refused: string(whatif.PinnedDefaultB)},
	} {
		t.Run(c.name, func(t *testing.T) {
			ttft := whatif.Answer{Value: c.ttftRate, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{KneeRate: c.ttftKn}}}
			hold := kneeHold(pinned, c.served, true)
			r := fleetRate(ttftQuestion{q: 0.95}, headroom, pinned, hold, ttft, nil)
			require.IsType(t, whatif.Unanswerable{}, r, "no TPOT asked, the knee refused: the fleet's rate is its refusal")
			limit := whatifapi.FleetLimitFigure(answeredFleet(r, ttft, pinned, hold, headroom))
			planKnee := whatif.AnswerRefused(pinned, 0, false)
			capFig := whatifapi.OperatingCap(whatifapi.CapInput{Prefill: whatifapi.TTFTKnee(ttft), PrefillRole: true, DecodeKnee: planKnee,
				Decode: whatif.KneeEdge(pinned, c.served, true)}, headroom)
			if c.refused != "" {
				require.NotNil(t, capFig.Refused, "the cap: %v", capFig.Value)
				require.NotNil(t, limit.Refused, "the fleet limit: %v", limit.Value)
				assert.Equal(t, c.refused, capFig.Refused.Reason)
				assert.Equal(t, c.refused, limit.Refused.Reason)
				return
			}
			require.NotNil(t, capFig.Value, "the cap: %+v", capFig.Refused)
			require.NotNil(t, limit.Value, "the fleet limit: %+v", limit.Refused)
			assert.LessOrEqual(t, *limit.Value, *capFig.Value*(1+1e-12), "the fleet limit is never above the cap")
			if c.equal {
				assert.InDelta(t, *capFig.Value, *limit.Value, 1e-12, "the hold binds: the fleet limit is the cap")
				assert.InDelta(t, headroom*c.served/f/f, *limit.Value, 1e-12)
			} else {
				assert.InDelta(t, c.want, *limit.Value, 1e-12)
			}
			assert.Contains(t, limit.Flags, string(whatif.AnsweredRefusal))
			assert.Contains(t, capFig.Flags, string(whatif.AnsweredRefusal))
		})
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
			r := fleetRate(q, 0.85, c.decode, c.hold, c.ttft, nil)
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
