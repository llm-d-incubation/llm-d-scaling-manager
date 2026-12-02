package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// On a fleet whose prefill pods never queued (neverQueuedRecording), V_P is
// only the served peak and the classic model sizes no prefill. With
// --prefill-count-bracket every bucket the plan sizes carries a bracket,
// never empty, its upper end priced at that peak; off, none does. At the
// policy's target (200 ms at p95), under the floor the served peak prices,
// no count meets it there: the upper end is refused, the reason says so, and
// the bracket is the trend's point alone.
func TestNeverQueued_DayPlanGivesEveryBucketABracket(t *testing.T) {
	rec := neverQueuedRecording(t)
	read := func(on string, more ...string) whatifapi.DayPlanResponse {
		args := append([]string{"day-plan", "-o", "json", "--no-self-check", "--experimental-ttft=off", "--recording", rec, "--prefill-count-bracket=" + on}, more...)
		out, code := runCmd(t, args...)
		require.Contains(t, []int{0, 3, 4}, code, out)
		var p whatifapi.DayPlanResponse
		require.NoError(t, json.Unmarshal([]byte(out), &p), out)
		return p
	}
	p := read("true", "--ttft", "10s@p95")
	sized := 0
	for _, b := range p.Buckets {
		if b.Status != whatifapi.BucketSized {
			continue
		}
		sized++
		pb := b.PrefillBracket
		require.NotNil(t, pb, "bucket %s: sized on a served-peak V_P, with no bracket", b.Start)
		assert.Equal(t, whatifapi.BracketLabel, pb.Label)
		assert.GreaterOrEqual(t, pb.Lo, 1, "bucket %s", b.Start)
		assert.LessOrEqual(t, pb.Lo, pb.Hi, "bucket %s", b.Start)
		assert.Positive(t, pb.VP)
		assert.Positive(t, pb.Upper, "bucket %s: %s", b.Start, pb.Reason)
		assert.NotEmpty(t, pb.Reason)
	}
	require.Positive(t, sized, "the warm-up has sized buckets")
	for _, b := range read("true").Buckets {
		if b.Status != whatifapi.BucketSized {
			continue
		}
		pb := b.PrefillBracket
		require.NotNil(t, pb, "bucket %s", b.Start)
		assert.Zero(t, pb.Upper, "bucket %s: an upper end under the floor", b.Start)
		assert.Contains(t, pb.Reason, "no upper end: TargetBelowFloor")
		assert.Equal(t, whatifapi.BracketPointTrend, pb.PointSource)
		assert.Equal(t, pb.Point, pb.Lo)
		assert.Equal(t, pb.Point, pb.Hi)
	}
	for _, b := range read("false").Buckets {
		assert.Nil(t, b.PrefillBracket, "bucket %s: a bracket with the switch off", b.Start)
	}
}
