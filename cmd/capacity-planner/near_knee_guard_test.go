package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// --ttft-near-knee-guard (#489) reaches the backtest's request as
// assume.nearKneeGuard, nothing off; a share out of range is refused, on the
// backtest and on an answer.
func TestNearKneeGuard_Flag(t *testing.T) {
	base := backtestFlags{routerWaitInPrefill: plannerRouterWaitInPrefill}
	req, err := base.request()
	require.NoError(t, err)
	assert.Nil(t, req.Assume, "off, the request carries nothing")

	on := base
	on.nearKneeGuard = 0.85
	req, err = on.request()
	require.NoError(t, err)
	require.NotNil(t, req.Assume)
	require.NotNil(t, req.Assume.NearKneeGuard)
	assert.InDelta(t, 0.85, *req.Assume.NearKneeGuard, 0)

	bad := base
	bad.nearKneeGuard = 1.2
	_, err = bad.request()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--"+nearKneeGuardFlag)

	out, code := runCmd(t, "at-replicas", "--recording", q32Recording, "--"+nearKneeGuardFlag, "1.5")
	assert.Equal(t, 2, code, out)

	assert.Equal(t, &whatifapi.Assume{NearKneeGuard: &on.nearKneeGuard}, req.Assume)
}
