package prefill

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// V_P from the per-rank request-time law (Cycle.VPRankLaw).

// lawS0 and lawS1 are the law the tests' ranks run on: 0.4 s a request and
// 70 us a computed token.
const (
	lawS0 = 0.4
	lawS1 = 70e-6
)

// lawS is the law's time for a request of x computed tokens.
func lawS(x float64) float64 { return lawS0 + lawS1*x }

// rankAt is one engine's minute at x computed tokens a request and occ
// requests in prefill, its prefill time t: rate occ/t.
func rankAt(pod string, x, occ, t float64) domain.EngineReading {
	r := occ / t
	return domain.EngineReading{PodName: pod, EngineRanks: 1, RequestRate: r, RequestRateKnown: true,
		AvgPrefillTime: t, AvgPrefillTimeKnown: true, PrefillComputedTokenRate: r * x, PrefillComputedTokenRateKnown: true}
}

// quiet is an engine's minute at x on the law, at 0.3 requests in prefill.
func quiet(pod string, x float64) domain.EngineReading { return rankAt(pod, x, 0.3, lawS(x)) }

// busyAt is an engine's minute at x and two requests in prefill, serving
// u times what the law allows: rate u/S(x), its prefill time 2/rate.
func busyAt(pod string, x, u float64) domain.EngineReading {
	r := u / lawS(x)
	return rankAt(pod, x, 2, 2/r)
}

// groupRow is an LWS group's row of len(engines) engines, never queued,
// its own figures their sums and means as the collector merges them.
func groupRow(engines ...domain.EngineReading) domain.ReplicaMetrics {
	rm := base("g-0")
	rm.EngineRanks = len(engines)
	rm.GroupEngines = engines
	var t float64
	for _, e := range engines {
		rm.RequestRate += e.RequestRate
		rm.PrefillComputedTokenRate += e.PrefillComputedTokenRate
		t += e.AvgPrefillTime
	}
	rm.AvgPrefillTime, rm.AvgPrefillTimeKnown = t/float64(len(engines)), true
	rm.AvgServiceTime, rm.AvgTTFT = rm.AvgPrefillTime, rm.AvgPrefillTime+0.05
	return rm
}

// soloRow is a single-rank pod's row with no engines of its own: the row is
// its one rank's reading.
func soloRow(e domain.EngineReading) domain.ReplicaMetrics {
	rm := base("p-0")
	rm.RequestRate, rm.PrefillComputedTokenRate = e.RequestRate, e.PrefillComputedTokenRate
	rm.AvgPrefillTime, rm.AvgPrefillTimeKnown = e.AvgPrefillTime, true
	rm.AvgServiceTime, rm.AvgTTFT = e.AvgPrefillTime, e.AvgPrefillTime+0.05
	return rm
}

// prompt is minute i's computed prompt, cycling 1000 to 4000.
func prompt(i int) float64 { return float64(1000 * (1 + i%4)) }

// lawCycles is the rows in order, one cycle each, the switch set to on.
func lawCycles(on bool, rows ...domain.ReplicaMetrics) []Cycle {
	out := make([]Cycle, len(rows))
	for i, rm := range rows {
		out[i] = cycle(t0.Add(minute*time.Duration(i)), rm)
		out[i].VPRankLaw = on
	}
	return out
}

// quietSolo is n quiet minutes of a single-rank pod, prompts cycling.
func quietSolo(n int) []domain.ReplicaMetrics {
	out := make([]domain.ReplicaMetrics, n)
	for i := range out {
		out[i] = soloRow(quiet("p-0", prompt(i)))
	}
	return out
}

// weightedPrompt is the request-weighted mean of the quiet minutes'
// prompts, the rate at each 0.3/S(x).
func weightedPrompt(n int) float64 {
	var num, den float64
	for i := range n {
		r := 0.3 / lawS(prompt(i))
		num += r * prompt(i)
		den += r
	}
	return num / den
}

// A fleet that never queued gets V_P from the law, ranks * I / S(I) at the
// request-weighted mean prompt I, s0 kept per request: not a bound, and
// unconfirmed with no busy minute. Off, V_P is refused for want of a queue.
func TestRankLaw_FillsAFleetThatNeverQueued(t *testing.T) {
	rows := quietSolo(40)
	est := run(NewObserver(), lawCycles(true, rows...)...)
	require.Empty(t, est.VPRefused, "%+v", est)
	assert.Equal(t, SourceRankLaw, est.VPSource)
	i := weightedPrompt(40)
	assert.InDelta(t, i/lawS(i), est.VP, 1e-6)
	assert.InDelta(t, i, est.VPPromptTokens, 1e-6)
	assert.False(t, est.VPLowerBound)
	assert.False(t, est.VPRankLawConfirmed, "no busy minute: the plateau is not seen")
	assert.InDelta(t, lawS0, est.VPRankLawS0, 1e-9)
	assert.InDelta(t, lawS1, est.VPRankLawSlope, 1e-12)
	assert.Equal(t, 40, est.VPRankLawMinutes)
	assert.Equal(t, 40, est.VPSamples)
	assert.InDelta(t, lawS0, est.VPRequestSeconds, 1e-9, "s0 over the pod's one rank")

	off := run(NewObserver(), lawCycles(false, rows...)...)
	assert.Equal(t, NoPrefillCapacity, off.VPRefused)
	assert.Zero(t, off.VPRankLaw, "off, the law is not read")
	assert.Zero(t, off.VPRequestSeconds)
	assert.Empty(t, off.VPRankLawRefused)
}

