package whatifapi

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// live1600Runs is the recording live-1600 (15:45:30 to 17:03:15 UTC, one
// cycle each 15 s) cycle by cycle, run-length coded: how many cycles, then
// the serving prefill, prefill asked for and not serving, serving decode
// and decode asked for and not serving, as learnreplay counts them (Ready
// rows; CurrentReplicas less those). The fleet is 5 prefill and 10 decode;
// three rolling updates (revision de511948 to f154ed7a, pod names) take
// groups out of serving and bring their replacements back 7 to 10 minutes
// later, with a surge of up to 2 decode groups.
var live1600Runs = [][5]int{
	{65, 5, 0, 10, 0}, // 15:45:30
	{4, 5, 1, 10, 2},  // 16:01:45
	{8, 4, 1, 10, 2},  // 16:02:45
	{3, 4, 1, 9, 2},   // 16:04:45
	{1, 4, 1, 8, 3},   // 16:05:30
	{7, 4, 1, 8, 2},   // 16:05:45
	{1, 4, 2, 8, 2},   // 16:07:30
	{3, 4, 1, 8, 2},   // 16:07:45
	{1, 4, 1, 8, 4},   // 16:08:30
	{15, 4, 1, 8, 2},  // 16:08:45
	{8, 5, 0, 8, 2},   // 16:12:30
	{8, 5, 0, 9, 1},   // 16:14:30
	{32, 5, 0, 10, 0}, // 16:16:30
	{12, 4, 1, 10, 2}, // 16:24:30
	{32, 4, 1, 8, 2},  // 16:27:30
	{12, 5, 0, 9, 2},  // 16:35:30
	{1, 5, 0, 10, 1},  // 16:38:30
	{19, 5, 0, 9, 1},  // 16:38:45
	{24, 5, 0, 10, 0}, // 16:43:30
	{4, 5, 1, 10, 1},  // 16:49:30
	{8, 4, 1, 10, 1},  // 16:50:30
	{1, 4, 1, 9, 1},   // 16:52:30
	{31, 4, 1, 8, 1},  // 16:52:45
	{4, 5, 0, 8, 1},   // 17:00:30
	{8, 5, 0, 9, 0},   // 17:01:30
}

// live1600Series is live1600Runs as a series at a steady rate and shape.
func live1600Series() []SeriesSample {
	t := time.Date(2026, 12, 12, 15, 45, 30, 0, time.UTC)
	var out []SeriesSample
	for _, r := range live1600Runs {
		for range r[0] {
			out = append(out, SeriesSample{At: t, Rate: 2, RateKnown: true, Prefill: r[1], PrefillNotServing: r[2],
				Decode: r[3], DecodeNotServing: r[4], PromptTokens: 1000, OutputTokens: 200, HasShape: true})
			t = t.Add(15 * time.Second)
		}
	}
	return out
}

// On live-1600 the serving count moves with the rolling updates: 5/10,
// 4/10, 4/8, 5/8, 5/9, ... and at the live point, 16:55, 4/8. That is what
// served, so Actual keeps it. Beside it every bucket now says the fleet
// the deployment settles at, 5/10, capped at what each role asked for in
// the bucket (serving and not serving), wherever it served fewer, flagged
// BelowSettled: no bucket's Running differs from the fleet without the
// plan saying why, and the surge (10 serving, 2 starting) is not read as
// a fleet of 12. From 16:52:45 the decode role asked for 9 groups (8
// serving, 1 starting, then 9 serving), so the live point's settled fleet
// is 5/9, and the last bucket, 9 of 9 serving, has none.
func TestDayPlanSaysTheSettledFleetThroughARollout(t *testing.T) {
	res, err := (&stubResolver{}).Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	res.Series = live1600Series()
	require.Len(t, res.Series, 312, "the recording's cycles")
	p, err := DayPlan(t.Context(), res, DayPlanRequest{}, "schema-v3")
	require.NoError(t, err)
	require.Len(t, p.Buckets, 16, "15:45 to 17:00")

	fleet := FleetCounts{Prefill: 5, Decode: 10}
	running := make([]string, 0, len(p.Buckets))
	below := 0
	last := p.Buckets[len(p.Buckets)-1]
	for _, b := range p.Buckets {
		require.NotNil(t, b.Actual, "%s", b.Start)
		running = append(running, fmt.Sprintf("%d/%d", b.Actual.Prefill, b.Actual.Decode))
		at := *b.Actual
		if b.Settled != nil {
			at = *b.Settled
			below++
			assert.Contains(t, b.Flags, FlagBelowSettled, "%s", b.Start)
		} else {
			assert.NotContains(t, b.Flags, FlagBelowSettled, "%s", b.Start)
		}
		// What each role asked for in the bucket, at most.
		var asked FleetCounts
		for _, x := range res.Series {
			if !x.At.Before(b.Start) && x.At.Before(b.Start.Add(5*time.Minute)) {
				asked.Prefill = max(asked.Prefill, x.Prefill+x.PrefillNotServing)
				asked.Decode = max(asked.Decode, x.Decode+x.DecodeNotServing)
			}
		}
		want := FleetCounts{Prefill: max(b.Actual.Prefill, min(fleet.Prefill, asked.Prefill)), Decode: max(b.Actual.Decode, min(fleet.Decode, asked.Decode))}
		assert.Equal(t, want, at, "%s: the fleet the deployment settles at, capped at what it asked for", b.Start.Format("15:04"))
	}
	slices.Sort(running)
	assert.Greater(t, len(slices.Compact(running)), 1, "the serving count does move: the rollouts are real")
	assert.Positive(t, below)

	live := p.Buckets[14]
	require.Equal(t, "16:55", live.Start.Format("15:04"))
	assert.Equal(t, &FleetCounts{Prefill: 4, Decode: 8}, live.Actual, "what served at the live point")
	assert.Equal(t, &FleetCounts{Prefill: 5, Decode: 9}, live.Settled, "9 decode groups asked at the live point")
	assert.Equal(t, &fleet, p.Buckets[9].Settled, "16:30: 8 decode serving and 2 starting")
	surge := p.Buckets[3]
	require.Equal(t, "16:00", surge.Start.Format("15:04"))
	assert.Nil(t, surge.Settled, "10 decode serving and 2 starting is the fleet plus a surge, not below it")
	assert.True(t, hasNote(p.Notes, "fewer replicas served than the fleet last settled at"), "%q", p.Notes)

	// At 17:00 the fleet served 5/9 with nothing asked for and not
	// serving: 9 decode asked, so no settled 10 beside it, and it is not
	// called a rolling update. The parent read "5/9 of a settled 5/10".
	require.Equal(t, "17:00", last.Start.Format("15:04"))
	assert.Equal(t, &FleetCounts{Prefill: 5, Decode: 9}, last.Actual)
	assert.Nil(t, last.NotServing, "nothing pending at 17:00")
	assert.Nil(t, last.Settled, "9 decode asked: the settled fleet is capped at what is asked for")
	assert.NotContains(t, last.Flags, FlagBelowSettled)
}

