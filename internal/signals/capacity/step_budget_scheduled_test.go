package capacity

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// decodeRow is one second of a decode pod: steps iterations a second, each
// running the given requests, each of which accepted the given drafts a step, so it
// generated steps x requests x (1 + accepted) tokens; accepted < 0 reads no
// acceptance counter. Its iterations are all in (4096, 8192] of
// stepHistogram's bounds.
func decodeRow(steps, requests, accepted float64) (domain.ReplicaMetrics, []domain.LengthBucket) {
	rm := domain.ReplicaMetrics{GenerationTokenRateKnown: true,
		GenerationTokenRate: steps * requests * (1 + max(accepted, 0))}
	if accepted >= 0 {
		rm.SpecAcceptedPerStep, rm.SpecAcceptedPerStepKnown = accepted, true
	}
	rm.IterationTokensBuckets = stepHistogram(0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, steps)
	return rm, rm.IterationTokensBuckets
}

// scheduledPool pools one decode row standing for one second, its iterations
// and what its steps scheduled, at k.
func scheduledPool(k int, rows ...func() (domain.ReplicaMetrics, []domain.LengthBucket)) StepTokens {
	var s StepTokens
	for _, r := range rows {
		rm, steps := r()
		s.Add(steps, 1)
		s.AddScheduled(rm, k, 1)
	}
	return s
}

func row(steps, requests, accepted float64) func() (domain.ReplicaMetrics, []domain.LengthBucket) {
	return func() (domain.ReplicaMetrics, []domain.LengthBucket) { return decodeRow(steps, requests, accepted) }
}

// Issue #533 item 2: a speculating decode pool at its budget. At k = 3 and
// one accepted a step, 2048 requests a step schedule 2048 x 4 = 8192 tokens,
// the budget, and emit 4096: no iteration counts past the budget, so the
// iteration share reads unknown (StepBudgetDecodeSteps). Read by what its
// steps scheduled, it binds at a share of 1. The same pool at half its batch
// schedules half the budget and does not bind, where a reading of the emitted
// tokens against a power-of-two bound near budget x (1 + alpha) / (1 + k)
// could not tell the two apart.
func TestStepTokens_ASpeculatingDecodePoolAtItsBudgetBinds(t *testing.T) {
	on := BindingOptions{Decode: true, Scheduled: true, SpecTokens: 3}

	full := scheduledPool(3, row(1000, 2048, 1))
	old := full.BindingWith(8192, BindingOptions{Decode: true})
	assert.Equal(t, StepBudgetUnknown, old.Class, "without the reading: unknown, as before")
	assert.Equal(t, StepBudgetDecodeSteps, old.Reason)
	assert.Zero(t, old.ScheduledTokens)

	got := full.BindingWith(8192, on)
	assert.Equal(t, StepBudgetBinds, got.Class)
	assert.InDelta(t, 8192, got.ScheduledTokens, 1e-9)
	assert.InDelta(t, 1, got.ScheduledShare, 1e-12)
	assert.Equal(t, old.OverShare, got.OverShare, "the iteration reading is unchanged")

	half := scheduledPool(3, row(1000, 1024, 1)).BindingWith(8192, on)
	assert.Equal(t, StepBudgetDoesNotBind, half.Class)
	assert.InDelta(t, 0.5, half.ScheduledShare, 1e-12)
}

// The threshold is StepBudgetScheduledBindsShare of the budget, on the mean
// over the rows weighted by the seconds each stands for: steps at 0.9 bind,
// at 0.89 they do not. The counts are literals, so a changed threshold fails
// here. The pool's rows pool: one row at the budget and one at 0.8 read 0.9.
func TestStepTokens_TheScheduledShareBindsFromNinetyPercent(t *testing.T) {
	on := BindingOptions{Decode: true, Scheduled: true, SpecTokens: 3}
	// 1843.2 requests a step x 4 = 7372.8 tokens, 0.9 of 8192.
	assert.Equal(t, StepBudgetBinds, scheduledPool(3, row(1000, 1843.2, 1)).BindingWith(8192, on).Class)
	assert.Equal(t, StepBudgetDoesNotBind, scheduledPool(3, row(1000, 1822.72, 1)).BindingWith(8192, on).Class)
	two := scheduledPool(3, row(500, 2048, 1), row(500, 1638.4, 1)).BindingWith(8192, on)
	assert.InDelta(t, 0.9, two.ScheduledShare, 1e-12)
	assert.Equal(t, StepBudgetBinds, two.Class)
}

