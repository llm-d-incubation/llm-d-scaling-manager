package itl

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// mainKeep and mainPrune are the below-band bookkeeping as the tracker did it
// before Evidence (keepBelowBand, pruneBelowBand at main 8577fa79), kept here
// as the reference Evidence must reproduce reading for reading.
func mainKeep(xs []Observation, x Observation) []Observation {
	xs = append(xs, x)
	if len(xs) > BelowBandWindow {
		xs = xs[len(xs)-BelowBandWindow:]
	}
	return xs
}

func mainPrune(xs []Observation, now time.Time) []Observation {
	return slices.DeleteFunc(xs, func(o Observation) bool { return now.Sub(o.Timestamp) > DefaultObservationMaxAge })
}

// evidenceRun offers n readings below the band to an Evidence and to the
// reference, pruning both every pruneEvery readings (never at 0), and
// reports the first cycle their readings, floors or floors by count part.
func evidenceRun(t *testing.T, seed uint64, n, pruneEvery int) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 1))
	start := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	var ev Evidence
	var ref []Observation
	var refSeq []float64
	now := start
	for i := range n {
		// Irregular steps, so a prune drops a varying number at once.
		now = now.Add(time.Duration(5+rng.IntN(40)) * time.Second)
		o := Observation{K: 0.01 + 0.13*rng.Float64(), ITLSec: 0.008 + 0.004*rng.Float64(), Timestamp: now, pod: "p"}
		seq := math.Ldexp(1+rng.Float64(), rng.IntN(6))
		ev.KeepBelowBand(o, seq)
		ref = mainKeep(ref, o)
		refSeq = append(refSeq, seq)
		if len(refSeq) > BelowBandWindow {
			refSeq = refSeq[len(refSeq)-BelowBandWindow:]
		}
		if pruneEvery > 0 && i%pruneEvery == 0 {
			// The reference's sequences are pruned by the same rule,
			// index for index with its readings.
			keep := refSeq[:0]
			for j, r := range ref {
				if now.Sub(r.Timestamp) <= DefaultObservationMaxAge {
					keep = append(keep, refSeq[j])
				}
			}
			refSeq = keep
			ref = mainPrune(ref, now)
			ev.PruneBelowBand(now)
		}
		if got, _ := ev.BelowBand(); !slices.Equal(got, ref) {
			t.Fatalf("seed %d cycle %d: %d readings, want main's %d", seed, i, len(got), len(ref))
		}
		for _, lo := range []float64{0.05, 0.10, DefaultMinObservableK, math.Inf(1)} {
			gp, gok := ev.BelowBandPoint(lo)
			wp, wok := belowBandPoint(ref, lo)
			if gp != wp || gok != wok {
				t.Fatalf("seed %d cycle %d lo %g: floor %+v %v, want main's %+v %v", seed, i, lo, gp, gok, wp, wok)
			}
		}
		gl, gm := ev.BelowBandByCount()
		wl, wm := BelowBandByCount(ref, refSeq)
		if gl != wl || gm != wm {
			t.Fatalf("seed %d cycle %d: by count %g %+v, want %g %+v", seed, i, gl, gm, wl, wm)
		}
	}
}

// Evidence keeps, ages out and reads the readings below the band exactly as
// the tracker and the capacity planner each did before it: the same
// readings, the same floor at every band bottom, the same floor by count.
// The pruned runs reach the age limit; the unpruned ones, as the capacity
// planner keeps them, reach the BelowBandWindow cap.
func TestEvidence_ReadsAsMainDid(t *testing.T) {
	for seed := range uint64(20) {
		evidenceRun(t, seed, 3*BelowBandWindow, 7)
		evidenceRun(t, seed, 3*BelowBandWindow, 0)
	}
}

// A prune keeps each reading's sequences with it: the floor by count after a
// prune is the one read from the surviving readings and their own counts.
func TestEvidence_PruneKeepsSequencesWithTheirReadings(t *testing.T) {
	start := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	var ev Evidence
	// Old readings at 1 sequence and a high ITL; new ones at 4 and 16
	// sequences, low and lower. A prune that dropped the old readings but
	// not their counts would pair the new ITLs with the count 1.
	for i := range 20 {
		ev.KeepBelowBand(Observation{K: 0.05, ITLSec: 0.020, Timestamp: start.Add(time.Duration(i) * time.Second)}, 1)
	}
	later := start.Add(DefaultObservationMaxAge + time.Minute)
	for i := range 20 {
		ev.KeepBelowBand(Observation{K: 0.05, ITLSec: 0.010, Timestamp: later.Add(time.Duration(i) * time.Second)}, 4)
		ev.KeepBelowBand(Observation{K: 0.05, ITLSec: 0.012, Timestamp: later.Add(time.Duration(i) * time.Second)}, 16)
	}
	ev.PruneBelowBand(later.Add(time.Minute))
	if got, _ := ev.BelowBand(); len(got) != 40 {
		t.Fatalf("premise: %d readings kept, want the 40 new ones", len(got))
	}
	least, byCount := ev.BelowBandByCount()
	if least != 4 {
		t.Errorf("fewest sequences %g, want 4: a pruned reading's count survived it", least)
	}
	// Floors 10 ms at 4 sequences and 12 ms at 16: slope 2 ms over 12.
	if want := 0.002 / 12; math.Abs(byCount.A-want) > 1e-12 {
		t.Errorf("floor by count %+v, want slope %g", byCount, want)
	}
}

// A nil Evidence, a key that kept nothing, reads no floor.
func TestEvidence_NilReadsNoFloor(t *testing.T) {
	var ev *Evidence
	if _, ok := ev.BelowBandPoint(math.Inf(1)); ok {
		t.Error("a floor from no evidence")
	}
	if least, m := ev.BelowBandByCount(); least != 0 || m != (Model{}) {
		t.Errorf("by count %g %+v from no evidence", least, m)
	}
	if readings, sequences := ev.BelowBand(); readings != nil || sequences != nil {
		t.Error("readings from no evidence")
	}
}
