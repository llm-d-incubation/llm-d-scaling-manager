package whatif

import (
	"math"
	"testing"
)

// prefillOnset is fl's prefill onset at fc.
func prefillOnset(t *testing.T, fc FlowControl) float64 {
	t.Helper()
	fl := workedOn(false)
	fl.FlowControl = fc
	on, ok := FlowControlOnsets(fl).(Onsets)
	if !ok {
		t.Fatalf("no onsets at %+v: %+v", fc, FlowControlOnsets(fl))
	}
	return on.Prefill
}

// No concurrency detector on the prefill stage is today's gate, byte for
// byte.
func TestPrefillConcurrency_NoneIsToday(t *testing.T) {
	today := workedOn(false)
	fl := today
	fl.FlowControl.PrefillRequestCap, fl.FlowControl.PrefillTokenCap = 0, 0
	for _, rate := range []float64{0.5, 1, 2} {
		if got, want := resultJSON(t, TTFTAt(fl, rate, 0.9)), resultJSON(t, TTFTAt(today, rate, 0.9)); got != want {
			t.Fatalf("rate %g: %s, want %s", rate, got, want)
		}
	}
}

// The router's max-saturation detector is saturated when either child is:
// with a utilization and a concurrency detector on the prefill stage, the
// onset is the lower of the two detectors' own onsets, whichever binds.
func TestPrefillConcurrency_TheStricterDetectorBinds(t *testing.T) {
	util := FlowControl{State: FlowControlOn, QueueThreshold: 4, KVThreshold: 1}
	// A queue threshold no pod reaches: the concurrency detector alone.
	alone := func(c float64) FlowControl {
		return FlowControl{State: FlowControlOn, QueueThreshold: 1e9, KVThreshold: 1, PrefillRequestCap: c}
	}
	both := func(c float64) FlowControl {
		fc := util
		fc.PrefillRequestCap = c
		return fc
	}
	u := prefillOnset(t, util)
	for _, c := range []float64{1.5, 3, 50} {
		cOn, bOn := prefillOnset(t, alone(c)), prefillOnset(t, both(c))
		if want := min(u, cOn); math.Abs(bOn-want) > 1e-9*want {
			t.Errorf("cap %g: onset %g, want the lower of utilization %g and concurrency %g", c, bOn, u, cOn)
		}
	}
	// A tight cap binds before the queue threshold; a loose one does not.
	if tight := prefillOnset(t, both(1.5)); !(tight < u) {
		t.Errorf("a cap of 1.5 in flight binds first: onset %g, utilization alone %g", tight, u)
	}
	if loose := prefillOnset(t, both(50)); loose != u {
		t.Errorf("a cap of 50 never binds: onset %g, want %g", loose, u)
	}
}

// Tokens mode counts the prompts' tokens in flight: a token cap of one
// prompt binds as a request cap of 1 does.
func TestPrefillConcurrency_ATokenCapCountsThePromptTokens(t *testing.T) {
	fl := workedOn(false)
	prompt := fl.Prefill.PromptTokens
	byRequests := prefillOnset(t, FlowControl{State: FlowControlOn, QueueThreshold: 1e9, KVThreshold: 1, PrefillRequestCap: 1})
	byTokens := prefillOnset(t, FlowControl{State: FlowControlOn, QueueThreshold: 1e9, KVThreshold: 1, PrefillTokenCap: prompt})
	if math.Abs(byRequests-byTokens) > 1e-9*byRequests {
		t.Fatalf("a token cap of one prompt (%g tokens): onset %g, a request cap of 1: %g", prompt, byTokens, byRequests)
	}
}

// A negative or non-finite cap is not a cap: refused, never priced.
func TestPrefillConcurrency_ABadCapIsRefused(t *testing.T) {
	for _, c := range []float64{-1, math.Inf(1), math.NaN()} {
		fl := workedOn(false)
		fl.FlowControl.PrefillRequestCap = c
		if _, ok := FlowControlOnsets(fl).(Onsets); ok {
			t.Errorf("cap %g priced", c)
		}
	}
}