// The budget a request takes a step is 1 + k, and one more slot for a draft
// model (BindingOptions.DraftSlots); with no speculation it is one token,
// and the acceptance is not needed. A pod's computed prompt tokens are
// scheduled too.
func TestStepTokens_TheScheduledTokensCountEverySlot(t *testing.T) {
	draft := scheduledPool(3, row(1000, 1638.4, 2)).BindingWith(8192,
		BindingOptions{Decode: true, Scheduled: true, SpecTokens: 3, DraftSlots: 1})
	assert.InDelta(t, 8192, draft.ScheduledTokens, 1e-9, "1638.4 requests x (1 + 3 + 1)")
	assert.Equal(t, StepBudgetBinds, draft.Class)

	dense := scheduledPool(0, row(1000, 256, -1)).BindingWith(8192, BindingOptions{Decode: true, Scheduled: true})
	assert.InDelta(t, 256, dense.ScheduledTokens, 1e-9, "a dense decode at a batch of 256: one token a request")
	assert.Equal(t, StepBudgetDoesNotBind, dense.Class)

	s := scheduledPool(0, row(1000, 256, -1))
	rm, _ := decodeRow(1000, 0, -1)
	rm.PrefillComputedTokenRate, rm.PrefillComputedTokenRateKnown = 7_000_000, true
	s.AddScheduled(rm, 0, 1)
	withPrompts := s.BindingWith(8192, BindingOptions{Decode: true, Scheduled: true})
	assert.InDelta(t, (256*1000+7_000_000)/1000.0, withPrompts.ScheduledTokens, 1e-9)
}

// A speculating pool whose rows read no acceptance, or one over k, is not
// read: its requests a step are not known. It reads unknown with its own
// reason, never does-not-bind. A row with no generation rate leaves the
// reading unread too. A dense pool needs no acceptance.
func TestStepTokens_AnUnreadAcceptanceIsNoReading(t *testing.T) {
	on := BindingOptions{Decode: true, Scheduled: true, SpecTokens: 3}
	unread := scheduledPool(3, row(1000, 2048, 1), row(1000, 2048, -1)).BindingWith(8192, on)
	assert.Equal(t, StepBudgetUnknown, unread.Class)
	assert.Equal(t, StepBudgetAcceptanceUnread, unread.Reason)
	assert.Zero(t, unread.ScheduledTokens)

	over := scheduledPool(3, row(1000, 2048, 3.5)).BindingWith(8192, on)
	assert.Equal(t, StepBudgetAcceptanceUnread, over.Reason, "3.5 drafts a step over k = 3 is no count a step made")

	var s StepTokens
	rm, steps := decodeRow(1000, 2048, 1)
	rm.GenerationTokenRateKnown = false
	s.Add(steps, 1)
	s.AddScheduled(rm, 3, 1)
	got := s.BindingWith(8192, on)
	assert.Equal(t, StepBudgetUnknown, got.Class)
	assert.Equal(t, StepBudgetDecodeSteps, got.Reason, "no generation rate: the iteration reading's unknown")

	dense := scheduledPool(0, row(1000, 8192, -1)).BindingWith(8192, BindingOptions{Decode: true, Scheduled: true})
	assert.Equal(t, StepBudgetBinds, dense.Class, "a dense decode at 8192 requests a step binds with no counter")
}

// The reading is a decode pool's only: on an aggregated or prefill pool the
// option reads as before, and a decode pool that chunked prompts still binds
// on them whatever its steps scheduled. A pool that pooled nothing scheduled
// (a recording before the reading, or the switch off) reads as before.
func TestStepTokens_TheScheduledReadingIsTheDecodePoolsOnly(t *testing.T) {
	pool := scheduledPool(3, row(1000, 1024, 1))
	agg := pool.BindingWith(8192, BindingOptions{Scheduled: true, SpecTokens: 3})
	assert.Equal(t, pool.BindingWith(8192, BindingOptions{}), agg)

	chunked := fullPool(bindsHistogram(), nil)
	got := chunked.BindingWith(8192, BindingOptions{Decode: true, Scheduled: true, SpecTokens: 3})
	assert.Equal(t, StepBudgetBinds, got.Class)

	none := fullPool(stepHistogram(0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1000), nil)
	assert.Equal(t, none.BindingWith(8192, BindingOptions{Decode: true}),
		none.BindingWith(8192, BindingOptions{Decode: true, Scheduled: true, SpecTokens: 3}))
}

// A budget over the iterations' last bound (16384) leaves the bounds unable
// to place a step, but the scheduled mean still reads it: a decode pool at
// 20000 tokens a step of a 20000 budget binds, where it read too coarse.
func TestStepTokens_TheScheduledReadingPastTheLastBound(t *testing.T) {
	pool := scheduledPool(3, row(1000, 5000, 1))
	old := pool.BindingWith(20000, BindingOptions{Decode: true})
	assert.Equal(t, StepBudgetTooCoarse, old.Reason)
	got := pool.BindingWith(20000, BindingOptions{Decode: true, Scheduled: true, SpecTokens: 3})
	assert.Equal(t, StepBudgetBinds, got.Class)
	assert.InDelta(t, 1, got.ScheduledShare, 1e-12)
}
