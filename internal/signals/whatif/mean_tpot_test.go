package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// MeanTPOT is the mean SLOAtReplicas prices, bit for bit: on the 0.6B
// warm-up's first fold, at the rate of each step it judged (held to the
// floor kept by count, at under one sequence a replica), at the rates of a
// sweep across the band, and with the floor read as one number, as no floor
// and with a burst of arrivals. The controller's slo analyzer publishes its
// TPOT mean through it (slo.SwitchTPOTBelowBand), so the two read one mean.
func TestMeanTPOT_IsTheMeanSLOAtReplicasPrices(t *testing.T) {
	check := func(name string, d Decode, rate float64) {
		t.Helper()
		a := mustAnswer(t, SLOAtReplicas(d, ReplicasQuery{Rate: rate}).MeanTPOT)
		if got := d.MeanTPOT(a.Basis.Fill); got != a.Value {
			t.Errorf("%s at %g r/s: MeanTPOT %v, SLOAtReplicas %v", name, rate, got, a.Value)
		}
	}
	for _, s := range zeroSixBFold1Steps {
		check(s.at, zeroSixBFold1(s.in+s.out, s.out), s.rate)
	}
	base := zeroSixBFold1(2000, 400)
	knee := mustAnswer(t, KneeRate(base)).Value
	variants := map[string]func(Decode) Decode{
		"by count":       func(d Decode) Decode { return d },
		"one number":     func(d Decode) Decode { d.BelowBand.LeastSequences = 0; return d },
		"no floor":       func(d Decode) Decode { d.BelowBand = BelowBand{Read: true}; return d },
		"not read":       func(d Decode) Decode { d.BelowBand = BelowBand{}; return d },
		"a burst, Ca2 4": func(d Decode) Decode { d.ArrivalCV2 = 4; return d },
	}
	for name, edit := range variants {
		for i := 1; i < 20; i++ {
			check(name, edit(base), knee*float64(i)/20)
		}
	}
}

// BelowBandOf reads the floor below the band from an Evidence as the
// capacity planner's replay states it: read, the floor at no bottom, the
// fewest sequences and the floor kept by them; a nil Evidence, or too few
// readings, reads no floor (LeastITL 0), still read.
func TestBelowBandOf_TheEvidencesEstimates(t *testing.T) {
	if got := BelowBandOf(nil); got != (BelowBand{Read: true}) {
		t.Errorf("nil: %+v, want read with no floor", got)
	}
	var e itl.Evidence
	at := time.Unix(0, 0)
	for i := range itl.BelowBandMinReadings - 1 {
		e.KeepBelowBand(itl.Observation{K: 0.05, ITLSec: 0.01, Timestamp: at.Add(time.Duration(i) * time.Second)}, 4)
	}
	if got := BelowBandOf(&e); got != (BelowBand{Read: true}) {
		t.Errorf("%d readings: %+v, want no floor", itl.BelowBandMinReadings-1, got)
	}
	for i := range 22 {
		e.KeepBelowBand(itl.Observation{K: 0.05, ITLSec: 0.010, Timestamp: at.Add(time.Duration(100+i) * time.Second)}, 4)
		e.KeepBelowBand(itl.Observation{K: 0.05, ITLSec: 0.020, Timestamp: at.Add(time.Duration(200+i) * time.Second)}, 40)
	}
	got := BelowBandOf(&e)
	p, ok := e.BelowBandPoint(math.Inf(1))
	least, most, byCount := e.BelowBandSequences()
	if !ok || got != (BelowBand{Read: true, LeastITL: p.ITLSec, LeastSequences: least, MostSequences: most, ByCount: byCount}) {
		t.Errorf("got %+v, want the floor %v, %g sequences and %+v", got, p.ITLSec, least, byCount)
	}
	if !itl.ValidModel(got.ByCount.A, got.ByCount.B) || got.LeastSequences != 4 || got.MostSequences != 40 {
		t.Errorf("premise: a floor by count through two counts, %+v", got)
	}
}
