package whatifapi

import (
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A zero KneeReading, which nobody made, carries no refusal: it holds no
// fleet under any rate and reads as NoCapacity wherever the plan reads
// decode's refusal (the cap, the decode knee marker, the 400 with no knee
// to start at, the day plan's held limit), never a nil dereference. Before,
// each of those panicked.
func TestAZeroKneeReadingIsNoCapacity(t *testing.T) {
	var zero whatif.KneeReading
	require.Equal(t, whatif.KneeRefused, zero.How)

	c := OperatingCap(CapInput{Prefill: whatif.Answer{Value: 20}, PrefillRole: true, DecodeKnee: whatif.Answer{Value: 0}, Decode: zero, TPOTAsked: true}, 0.85)
	assert.Nil(t, c.Value)
	if assert.NotNil(t, c.Refused) {
		assert.Equal(t, string(whatif.NoCapacity), c.Refused.Reason)
		assert.NotEmpty(t, c.Refused.Detail)
	}

	cs := &curveSet{prefillKnee: whatif.Answer{Value: 20}, decodeKnee: whatif.Answer{Value: 0}, decode: zero, tpotAsked: true, prefillRole: true}
	cs.capRefused = cs.capRefusal()
	m := cs.markers(0.85)
	for what, f := range map[string]*Figure{"decode knee": m.DecodeKnee, "cap": m.OperatingCap} {
		require.NotNil(t, f, what)
		assert.Nil(t, f.Value, what)
		if assert.NotNil(t, f.Refused, what) {
			assert.Equal(t, string(whatif.NoCapacity), f.Refused.Reason, what)
		}
	}

	held := heldDecodeLimit(&stubFleet{r: &stubResolver{holdAs: &zero}}, nil, false, 0.85)
	if u, ok := held.(whatif.Unanswerable); assert.True(t, ok, "%+v", held) {
		assert.Equal(t, whatif.NoCapacity, u.Reason)
	}

	// No knee to start a plan at, prefill's at no rate and decode's
	// reading zero: a 400 naming both refusals, not a 500.
	r := &stubResolver{prefillKneeAs: whatif.Answer{Value: math.NaN()}, holdAs: &zero}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	code, body := post(t, h, "/v1/plan", PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2)}})
	assert.Equal(t, http.StatusBadRequest, code, "%s", body)
	assert.Contains(t, string(body), "prefill: "+string(whatif.NoCapacity))
	assert.Contains(t, string(body), "decode: "+string(whatif.NoCapacity))
}

// A knee held as refused at 0 r/s whose refusal carries no detail says it
// is held there, and starts with no separator (curveSet.decodeRefusal, the
// cap's refusal). Before, it read "; held as".
func TestAHeldRefusalWithNoDetailSaysItIsHeld(t *testing.T) {
	cs := &curveSet{decode: whatif.KneeReading{How: whatif.KneeHeldAsRefused, Refusal: &whatif.Unanswerable{Reason: whatif.PinnedDefaultB}}}
	u := cs.decodeRefusal()
	assert.Equal(t, whatif.PinnedDefaultB, u.Reason)
	assert.NotEmpty(t, u.Detail)
	assert.False(t, strings.HasPrefix(u.Detail, ";"), "%q", u.Detail)

	// With a detail, the held words follow it.
	r := &whatif.Unanswerable{Reason: whatif.PinnedDefaultB, Detail: "pinned"}
	cs.decode.Refusal = r
	u = cs.decodeRefusal()
	assert.True(t, strings.HasPrefix(u.Detail, "pinned; "), "%q", u.Detail)
	assert.Equal(t, "pinned", r.Detail, "the reading's own refusal is not written to")
}
