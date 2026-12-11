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
