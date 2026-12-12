package whatifapi

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A bucket whose pricing runs past its share of the plan budget is flagged
// and refused, and the plan answers every other bucket: one costly bucket
// does not cost the plan the rest. On the stub, every fleet of the middle
// bucket's 8000-token prompts takes 150 ms to price; the buckets either side
// price at once.
func TestDayPlanBucketPastItsShareIsFlagged(t *testing.T) {
	r := &stubResolver{onFleet: func(k Knobs) {
		if k.PromptTokens > 4000 {
			time.Sleep(150 * time.Millisecond)
		}
	}}
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	res.Series = slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 8000), shaped(t0.Add(10*time.Minute), 2, 1000))
	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	defer cancel()
	start := time.Now()
	p, err := DayPlan(ctx, res, DayPlanRequest{}, "schema-v3")
	took := time.Since(start)
	require.NoError(t, err, "the plan answers the buckets it priced")
	t.Logf("answered in %s of a 1.2 s budget", took)
	assert.Less(t, took, 1200*time.Millisecond)
	require.Len(t, p.Buckets, 3)
	for _, i := range []int{0, 2} {
		b := p.Buckets[i]
		assert.Equal(t, BucketSized, b.Status, "bucket %d", i)
		assert.NotNil(t, b.Needed, "bucket %d", i)
		assert.NotContains(t, b.Flags, FlagBucketBudgetExceeded, "bucket %d", i)
	}
	mid := p.Buckets[1]
	assert.Equal(t, BucketRefused, mid.Status)
	assert.Equal(t, DayVerdictRefused, mid.Verdict)
	assert.Contains(t, mid.Flags, FlagBucketBudgetExceeded)
	assert.Nil(t, mid.Needed)
	i := slices.IndexFunc(p.Refused, func(x DayRefusal) bool { return x.Term == termBudget })
	require.GreaterOrEqual(t, i, 0, "the budget's refusal is named: %+v", p.Refused)
	assert.Equal(t, ReasonPlanBudgetExceeded, p.Refused[i].Reason)
	assert.Equal(t, 1, p.Refused[i].Buckets)
	assert.True(t, p.partial, "a flagged plan is not one to cache")
	assert.Equal(t, 2, p.Summary.Counts.Sized)
}

// Buckets priced side by side share the budget by the rounds they take, not
// one by one. On the stub, 8 buckets of their own shapes each take 200 ms,
// 4 at a time, in a 1.2 s budget: split among the buckets, the first got
// 127 ms (1.14 s over 9 parts) and was refused in a plan that answered in
// about 0.4 s; split among the rounds, each gets 380 ms or more.
func TestDayPlanBucketsPricedAtOnceShareTheBudgetByRounds(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	var slept sync.Map
	r := &stubResolver{onFleet: func(k Knobs) {
		if _, done := slept.LoadOrStore(k.PromptTokens, true); !done {
			time.Sleep(200 * time.Millisecond)
		}
	}}
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	res.Series = nil
	for i := range 8 {
		res.Series = append(res.Series, shaped(t0.Add(time.Duration(i)*5*time.Minute), 2, float64(1000+100*i))...)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	defer cancel()
	start := time.Now()
	p, err := DayPlan(ctx, res, DayPlanRequest{}, "schema-v3")
	t.Logf("answered in %s of a 1.2 s budget", time.Since(start))
	require.NoError(t, err)
	require.Len(t, p.Buckets, 8)
	for _, b := range p.Buckets {
		assert.Equal(t, BucketSized, b.Status, "%s", b.Start)
		assert.NotContains(t, b.Flags, FlagBucketBudgetExceeded, "%s", b.Start)
	}
	assert.False(t, slices.ContainsFunc(p.Refused, func(x DayRefusal) bool { return x.Term == termBudget }), "%+v", p.Refused)
	assert.False(t, p.partial)
}

// A window's idle buckets take no share of the budget: they are never
// priced. Two buckets of their own shapes, 400 ms each, two hours apart
// with 23 buckets of no cycles between them, in a 1.2 s budget: counted
// among the parts left, the idle buckets cut the first bucket's share to
// about 90 ms (13 rounds) and it was refused; counting only the buckets
// that reach pricing, each has half the budget and both are sized.
func TestDayPlanIdleBucketsTakeNoShareOfTheBudget(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	var slept sync.Map
	r := &stubResolver{onFleet: func(k Knobs) {
		if _, done := slept.LoadOrStore(k.PromptTokens, true); !done {
			time.Sleep(400 * time.Millisecond)
		}
	}}
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	res.Series = slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(24*5*time.Minute), 2, 2000))
	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	defer cancel()
	start := time.Now()
	p, err := DayPlan(ctx, res, DayPlanRequest{}, "schema-v3")
	t.Logf("answered in %s of a 1.2 s budget", time.Since(start))
	require.NoError(t, err)
	require.Len(t, p.Buckets, 25)
	sized := 0
	for _, b := range p.Buckets {
		assert.NotContains(t, b.Flags, FlagBucketBudgetExceeded, "%s", b.Start)
		if b.Status == BucketSized {
			sized++
		}
	}
	assert.Equal(t, 2, sized)
	assert.False(t, slices.ContainsFunc(p.Refused, func(x DayRefusal) bool { return x.Term == termBudget }), "%+v", p.Refused)
	assert.False(t, p.partial)
}

// A plan with no deadline (the CLI's) is not shared out: every bucket is
// priced however long it takes.
func TestDayPlanWithNoDeadlineIsNotShared(t *testing.T) {
	r := &stubResolver{onFleet: func(k Knobs) {
		if k.PromptTokens > 4000 {
			time.Sleep(2 * time.Millisecond)
		}
	}}
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	res.Series = slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 8000))
	p, err := DayPlan(context.Background(), res, DayPlanRequest{}, "schema-v3")
	require.NoError(t, err)
	for _, b := range p.Buckets {
		assert.Equal(t, BucketSized, b.Status, "%s", b.Start)
	}
	assert.False(t, p.partial)
}

// A budget refusal names what the route's own request can trim: only a
// plan names the planner page's per-bucket view; a day plan names its step
// and window, and every route the server-side remedy.
func TestBudgetErrorAdviceFitsTheRoute(t *testing.T) {
	plan := BudgetError{Budget: 5 * time.Minute}.Error()
	assert.Contains(t, plan, `on the planner page, untick "Show if all traffic were bucket b"`)
	day := BudgetError{Budget: 5 * time.Minute, Advice: budgetDayPlanAdvice}.Error()
	assert.NotContains(t, day, "untick")
	assert.Contains(t, day, "ask with a longer step or over a shorter window, or run capacity-planner day-plan, which has no budget")
	win := BudgetError{Budget: 5 * time.Minute, Advice: budgetWindowAdvice}.Error()
	assert.NotContains(t, win, "untick")
	for _, m := range []string{plan, day, win} {
		assert.Contains(t, m, "plan budget of 5m0s")
		assert.Contains(t, m, "or start the server with a larger --plan-budget")
	}
}