// A role's settled count needs two minutes with nothing pending: a group
// deleted and recreated a cycle later (pending 0 for one cycle at 9) does
// not move it, a scale down that holds does, and a series that starts
// mid-rollout has none until the fleet settles.
func TestSettledSeries(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)
	var s []SeriesSample
	add := func(n, decode, not int) {
		for range n {
			s = append(s, SeriesSample{At: t0.Add(time.Duration(len(s)) * 15 * time.Second), Decode: decode, DecodeNotServing: not})
		}
	}
	add(4, 8, 2)   // starts mid-rollout: none known
	add(12, 10, 0) // settles at 10 (after 2 minutes)
	add(4, 8, 2)   // rollout
	add(1, 9, 0)   // one cycle at 9 with nothing pending
	add(4, 8, 2)   // rollout continues
	add(12, 8, 0)  // scale down to 8 holds
	st := settledSeries(s)
	at := func(i int) settledState { return st[s[i].At] }
	assert.False(t, at(3).decodeKnown, "mid-rollout start: nothing settled yet")
	assert.False(t, at(11).decodeKnown, "1m45s at 10 is not yet settled")
	assert.True(t, at(12).decodeKnown)
	assert.Equal(t, 10, at(12).fleet.Decode)
	assert.Equal(t, 10, at(20).fleet.Decode, "a single cycle at 9 with nothing pending does not settle")
	assert.Equal(t, 10, at(24).fleet.Decode)
	assert.Equal(t, 8, at(len(s)-1).fleet.Decode, "a scale down that holds two minutes settles")

	// settledOf gives a bucket's settled fleet only where Actual is below it.
	assert.Equal(t, &FleetCounts{Decode: 10}, settledOf(st, s[16:20], FleetCounts{Decode: 8}))
	assert.Nil(t, settledOf(st, s[4:16], FleetCounts{Decode: 10}))
	assert.Nil(t, settledOf(st, s[:4], FleetCounts{Decode: 8}), "none known")
	assert.Nil(t, settledOf(st, nil, FleetCounts{}))

	// The settled count is capped at what the role asks for at the
	// bucket's last cycle: scaled down to 6 in the middle of a rollout (5
	// serving, 1 starting), the settled 10 reads 6; with a replica held
	// Pending for good after a scale down to 6, the same; with nothing
	// pending, a fleet serving 9 of 9 asked has no settled 10 beside it.
	var r []SeriesSample
	add2 := func(n, decode, not int) {
		for range n {
			r = append(r, SeriesSample{At: t0.Add(time.Duration(len(r)) * 15 * time.Second), Decode: decode, DecodeNotServing: not})
		}
	}
	add2(12, 10, 0) // settles at 10
	add2(4, 8, 2)   // rollout
	add2(4, 5, 1)   // scaled down to 6 mid-rollout
	add2(40, 5, 1)  // one replica Pending for good
	add2(4, 9, 0)   // nothing pending, 9 of 9
	st2 := settledSeries(r)
	assert.Equal(t, &FleetCounts{Decode: 10}, settledOf(st2, r[12:16], FleetCounts{Decode: 8}), "a rollout at the settled 10")
	assert.Equal(t, &FleetCounts{Decode: 6}, settledOf(st2, r[16:20], FleetCounts{Decode: 5}), "scaled down to 6 mid-rollout")
	assert.Equal(t, &FleetCounts{Decode: 6}, settledOf(st2, r[56:60], FleetCounts{Decode: 5}), "Pending for good after the scale down")
	assert.Nil(t, settledOf(st2, r[60:], FleetCounts{Decode: 9}), "9 served of 9 asked")
}
