package whatifapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// An aggregated fleet no term prices (no TTFT, no TPOT, no knee:
// ReasonAggregatedNothingPriced) is answered at the largest count searched,
// a lower bound flagged NothingKnown and the refusal's reason, with no
// prefill counted: it is never refused, switch or none.
func TestDayPlan_AggregatedNothingPricedIsAnswered(t *testing.T) {
	q := &dayQuestion{e: &inputsEntry{}, bound: FleetCounts{Prefill: 7, Decode: 9}}
	g := &dayGroup{agg: &aggGroup{}, refused: true, refusedFor: ReasonAggregatedNothingPriced}
	db := &DayBucket{Start: time.Unix(1_800_000_000, 0)}
	require.NoError(t, q.sizeAggBucket(t.Context(), g, db, 3))
	assert.Equal(t, BucketSized, db.Status)
	require.NotNil(t, db.Needed)
	assert.Equal(t, DayNeeded{Decode: 9, AtLeast: true}, *db.Needed, "the bound, no prefill")
	assert.Equal(t, DayVerdictUnder, db.Verdict)
	for _, f := range []string{string(whatif.AnsweredRefusal), "Refused" + ReasonAggregatedNothingPriced,
		string(whatif.NothingKnown), FlagSLOUnmetAtMax} {
		assert.Contains(t, db.Flags, f)
	}
}

// A plan knows nothing (the CLI's exit 3) only where some part of the
// question has no answer known: a bucket at the bound flagged NothingKnown,
// a bucket unmet or refused, a TTFT or TPOT term the source refused, or no
// bucket sized. A bucket answered on a prior or a fallback, flagged, or one
// a gap makes a lower bound, is known.
func TestDayPlan_KnowsNothingOnlyWhereNothingIsKnown(t *testing.T) {
	sized := func(flags ...string) DayBucket {
		return DayBucket{Status: BucketSized, Needed: &DayNeeded{Decode: 2}, Flags: flags}
	}
	plan := func(c DayCounts, refused []DayRefusal, buckets ...DayBucket) *DayPlanResponse {
		return &DayPlanResponse{Refused: refused, Buckets: buckets, Summary: DaySummary{Counts: c}}
	}
	one := DayCounts{Sized: 1}
	for name, c := range map[string]struct {
		p    *DayPlanResponse
		want bool
	}{
		"every bucket priced":       {plan(one, nil, sized()), false},
		"on the class prior":        {plan(one, nil, sized(string(whatif.DecodeClassPrior))), false},
		"a gap makes a lower bound": {plan(one, []DayRefusal{{Term: termWindow}}, sized(string(whatif.AnsweredRefusal), FlagWindowGapAtPeak)), false},
		"a fleet refused, answered": {plan(one, []DayRefusal{{Term: termFleet}}, sized(string(whatif.AnsweredRefusal), FlagFleetRefused)), false},
		"at the bound, nothing known": {plan(one, []DayRefusal{{Term: termDecodeKnee}},
			sized(string(whatif.AnsweredRefusal), string(whatif.NothingKnown), FlagSLOUnmetAtMax)), true},
		"a TTFT term refused": {plan(one, []DayRefusal{{Term: termTTFT}}, sized(FlagPrefillNotPriced)), true},
		"a TPOT term refused": {plan(one, []DayRefusal{{Term: termTPOT}}, sized(FlagTPOTNotPriced)), true},
		"a bucket unmet":      {plan(DayCounts{Sized: 1, Unmet: 1}, nil, sized()), true},
		"a bucket refused":    {plan(DayCounts{Sized: 1, Refused: 1}, nil, sized()), true},
		"nothing sized":       {plan(DayCounts{TooLittleData: 3}, nil), true},
	} {
		assert.Equal(t, c.want, c.p.KnowsNothing(), name)
	}
}
