package main

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A fleet held to the router's R_q read inside a bucket too wide to place
// the percentile (Knobs.TPOTRatioAnchor) keeps that bucket's lower edge as
// the least R_q (Knobs.TPOTRatioAnchorLower): a p90 target just under the
// floor priced at the anchor is unresolved, not "not reachable by adding
// replicas" or "at or below the floor". On the live P/D recording a
// day plan read every 12 ms p90 slot "not reachable" against floors of 12.7-12.9 ms priced at the router's
// estimate inside its 10-15 ms bucket. The negative control is the lower
// edge dropped: the same target is refused unflagged.
func TestServeTPOTRatioAnchorKeepsTheBucketsLowerEdge(t *testing.T) {
	_, src := servedAPI(t)
	res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{Model: "model-02",
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "ols-sweep.jsonl.gz"}})
	require.NoError(t, err)
	const r = 1.1
	k := whatifapi.Knobs{Prefill: 2, Decode: 3, PromptTokens: 1024, OutputTokens: 1000, Headroom: 0.85,
		TPOTPercentile: 0.9, TPOTRatioAnchor: r}
	bare, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	k.TPOTRatioAnchorLower = 0.6
	edged, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	sf, ok := edged.(*servedFleet)
	require.True(t, ok, "a served fleet: %T", edged)
	assert.InDelta(t, 0.6, sf.ratio.ratio.Lower, 1e-12, "the anchored ratio keeps the bucket's lower edge")

	mean, _ := bare.TPOTAt(0.01)
	m, ok := mean.(whatif.Answer)
	require.True(t, ok, "the mean TPOT at a trickle: %+v", mean)
	// The first target down from the anchored floor that the bare fleet
	// refuses under the floor, unflagged.
	at := 0.0
	for x := r * m.Value; x > 0.5*r*m.Value; x *= 0.995 {
		d, _, _ := bare.PlainLimits(100, x, 1)
		if u, ok := d.(whatif.Unanswerable); ok && u.Reason == whatif.TargetBelowFloor && !slices.Contains(u.Flags, whatif.TPOTPercentileUnresolvedFlag) {
			at = x
			break
		}
	}
	require.Positive(t, at, "no target under the anchored floor was refused")
	d, _, _ := edged.PlainLimits(100, at, 1)
	u, ok := d.(whatif.Unanswerable)
	require.True(t, ok, "p90 %.4g ms under the anchored floor: %+v", 1000*at, d)
	assert.Equal(t, whatif.TargetBelowFloor, u.Reason, "no count is shown to meet it")
	assert.True(t, slices.Contains(u.Flags, whatif.TPOTPercentileUnresolvedFlag), "flagged unresolved: %+v", u)
	assert.Contains(t, u.Detail, whatif.TPOTPercentileUnresolved)
}
