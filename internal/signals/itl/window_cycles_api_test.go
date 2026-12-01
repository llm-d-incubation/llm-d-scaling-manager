package itl

import (
	"fmt"
	"testing"
	"time"
)

// A window bounded by cycles keeps its latest cycles whole, however many
// readings each holds, and a reading no newer than the newest joins its
// cycle.
func TestCycleWindow_KeepsTheLatestCyclesWhole(t *testing.T) {
	w := NewCycleWindow(3, 5, time.Hour, DefaultMinSamples, DefaultMinKSpread, 0, 1)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for c := range 5 {
		for i := range c + 1 {
			w.Add(0.2+0.01*float64(i), 0.02, t0.Add(time.Duration(c)*time.Minute))
		}
	}
	// Cycles 2, 3 and 4: 3 + 4 + 5 readings.
	if w.Len() != 12 {
		t.Fatalf("held %d readings, want 12 (the latest three cycles)", w.Len())
	}
	if first := w.Observations()[0].Timestamp; !first.Equal(t0.Add(2 * time.Minute)) {
		t.Errorf("oldest reading at %v, want cycle 2's", first)
	}
	// More than perCycle in one cycle: the memory bound evicts the oldest.
	for range 10 {
		w.Add(0.3, 0.02, t0.Add(5*time.Minute))
	}
	if w.Len() != 15 {
		t.Errorf("held %d readings, want the bound cycles * perCycle = 15", w.Len())
	}
	// A window bounded by readings alone is unchanged: the newest maxSize.
	r := NewWindow(4, time.Hour, DefaultMinSamples, DefaultMinKSpread, 0, 1)
	for c := range 3 {
		r.Add(0.3, 0.02, t0.Add(time.Duration(c)*time.Minute))
		r.Add(0.4, 0.02, t0.Add(time.Duration(c)*time.Minute))
	}
	if r.Len() != 4 {
		t.Errorf("a window of 4 readings holds %d", r.Len())
	}
}

// A cycle offering more readings than the window takes from one is thinned to
// that many, spread across its pods, the same way for the same cycle whatever
// the order of its rows, and over a few cycles every pod is read.
func TestThinCycle_SpreadsAcrossPodsAndRotates(t *testing.T) {
	mk := func(n int, reverse bool) []pendingReading {
		out := make([]pendingReading, n)
		for i := range n {
			j := i
			if reverse {
				j = n - 1 - i
			}
			out[i] = pendingReading{o: Observation{K: 0.4, ITLSec: 0.03, pod: fmt.Sprintf("p%02d", j)}}
		}
		return out
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if kept, thinned := thinCycle(mk(20, false), 20, t0); len(kept) != 20 || thinned != 0 {
		t.Fatalf("20 readings at a cap of 20: kept %d, thinned %d", len(kept), thinned)
	}
	read := map[string]bool{}
	for c := range 8 {
		now := t0.Add(time.Duration(c) * 15 * time.Second)
		kept, thinned := thinCycle(mk(44, false), 20, now)
		if len(kept) != 20 || thinned != 24 {
			t.Fatalf("cycle %d: kept %d, thinned %d, want 20 and 24", c, len(kept), thinned)
		}
		again, _ := thinCycle(mk(44, true), 20, now)
		seen := map[string]bool{}
		for i := range kept {
			if kept[i].o.pod != again[i].o.pod {
				t.Fatalf("cycle %d: row order changed the thinning (%s vs %s)", c, kept[i].o.pod, again[i].o.pod)
			}
			if seen[kept[i].o.pod] {
				t.Fatalf("cycle %d: pod %s kept twice", c, kept[i].o.pod)
			}
			seen[kept[i].o.pod] = true
			read[kept[i].o.pod] = true
		}
	}
	if len(read) != 44 {
		t.Errorf("over 8 cycles %d of 44 pods were read", len(read))
	}
}

// Observe counts a thinned reading once, under Thinned, and the rows still
// add up: every row the key considered is offered, thinned, or no reading.
func TestTracker_ThinnedRowsAreCountedOnce(t *testing.T) {
	tr := NewTracker()
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	r := tr.Observe("k", "v", largeFleet(44, 0.4, Model{A: 0.05, B: 0.009}, start), Admission{}, start)
	if r.Considered != 44 || r.Offered != DefaultReadingsPerCycle || r.Thinned != 44-DefaultReadingsPerCycle {
		t.Fatalf("considered %d, offered %d, thinned %d", r.Considered, r.Offered, r.Thinned)
	}
	if sum := r.NotReady + r.NoITL + r.NoK + r.AboveBand + r.BelowBand + r.Offered + r.Thinned; sum != r.Considered {
		t.Errorf("the counts add up to %d of %d rows", sum, r.Considered)
	}
	if got := r.Reasons()["thinned"]; got != int64(r.Thinned) {
		t.Errorf("reason thinned %d, want %d", got, r.Thinned)
	}
}
