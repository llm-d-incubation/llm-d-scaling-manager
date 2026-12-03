package whatif

import (
	"strings"
	"testing"
	"time"
)

// The line's knee is the rate past which a pod's step has no root: on the
// running-sequence line, 1 / (A m_d + C Xc) for a pod taking the whole rate.
// MeanTPOT prices just under it and refuses as saturated just over; an
// unidentified line reads none.
func TestAggTPOTLine_KneeRate(t *testing.T) {
	l, err := FitAggTPOTLine(aggTPOTSteps(true), aggTPOTClass, AggTPOTSeq)
	if err != nil || l.Unidentified != "" {
		t.Fatalf("err %v %q", err, l.Unidentified)
	}
	st := MixtureStep{Aggregated: true, Rate: 1,
		Ranks:       []MixtureRank{{Rate: 1, PrefillTime: 0.2, QueueTime: 0.01, Computed: 2000, Prompt: 60e3}},
		RankDecodes: []RankDecode{{ITL: 0.015, KVFill: 0.02, SpecPerStep: 1.5, Output: 800, Running: 5}}}
	want := 1 / (l.A*800/2.5 + l.C*2000)
	x, ok := l.KneeRate(st)
	if !ok || x/want-1 > 1e-6 || want/x-1 > 1e-6 {
		t.Fatalf("knee %.6g (ok %v), want %.6g", x, ok, want)
	}
	if _, why, _ := l.MeanTPOT(st, 0.999*x); why != "" {
		t.Errorf("just under the knee: refused %q", why)
	}
	if _, why, sat := l.MeanTPOT(st, 1.001*x); !sat || !strings.Contains(why, "aggregated knee") {
		t.Errorf("just over the knee: %q saturated %v", why, sat)
	}
	// Two pods taking the rate evenly saturate at twice the rate: the knee
	// is a fleet rate split by the measured shares.
	two := st
	two.Rate = 2
	two.Ranks = append([]MixtureRank{st.Ranks[0]}, st.Ranks[0])
	two.RankDecodes = append([]RankDecode{st.RankDecodes[0]}, st.RankDecodes[0])
	if y, ok := l.KneeRate(two); !ok || y/(2*x)-1 > 1e-6 || (2*x)/y-1 > 1e-6 {
		t.Errorf("two even pods: knee %.6g (ok %v), want %.6g", y, ok, 2*x)
	}
	// Negative control: no line, no knee.
	if _, ok := (AggTPOTLine{Unidentified: "none"}).KneeRate(st); ok {
		t.Error("an unidentified line read a knee")
	}
}

// AggLineSteps cuts cycles into steps whose pods read a rate, with no router
// TTFT asked of them: a recording that read none still gives the line its
// steps, and a step whose pods served nothing is left out.
func TestAggLineSteps_NeedNoRouter(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cycles := make([]FitCycle, 0, 40)
	for i := range 40 {
		rate := 2.0
		if i >= 30 {
			rate = 0
		}
		at := t0.Add(time.Duration(i) * 30 * time.Second)
		cycles = append(cycles, FitCycle{At: at, Rate: rate, RateKnown: true, EngineRate: rate, Mixture: MixtureCycle{At: at, Aggregated: true,
			Ranks:       []MixtureRankReading{{Key: "a", MixtureRank: MixtureRank{Rate: rate, Computed: 500, Prompt: 800}}},
			RankDecodes: []RankDecode{{ITL: 0.02, KVFill: 0.1, Output: 200, Running: 3, SpecPerStep: -1}}}})
	}
	steps := AggLineSteps(cycles, 5*time.Minute)
	// 40 cycles of 30 s are two 5-minute steps of 10 and one of 10 (the
	// last 10 cycles serve nothing and are left out) and a partial one.
	if len(steps) == 0 {
		t.Fatal("no step")
	}
	for _, st := range steps {
		if !(st.Rate > 0) {
			t.Errorf("a step at %s with no rate", st.At)
		}
		if !st.ArrivalKnown || !(st.Arrival > 0) {
			t.Errorf("a step at %s read no arrivals", st.At)
		}
	}
	if n := len(steps); n != 3 {
		t.Errorf("%d steps, want the 3 whose pods served", n)
	}
}
