package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// recordingPricer is the API's pricer on a staircase golden recording.
func recordingPricer(t *testing.T, name string) whatifapi.Pricer {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile(stair(name))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "run.jsonl.gz"), b, 0o600))
	src := &servedSources{recordings: dir, warn: io.Discard}
	res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "run.jsonl.gz"}})
	require.NoError(t, err)
	return res.Pricer
}

// On a recording whose decode line was learned and bootstrapped (its knee
// banded over the line's resamples, not on the class prior), a fleet asked
// no TPOT is held at the knee band's resampled lower edge (holdFor), and
// its limit, with headroom and without, is never above headroom times it,
// as read and with the decode scaled to a TPOT anchor under 1. The scale
// moves the latency only: the knee and its band are the ones the decode
// reads unscaled, never 4 times them. Asked a TPOT
// at headroom 1, decode's rate is never past the knee either: at a scale
// of 0.25 the rate a fill carries, read on the scaled steps, was about 4
// times the knee, and the fleet's limit with it.
func TestFleetLimitHoldsAResampledKneeUnderAScale(t *testing.T) {
	const headroom, ttft = 0.85, 1000.0
	pricer := recordingPricer(t, "ttft-staircase-b-on")
	knobs := func(d int, s float64) whatifapi.Knobs {
		return whatifapi.Knobs{Headroom: headroom, Prefill: 400, Decode: d, TPOTScale: s,
			Assume: whatifapi.Assume{A: fp(0.02), VP: fp(1e9)}}
	}
	for _, d := range []int{1, 3} {
		read, err := pricer.Fleet(knobs(d, 0))
		require.NoError(t, err)
		base, ok := read.DecodeKnee().(whatif.Answer)
		require.True(t, ok, "decode %d: %+v", d, read.DecodeKnee())
		for _, s := range []float64{0, 0.25} {
			t.Run(fmt.Sprintf("decode %d scale %g", d, s), func(t *testing.T) {
				fl, err := pricer.Fleet(knobs(d, s))
				require.NoError(t, err)
				own, ok := fl.DecodeKnee().(whatif.Answer)
				require.True(t, ok, "%+v", fl.DecodeKnee())
				require.False(t, own.HasFlag(whatif.DecodeClassPrior), "the recording's own line, not the prior")
				require.NotNil(t, own.Band, "the knee is banded over the line's resamples")
				require.Less(t, own.Band.Lo, own.Value, "a resampled lower edge under the point")
				require.Positive(t, own.Band.Lo)
				assert.InDelta(t, base.Value, own.Value, 1e-9*base.Value, "the knee is the one read unscaled")
				assert.InDelta(t, base.Band.Lo, own.Band.Lo, 1e-9*base.Band.Lo, "the band's lower edge is the one read unscaled")
				safe := kneeSafeEdge(t, own)
				sf, ok := fl.(*servedFleet)
				require.True(t, ok, "%T", fl)
				hold := (&rateAnswer{pv: sf.pv, fleet: sf.pf}).fleetHold()
				require.True(t, hold.set)
				assert.False(t, hold.answered)
				assert.InDelta(t, safe, hold.rate, 1e-9*safe, "the fleet is held at the resampled lower edge")
				// The plan's cap reads the very reading the hold is made
				// of (Fleet.DecodeHold), not a second one of the knee.
				reading := fl.DecodeHold()
				assert.Equal(t, sf.pv.kneeReading(), reading)
				assert.Equal(t, whatif.KneeKnown, reading.How)
				assert.Equal(t, hold, holdOf(reading))
				_, _, plain := fl.PlainLimits(ttft, 0, headroom)
				ls := fl.Limits(ttft, 0, headroom)
				for name, c := range map[string]struct {
					r whatif.Result
					h float64
				}{"plain": {plain, headroom}, "limits": {ls.Fleet, headroom}, "without headroom": {ls.WithoutHeadroom, 1}} {
					a, ok := c.r.(whatif.Answer)
					require.True(t, ok, "%s: %+v", name, c.r)
					// Here the TTFT's end-to-end rate binds under the hold
					// (decode's own TTFT part); the fleet is never above it.
					assert.LessOrEqual(t, a.Value, c.h*safe*(1+1e-9), "%s: over headroom times the resampled lower edge", name)
					if slices.Contains(a.Basis.BoundBy, whatif.BoundOperatingPoint) {
						assert.InDelta(t, c.h*safe, a.Value, 1e-9*safe, "%s: the cap is headroom times the resampled lower edge", name)
					}
				}
				// A TPOT met at every fill (1 s), at headroom 1: the rate the
				// target allows is held to the knee it is read against.
				tl := fl.Limits(ttft, 1, 1)
				dr, ok := tl.Decode.(whatif.Answer)
				require.True(t, ok, "decode at a 1 s TPOT: %+v", tl.Decode)
				assert.LessOrEqual(t, dr.Value, own.Value*(1+1e-9), "decode's rate at headroom 1 past the knee (%.3gx)", dr.Value/own.Value)
				if f, ok := tl.WithoutHeadroom.(whatif.Answer); assert.True(t, ok, "%+v", tl.WithoutHeadroom) {
					assert.LessOrEqual(t, f.Value, own.Value*(1+1e-9), "the fleet's limit at headroom 1 past decode's knee")
				}
			})
		}
	}
}