// An LWS group's row is read engine by engine: each engine a rank, its own
// prompt and time, so four engines a minute give four readings and the row's
// V_P is four ranks' at the mean prompt, s0/4 pod-seconds a request on it.
// The group's own row, its engines' mean time against their summed rate,
// is not a reading.
func TestRankLaw_ReadsEachEngineOfAGroup(t *testing.T) {
	rows := make([]domain.ReplicaMetrics, 10)
	for i := range rows {
		rows[i] = groupRow(quiet("g-0-a", 1000), quiet("g-0-b", 2000), quiet("g-0-c", 3000), quiet("g-0-d", 4000))
	}
	est := run(NewObserver(), lawCycles(true, rows...)...)
	require.Empty(t, est.VPRefused, "%+v", est)
	assert.Equal(t, SourceRankLaw, est.VPSource)
	assert.Equal(t, 40, est.VPRankLawMinutes, "ten minutes of four engines")
	assert.InDelta(t, lawS0, est.VPRankLawS0, 1e-9)
	assert.InDelta(t, lawS1, est.VPRankLawSlope, 1e-12)
	i := weightedPrompt(4)
	assert.InDelta(t, 4*i/lawS(i), est.VP, 1e-6)
	assert.InDelta(t, lawS0/4, est.VPRequestSeconds, 1e-9)
}

// A minute at or over RankLawMaxOccupancy is not a request's own time: its
// prefill time, stretched by the requests it overlapped, is left out of the
// fit, which reads the quiet minutes' law exactly.
func TestRankLaw_BusyMinutesDoNotEnterTheFit(t *testing.T) {
	rows := quietSolo(40)
	for i := range 20 {
		x := prompt(i)
		rows = append(rows, soloRow(rankAt("p-0", x, 1.0, 2*lawS(x))))
	}
	est := run(NewObserver(), lawCycles(true, rows...)...)
	require.Empty(t, est.VPRankLawRefused, "%+v", est)
	assert.InDelta(t, lawS0, est.VPRankLawS0, 1e-9)
	assert.InDelta(t, lawS1, est.VPRankLawSlope, 1e-12)
	assert.Equal(t, 40, est.VPRankLawMinutes)
	assert.Zero(t, est.VPRankLawBusyMinutes, "1.0 in prefill is neither quiet nor busy")
}

// withBusy is quietSolo(40) then n busy minutes serving u times the law.
func withBusy(n int, u float64) []domain.ReplicaMetrics {
	rows := quietSolo(40)
	for i := range n {
		rows = append(rows, soloRow(busyAt("p-0", prompt(i), u)))
	}
	return rows
}

// Busy rank-minutes confirm the law where they serve about what it allows,
// and make it a lower bound where they serve more (LawBelowPlateau); with
// fewer than MinRankLawPlateauMinutes it stays unconfirmed.
func TestRankLaw_PlateauConfirmsOrBounds(t *testing.T) {
	for _, c := range []struct {
		n         int
		u         float64
		confirmed bool
		bound     bool
	}{
		{MinRankLawPlateauMinutes, 1.0, true, false},
		{MinRankLawPlateauMinutes, RankLawMinUtilization + 1e-6, true, false},
		{MinRankLawPlateauMinutes, RankLawMaxUtilization - 1e-6, true, false},
		{MinRankLawPlateauMinutes, 1.6, false, true},
		{MinRankLawPlateauMinutes - 1, 1.6, false, false},
	} {
		name := fmt.Sprintf("%d busy minutes at u %.2f", c.n, c.u)
		est := run(NewObserver(), lawCycles(true, withBusy(c.n, c.u)...)...)
		require.Empty(t, est.VPRefused, "%s: %+v", name, est)
		assert.Equal(t, SourceRankLaw, est.VPSource, name)
		assert.Equal(t, c.n, est.VPRankLawBusyMinutes, name)
		assert.Equal(t, c.confirmed, est.VPRankLawConfirmed, name)
		assert.Equal(t, c.bound, est.VPLowerBound, name)
		if c.bound {
			assert.Equal(t, LawBelowPlateau, est.VPLowerBoundReason, name)
		}
		if c.n >= MinRankLawPlateauMinutes {
			assert.InDelta(t, c.u, est.VPRankLawUtilization, 1e-9, name)
		} else {
			assert.Zero(t, est.VPRankLawUtilization, name)
		}
	}
}

// Busy ranks that serve under RankLawMinUtilization of the law say it
// over-reads their capacity: it is refused (PlateauBelowLaw) and V_P stays
// refused for want of a queue.
func TestRankLaw_RefusesALawBusyRanksDoNotReach(t *testing.T) {
	est := run(NewObserver(), lawCycles(true, withBusy(MinRankLawPlateauMinutes, 0.5)...)...)
	assert.Equal(t, PlateauBelowLaw, est.VPRankLawRefused)
	assert.Equal(t, NoPrefillCapacity, est.VPRefused)
	assert.Zero(t, est.VPRankLaw)
	assert.Zero(t, est.VPRequestSeconds)
}

