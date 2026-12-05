package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// stairMeasuredFill is the mean decode KV fill the B-on staircase's two
// decode replicas ran at over the 15 cycles of its p95 load, 41.66 r/s: the
// median of the recording's per-cycle mean (whatifapi.MeasuredDecodeFillAtLoad).
// It is a literal so that the test reads the same on a planner that does not
// compute it.
const stairMeasuredFill = 0.777

// On the B-on staircase the slope-error gate's line, read past the fills it
// was fitted on, priced the p95 load at a decode fill of 0.49 where the
// fleet ran at 0.78, and the knee at the band's top, 43.9 r/s. The planner
// must not price a fleet emptier than it was seen to run: the knee is held
// at the line's top reading (whatif.BoundFitTop), and the fill at the load
// is no lower than the fleet's measured mean there, or saturated.
func TestAtReplicas_TheStaircaseIsNotPricedEmptierThanItRan(t *testing.T) {
	out, code := runCmd(t, atStair("-o", "json")...)
	require.Equal(t, 0, code, out)
	var rep whatifapi.ReportResponse
	require.NoError(t, json.Unmarshal([]byte(out), &rep))
	require.NotEmpty(t, rep.Shapes)
	s := rep.Shapes[0]
	u := s.Utilization.Decode

	knee := s.Capacity.DecodeKnee
	require.NotNil(t, knee.Value, "the decode knee is priced")
	// The literal of whatif.BoundFitTop, so that the test runs where the
	// bound is not named.
	assert.Contains(t, knee.BoundBy, "fit top")

	saturated := u.KVFill.Refused != nil && u.KVFill.Refused.Reason == string(whatif.Saturated)
	atLeast := u.KVFill.Value != nil && *u.KVFill.Value >= stairMeasuredFill-0.0005
	assert.True(t, saturated || atLeast, "the decode fill at the load seen: %+v, the fleet ran at a mean of %.3f", u.KVFill, stairMeasuredFill)
}
