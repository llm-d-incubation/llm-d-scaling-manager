package whatifapi

import (
	"slices"
	"time"
)

// settleHold is how long a role must run with every replica its scale
// target owns serving, at one count, before that count is the role's
// settled fleet (settledSeries). A rolling update can delete a group and
// create its replacement a cycle later, so a single cycle with nothing
// pending is not yet a fleet that settled.
const settleHold = 2 * time.Minute

// settledRole tracks one role's settled count over a series.
type settledRole struct {
	known   bool
	count   int
	runFrom time.Time
	runAt   int
	inRun   bool
}

// note reads one cycle of the role: serving pods and replicas asked for
// and not serving.
func (s *settledRole) note(at time.Time, serving, notServing int) {
	if notServing != 0 {
		s.inRun = false
		return
	}
	if !s.inRun || s.runAt != serving {
		s.inRun, s.runAt, s.runFrom = true, serving, at
	}
	if at.Sub(s.runFrom) >= settleHold {
		s.known, s.count = true, serving
	}
}

// settledState is each role's settled fleet at a cycle; a role is known
// once it has settled at all in the series before.
type settledState struct {
	fleet                     FleetCounts
	prefillKnown, decodeKnown bool
}

// settledSeries is, for each cycle of series by its time, the fleet each
// role last settled at: the serving count of the latest run of at least
// settleHold over which every replica the role's scale target owned was
// serving (no replica asked for and not serving). It is what the
// deployment runs when nothing is starting, read from the series alone:
// a rolling update takes groups out of serving and brings their
// replacements back minutes later, and through it the serving count reads
// below this one; a scale event moves this one once the new count holds.
func settledSeries(series []SeriesSample) map[time.Time]settledState {
	sorted := slices.Clone(series)
	slices.SortStableFunc(sorted, func(a, b SeriesSample) int { return a.At.Compare(b.At) })
	var p, d settledRole
	out := make(map[time.Time]settledState, len(sorted))
	for _, x := range sorted {
		p.note(x.At, x.Prefill, x.PrefillNotServing)
		d.note(x.At, x.Decode, x.DecodeNotServing)
		out[x.At] = settledState{fleet: FleetCounts{Prefill: p.count, Decode: d.count}, prefillKnown: p.known, decodeKnown: d.known}
	}
	return out
}

// settledOf is the bucket's settled fleet beside its Actual: each role's
// settled count at the bucket's last cycle (settledSeries), capped at the
// most the role asked for at any of the bucket's cycles (serving and not
// serving), never below Actual, a role not yet settled read at Actual; nil
// unless some role's Actual is below it.
//
// The cap keeps the settled fleet one the deployment still asks for. A
// count that settled before a scale down, read through a rollout or a
// replica held Pending, priced a fleet nobody asked for; and with nothing
// pending, a fleet serving under its last settled count was scaled down or
// lost a replica, not in a rolling update: on a live window the last
// bucket served 9 decode of 9 asked and read 9 of a settled 10. The most
// over the bucket, not its last cycle, so that a group deleted a cycle
// before its replacement is created does not read as a scale down.
func settledOf(states map[time.Time]settledState, samples []SeriesSample, actual FleetCounts) *FleetCounts {
	if len(samples) == 0 {
		return nil
	}
	last := samples[0].At
	var asked FleetCounts
	for _, x := range samples {
		if x.At.After(last) {
			last = x.At
		}
		asked.Prefill = max(asked.Prefill, x.Prefill+x.PrefillNotServing)
		asked.Decode = max(asked.Decode, x.Decode+x.DecodeNotServing)
	}
	st, ok := states[last]
	if !ok {
		return nil
	}
	out := actual
	if st.prefillKnown {
		out.Prefill = max(out.Prefill, min(st.fleet.Prefill, asked.Prefill))
	}
	if st.decodeKnown {
		out.Decode = max(out.Decode, min(st.fleet.Decode, asked.Decode))
	}
	if out == actual {
		return nil
	}
	return &out
}
