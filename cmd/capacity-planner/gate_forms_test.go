package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// --gate-forms: read only with --router-config, b2 refused (the decode EPP's
// own queue is not priced); not given, the fleet's gate is today's; given, the form the
// gate picks is priced where named (--gate-form gives the pick), and a form
// not named is not (the negative control).
func TestRouterConfigFlags_GateForms(t *testing.T) {
	for _, tc := range []struct {
		args []string
		bad  bool
	}{
		{[]string{"--gate-forms=a"}, true},
		{[]string{"--router-config=recorded", "--gate-forms=a", "--gate-forms=a''"}, false},
		{[]string{"--router-config=recorded", "--gate-forms=b2"}, true},
		{[]string{"--router-config=recorded", "--gate-forms=z"}, true},
	} {
		err := parseRouterFlags(t, tc.args...).check(readTestFile)
		assert.Equal(t, tc.bad, err != nil, "%v: %v", tc.args, err)
	}

	on := whatif.FlowControl{State: whatif.FlowControlOn, QueueThreshold: whatif.FlowControlQueueThreshold,
		KVThreshold: whatif.FlowControlKVThreshold}
	price := func(args ...string) *pricedFleet {
		r := parseRouterFlags(t, args...)
		require.NoError(t, r.check(readTestFile))
		pf := &pricedFleet{}
		pf.fleet.FlowControl = on
		r.gateForms(pf, nil)
		return pf
	}
	assert.Equal(t, on, price("--router-config=recorded").fleet.FlowControl, "not given: today's")
	assert.Equal(t, on, price("--router-config=recorded", "--gate-form=a''", "--gate-forms=a").fleet.FlowControl,
		"a'' picked, a named: today's")

	pf := price("--router-config=recorded", "--gate-form=a''", "--gate-forms=a''")
	require.NotNil(t, pf.fleet.FlowControl.Decode)
	assert.Equal(t, whatif.DecodeGate{Form: whatif.GateFormConcurrency, Cap: domain.DefaultGateConcurrency}, *pf.fleet.FlowControl.Decode,
		"a'' given on the default detector: the router's default cap")
	assert.True(t, strings.Contains(strings.Join(pf.in.Assumed, "\n"), "decode gate priced as form a''"), "%q", pf.in.Assumed)

	pf = price("--router-config=recorded", "--gate-forms=a")
	require.NotNil(t, pf.fleet.FlowControl.Decode)
	assert.True(t, pf.fleet.FlowControl.Decode.Assumed, "no gate read: a, assumed")
	assert.True(t, strings.Contains(strings.Join(pf.in.Assumed, "\n"), "assumed, its onset banded"), "%q", pf.in.Assumed)
}