// A fleet asked a loose TPOT is held at headroom times decode's banded safe
// edge, as one asked none is: decode's own rate is capped at headroom times
// its point knee (RateForTPOT), and before, that cap was all that held the
// fleet with a TPOT asked, so it read 0.85 times the point (9.061 r/s on
// one decode pod at a scale of 2) where the hold is 0.85 times the band's
// lower edge (8.955 r/s). It is not under it either, but where the TTFT's
// end-to-end rate binds first.
func TestFleetLimitWithATPOTHoldsAtTheBandsSafeEdge(t *testing.T) {
	const headroom, ttft, tpot = 0.85, 1000.0, 1.0
	pricer := recordingPricer(t, "ttft-staircase-b-on")
	for _, d := range []int{1, 3} {
		for _, s := range []float64{0, 2} {
			t.Run(fmt.Sprintf("decode %d scale %g", d, s), func(t *testing.T) {
				fl, err := pricer.Fleet(whatifapi.Knobs{Headroom: headroom, Prefill: 400, Decode: d, TPOTScale: s,
					Assume: whatifapi.Assume{A: fp(0.02), VP: fp(1e9)}})
				require.NoError(t, err)
				own, ok := fl.DecodeKnee().(whatif.Answer)
				require.True(t, ok, "%+v", fl.DecodeKnee())
				require.NotNil(t, own.Band, "the knee is banded over the line's resamples")
				safe := kneeSafeEdge(t, own)
				require.Less(t, safe, own.Value, "a resampled lower edge under the point")
				ls := fl.Limits(ttft, tpot, headroom)
				dr, ok := ls.Decode.(whatif.Answer)
				require.True(t, ok, "decode at a 1 s TPOT: %+v", ls.Decode)
				t.Logf("decode %.6g r/s, knee %.6g, safe edge %.6g", dr.Value, own.Value, safe)
				sf, ok := fl.(*servedFleet)
				require.True(t, ok, "%T", fl)
				e2e := boundEndToEnd(ttftQuestion{q: sf.q.q})
				_, plainPrefill, plain := fl.PlainLimits(ttft, tpot, headroom)
				for name, c := range map[string]struct{ fleet, prefill whatif.Result }{
					"limits": {ls.Fleet, ls.Prefill}, "plain": {plain, plainPrefill}} {
					a, ok := c.fleet.(whatif.Answer)
					require.True(t, ok, "%s: %+v", name, c.fleet)
					t.Logf("%s: fleet %.6g r/s = %.6g x headroom times the safe edge, bound by %v", name, a.Value, a.Value/(headroom*safe), a.Basis.BoundBy)
					assert.LessOrEqual(t, a.Value, headroom*safe*(1+1e-9), "%s: %.6g r/s over headroom times the safe edge %.6g", name, a.Value, headroom*safe)
					// Not under it but where another bound binds, at that
					// bound's own rate: a fleet held at 0, or at a refused
					// knee, would pass the bound above.
					assert.Positive(t, a.Value, name)
					require.NotEmpty(t, a.Basis.BoundBy, name)
					switch {
					case slices.Contains(a.Basis.BoundBy, whatif.BoundOperatingPoint):
						assert.InDelta(t, headroom*safe, a.Value, 1e-9*safe, "%s: the cap is headroom times the safe edge", name)
					case slices.Contains(a.Basis.BoundBy, e2e):
						p, ok := c.prefill.(whatif.Answer)
						require.True(t, ok, "%s: the TTFT's rate: %+v", name, c.prefill)
						assert.InDelta(t, p.Value, a.Value, 1e-9*p.Value, "%s: the fleet at the TTFT's own end-to-end rate", name)
					default:
						t.Errorf("%s: bound by %v, neither the cap nor the TTFT end to end", name, a.Basis.BoundBy)
					}
				}
			})
		}
	}
}

