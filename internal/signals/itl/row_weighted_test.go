package itl

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The ITL line weighted by what each reading is a mean over
// (Admission.RowWeighted, FitWeighted; the expert review's ml-stats F3).

// rowWeightedObs is ten readings over k 0.2 to 0.56: nine busy ones on
// ITL = 0.02*k + 0.01 at 1000 tokens a second, and a quiet one at k 0.56
// that reads twice the line on 2 tokens a second.
func rowWeightedObs() []Observation {
	obs := make([]Observation, 0, 10)
	for i := range 10 {
		k := 0.2 + 0.04*float64(i)
		o := Observation{K: k, ITLSec: 0.02*k + 0.01, tokens: 1000}
		if i == 9 {
			o.ITLSec, o.tokens = 2*o.ITLSec, 2
		}
		obs = append(obs, o)
	}
	return obs
}

// With equal weights, at any scale, the weighted fit is Fit's line; a weight
// that is not finite and positive, or a count that does not match, refuses.
func TestFitWeighted_EqualWeightsAreFit(t *testing.T) {
	obs := rowWeightedObs()
	for i := range obs {
		obs[i].tokens = 0
	}
	want, ok := Fit(obs)
	if !ok {
		t.Fatal("premise: Fit fits the readings")
	}
	for _, scale := range []float64{1, 1e-6, 3e4} {
		w := make([]float64, len(obs))
		for i := range w {
			w[i] = scale
		}
		got, ok := FitWeighted(obs, w)
		if !ok || math.Abs(got.A-want.A) > 1e-12 || math.Abs(got.B-want.B) > 1e-12 {
			t.Errorf("scale %g: FitWeighted %+v (ok %v), want Fit's %+v", scale, got, ok, want)
		}
	}
	for name, w := range map[string][]float64{
		"a zero weight":     {1, 1, 1, 1, 1, 1, 1, 1, 1, 0},
		"a negative weight": {1, 1, 1, 1, 1, 1, 1, 1, 1, -1},
		"an infinite one":   {1, 1, 1, 1, 1, 1, 1, 1, 1, math.Inf(1)},
		"a NaN":             {1, 1, 1, 1, 1, 1, 1, 1, 1, math.NaN()},
		"one weight short":  {1, 1, 1, 1, 1, 1, 1, 1, 1},
	} {
		if m, ok := FitWeighted(obs, w); ok {
			t.Errorf("%s: FitWeighted fitted %+v, want a refusal", name, m)
		}
	}
}

// Fit weighs every reading by its tokens where each carries them: the quiet
// reading off the line barely moves it. Where one reading carries none,
// every reading weighs one (the negative control), and the quiet reading
// steepens the line.
func TestFit_WeighsReadingsByTheirTokens(t *testing.T) {
	obs := rowWeightedObs()
	weighted, ok := Fit(obs)
	if !ok {
		t.Fatal("the weighted fit fits")
	}
	if math.Abs(weighted.A-0.02) > 0.001 || math.Abs(weighted.B-0.01) > 0.0005 {
		t.Errorf("weighted: A %.5f B %.5f, want about the busy line's 0.02 and 0.01", weighted.A, weighted.B)
	}
	obs[0].tokens = 0
	plain, ok := Fit(obs)
	if !ok {
		t.Fatal("the unweighted fit fits")
	}
	for i := range obs {
		obs[i].tokens = 0
	}
	equal, _ := Fit(obs)
	if plain != equal {
		t.Errorf("one reading without tokens: %+v, want the unweighted line %+v", plain, equal)
	}
	if plain.A < 0.03 {
		t.Errorf("unweighted: A %.5f, want the quiet reading to steepen it past 0.03", plain.A)
	}
}

// rowWeightedRows is rowWeightedObs as replica rows, each its own pod.
func rowWeightedRows() []domain.ReplicaMetrics {
	obs := rowWeightedObs()
	rows := make([]domain.ReplicaMetrics, 0, len(obs))
	for i, o := range obs {
		rows = append(rows, domain.ReplicaMetrics{PodName: fmt.Sprintf("p-%d", i), VariantName: "v", Ready: true,
			KvUsageInstant: o.K, AvgITL: o.ITLSec, GenerationTokenRate: o.tokens, GenerationTokenRateKnown: true})
	}
	return rows
}

// Through the tracker: with RowWeighted the full fit follows the busy
// readings; without it (the negative control) the line is the unweighted
// one, as before, and the tokens are not kept.
func TestTracker_RowWeightedLineFollowsTheBusyReadings(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	on := NewTracker().Observe("key", "v", rowWeightedRows(), Admission{RowWeighted: true}, now)
	off := NewTracker().Observe("key", "v", rowWeightedRows(), Admission{}, now)
	if on.Tier != TierOLS || off.Tier != TierOLS {
		t.Fatalf("premise: both fit the full line, tiers %q and %q", on.Tier, off.Tier)
	}
	if math.Abs(on.Model.A-0.02) > 0.001 {
		t.Errorf("on: A %.5f, want about the busy line's 0.02", on.Model.A)
	}
	obs := rowWeightedObs()
	for i := range obs {
		obs[i].tokens = 0
	}
	want, _ := Fit(obs)
	if off.Model != want {
		t.Errorf("off: %+v, want the unweighted fit %+v", off.Model, want)
	}
	// A refit of what the tracker kept makes the same choice.
	tr := NewTracker()
	tr.Observe("key", "v", rowWeightedRows(), Admission{RowWeighted: true}, now)
	kept := tr.Readings("key")
	got := Refit(kept.All, kept.Steady, DefaultBaselineSec, 0, Admission{})
	if got.Model != on.Model {
		t.Errorf("refit of the kept readings: %+v, want the tracker's %+v", got.Model, on.Model)
	}
}