// Under MinTimingMinutes quiet rank-minutes, or prompts that do not spread,
// there is no law: V_P stays as it was.
func TestRankLaw_AbstainsWithTooFewMinutes(t *testing.T) {
	est := run(NewObserver(), lawCycles(true, quietSolo(MinTimingMinutes-1)...)...)
	assert.Equal(t, TooFewLowLoadMinutes, est.VPRankLawRefused)
	assert.Equal(t, NoPrefillCapacity, est.VPRefused)
	assert.Equal(t, MinTimingMinutes-1, est.VPRankLawMinutes)

	flat := make([]domain.ReplicaMetrics, 40)
	for i := range flat {
		flat[i] = soloRow(quiet("p-0", 2000+float64(i%2)))
	}
	est = run(NewObserver(), lawCycles(true, flat...)...)
	assert.Equal(t, NoPromptSpread, est.VPRankLawRefused)
	assert.Equal(t, NoPrefillCapacity, est.VPRefused)
}

// lawWithTail is the quiet minutes, the switch on, then the tail cycles
// after them, each a minute apart.
func lawWithTail(tail ...Cycle) []Cycle {
	cycles := lawCycles(true, quietSolo(40)...)
	for i, c := range tail {
		c.Now, c.VPRankLaw = t0.Add(minute*time.Duration(40+i)), true
		cycles = append(cycles, c)
	}
	return cycles
}

// A V_P that is not a bound stands: busy minutes of a single-rank pod win
// over the law, which is still recorded.
func TestRankLaw_AVPNotABoundStands(t *testing.T) {
	tail := make([]Cycle, 6)
	for i := range tail {
		tail[i] = cycle(time.Time{}, queued("p-0", 9000, 2))
		tail[i].QueueMin = map[string]float64{"p-0": 1}
	}
	est := run(NewObserver(), lawWithTail(tail...)...)
	require.Equal(t, SourceBusyMinutes, est.VPSource, "%+v", est)
	assert.False(t, est.VPLowerBound)
	assert.InDelta(t, 9000.0, est.VP, 1e-6)
	i := weightedPrompt(40)
	assert.InDelta(t, i/lawS(i), est.VPRankLaw, 1e-6, "recorded beside it")
	assert.Zero(t, est.VPRequestSeconds, "a law recorded but not taken splits nothing")
}

// A lower bound under the law gives way to it; one above it stands, the
// law recorded beside it: the true V_P is at or above the bound.
func TestRankLaw_ALowerBoundAboveItStands(t *testing.T) {
	i := weightedPrompt(40)
	law := i / lawS(i)
	at := func(peak float64) Estimate {
		tail := make([]Cycle, PeakRun)
		for k := range tail {
			tail[k] = cycle(time.Time{}, queued("p-0", peak, 2))
		}
		return run(NewObserver(), lawWithTail(tail...)...)
	}
	under := at(law / 2)
	assert.Equal(t, SourceRankLaw, under.VPSource, "%+v", under)
	assert.False(t, under.VPLowerBound)
	assert.InDelta(t, law, under.VP, 1e-6)
	assert.InDelta(t, lawS0, under.VPRequestSeconds, 1e-9)

	above := at(law * 2)
	assert.Equal(t, SourcePeakUnderQueue, above.VPSource, "%+v", above)
	assert.True(t, above.VPLowerBound)
	assert.InDelta(t, law*2, above.VP, 1e-6)
	assert.InDelta(t, law, above.VPRankLaw, 1e-6, "recorded beside it")
	assert.Zero(t, above.VPRequestSeconds)
}

// A lower bound is compared with the law at its own prompt: a peak read on
// 8000-token prompts, above the law's V_P at the fleet's mean prompt but
// under the law at 8000 tokens, is consistent with the law, which fills;
// one over the law at 8000 tokens stands.
func TestRankLaw_ABoundIsComparedAtItsOwnPrompt(t *testing.T) {
	i := weightedPrompt(40)
	law := i / lawS(i)
	long := 8000 / lawS(8000)
	require.Greater(t, long, 1.5*law)
	at := func(peak float64) Estimate {
		tail := make([]Cycle, PeakRun)
		for k := range tail {
			rm := queued("p-0", peak, 2)
			rm.RequestRate = peak / 8000
			tail[k] = cycle(time.Time{}, rm)
		}
		return run(NewObserver(), lawWithTail(tail...)...)
	}
	fills := at(1.4 * law)
	assert.Equal(t, SourceRankLaw, fills.VPSource, "%+v", fills)
	assert.InDelta(t, law, fills.VP, 1e-6, "V_P at the law's own prompt")
	stands := at(1.1 * long)
	assert.Equal(t, SourcePeakUnderQueue, stands.VPSource, "%+v", stands)
	assert.True(t, stands.VPLowerBound)
}