// A plan given no rate on a recording whose decode knee is banded under its
// point starts at the operating-point cap, headroom times decode's safe
// edge, or at the fleet's own limit where that is lower, never over
// either: prefill 64 on one decode pod started at 18.12 r/s, headroom times
// the point knee, over its cap (17.91) and the fleet's limit (16.59, the
// TTFT end to end), and 54.37 against 53.73 on three; then at the cap
// (17.91), still over the fleet's limit.
func TestServePlanStartsAtTheCappedKnee(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(stair("ttft-staircase-b-on"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "run.jsonl.gz"), b, 0o600))
	h := whatifapi.New(whatifapi.Config{Resolver: &servedSources{recordings: dir, warn: io.Discard}, WhatifSchema: "schema-v3"}).Handler()
	in, _ := apiInputs(t, h, "run.jsonl.gz", "")
	for _, d := range []int{1, 3} {
		for _, tpot := range []*whatifapi.Objective{{Statistic: "none"}, {Statistic: statMean, Target: fp(1)}} {
			t.Run(fmt.Sprintf("decode %d tpot %s", d, tpot.Statistic), func(t *testing.T) {
				out, body := apiPlan(t, h, whatifapi.PlanRequest{InputsID: in.InputsID,
					Fleet:  &whatifapi.FleetKnob{Prefill: ip(64), Decode: ip(d)},
					Assume: &whatifapi.Assume{A: fp(0.02), VP: fp(1e9)},
					SLO:    &whatifapi.SLORequest{TTFT: &whatifapi.Objective{Statistic: "p90", Target: fp(1000)}, TPOT: tpot}})
				dk := out.TTFT.Markers.DecodeKnee
				require.NotNil(t, dk)
				require.NotNil(t, dk.Value, "%s", body)
				require.NotNil(t, dk.Band, "decode's knee is banded")
				require.Less(t, dk.Band.Lo, *dk.Value, "a band reaching under the point")
				oc := out.TTFT.Markers.OperatingCap
				require.NotNil(t, oc)
				require.NotNil(t, oc.Value, "%+v", oc.Refused)
				// An oracle by hand, not the cap's own code: headroom times
				// the lower of the prefill knee and decode's band's lower
				// edge, as the planner's fleet limit holds the fleet.
				pk := out.TTFT.Markers.PrefillKnee
				require.NotNil(t, pk)
				require.NotNil(t, pk.Value, "%+v", pk.Refused)
				want := out.Scenario.Headroom * min(*pk.Value, dk.Band.Lo)
				assert.InDelta(t, want, *oc.Value, 1e-9*want, "the cap: headroom x min(prefill knee %.6g, decode's lower edge %.6g)", *pk.Value, dk.Band.Lo)
				rate := out.Limits.Chosen.Rate
				f := out.Limits.Fleet.Value
				require.NotNil(t, f, "the fleet's limit: %+v", out.Limits.Fleet.Refused)
				t.Logf("rate %.6g, cap %.6g, fleet %.6g", rate, *oc.Value, *f)
				assert.LessOrEqual(t, rate, *oc.Value*(1+1e-9), "the rate over its own cap")
				assert.LessOrEqual(t, rate, *f, "the rate over the fleet's own limit")
				assert.LessOrEqual(t, *f, want*(1+1e-9), "the fleet's limit over headroom x min(prefill knee, decode's lower edge)")
				// Here the TTFT end to end binds under the cap: the plan
				// starts at the fleet's limit.
				require.Less(t, *f, *oc.Value, "the fleet's limit under the cap")
				assert.Equal(t, whatifapi.RateSourceFleetLimit, out.Limits.Chosen.RateSource)
				assert.Equal(t, *f, rate, "the rate at the fleet's limit")
			})
		}
	}
}
