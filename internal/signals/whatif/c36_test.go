package whatif

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// C36 parity (docs/plans/engine/model-port-1208.md): the reference's C36
// functions (dt36 c36_forward, c36_capacity, c36_lsat), unchanged, run on a
// stub window whose law is this package's Decode law (the generator,
// goport/golden_c36.py, states the mapping). The Go answers on the same
// questions: the forward TPOT at a load at m = 0, the saturation latency past
// the knee (bug fixes (a) and (b)), the floor, the knee, and the inverse: the
// largest rate meeting an SLO at m_q and the mean it runs at.

type c36Golden struct {
	Margins map[string]float64 `json:"margins"`
	Cases   []struct {
		Name               string
		A, B, Delta, KVCap float64
		SeqCap             int64
		D                  int
		Prompt, Out, SLO   float64
		// Eps is the case's single-sequence share (C38); 0 in C36's.
		Eps     float64
		Forward []struct {
			Metric            string
			Rate, Value, Mean float64
			Flag              string
			LFloor            float64  `json:"lfloor"`
			LSat              *float64 `json:"lsat"`
		}
		Capacity []struct {
			Metric                   string
			Margin, Rate, Knee, Mean float64
		}
	} `json:"cases"`
}

// c36Decode is the Decode whose law the case's stub window runs: Line.B = a,
// Line.A = b x capacity (KVreq = p + o/2), the slots at min(seqcap, 0.9 x
// capacity / KVreq), and the residence delta x p held before the first
// token (Go takes that token's step inside the hold, so OL = o + 1).
func c36Decode(a, b, delta, kvcap float64, seqcap int64, d int, p, o float64) Decode {
	dec := Decode{
		Line: itl.Model{A: b * kvcap, B: a}, Band: FillBand{Lo: 1e-12, Hi: 0.9}, CapacityTokens: kvcap,
		KVPerRequest: p + o/2, OutputTokens: o, ReplicaCap: seqcap, Replicas: d,
	}
	if delta > 0 {
		dec.HeldBefore, dec.OutputTokens = delta*p, o+1
	}
	return dec
}

func TestC36Parity(t *testing.T) {
	var g c36Golden
	readGolden(t, "testdata/c36_golden.json", &g)
	checkDecodeParity(t, g)
}

// readGolden reads a parity fixture into v.
func readGolden(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// checkDecodeParity compares the Go decode answers with a C36-form fixture:
// the forward TPOT at m = 0, the floor, the saturation latency past the knee,
// the knee and the inverse at m_q, each case at its own single-sequence
// share (C38; 0 for C36).
func checkDecodeParity(t *testing.T, g c36Golden) {
	t.Helper()
	if TailMarginP90 != g.Margins["tpot_p90"] || TailMarginP95 != g.Margins["tpot_p95"] {
		t.Errorf("margins %v %v, C36 reference %v", TailMarginP90, TailMarginP95, g.Margins)
	}
	if len(g.Cases) == 0 {
		t.Fatal("no C36 cases in the fixture")
	}
	const tol = 1e-6
	quantile := map[string]float64{"tpot_p90": 0.9, "tpot_p95": 0.95}
	var forward, infeasible, inverse int
	for _, c := range g.Cases {
		d := c36Decode(c.A, c.B, c.Delta, c.KVCap, c.SeqCap, c.D, c.Prompt, c.Out)
		d.SingleStepShare = c.Eps
		if u := d.check(); u != nil {
			t.Fatalf("%s: decode refused: %v", c.Name, *u)
		}
		for _, f := range c.Forward {
			q := quantile[f.Metric]
			tail := NewAnalyticTail(d, q, d.KVPerRequest, c.Out, SpecDecode{}).Centre()
			if got := tail.Floor(); !closeRel(got, f.LFloor, tol) {
				t.Errorf("%s %s: floor %.10g, reference %.10g", c.Name, f.Metric, got, f.LFloor)
			}
			slo := SLOAtReplicas(d, ReplicasQuery{Rate: f.Rate, PercentileTarget: &TPOTTarget{Percentile: q, Ratio: TPOTRatio{Analytic: &tail}}})
			pt, ok := slo.PercentileTPOT.(Answer)
			if !ok {
				t.Errorf("%s %s at %g r/s: refused %v, reference %s %.10g", c.Name, f.Metric, f.Rate, slo.PercentileTPOT, f.Flag, f.Value)
				continue
			}
			forward++
			want := f.Value
			if f.Flag == "infeasible" {
				infeasible++
				if f.LSat == nil || *f.LSat != f.Value {
					t.Fatalf("%s: reference infeasible value %g is not its L_sat %v", c.Name, f.Value, f.LSat)
				}
				if _, refused := slo.Rate.(Unanswerable); !refused {
					t.Errorf("%s %s at %g r/s: rate answered past the knee", c.Name, f.Metric, f.Rate)
				}
				for _, fl := range PastKneeFlags() {
					if !slices.Contains(pt.Flags, fl) {
						t.Errorf("%s %s at %g r/s: flags %v, want %v among them", c.Name, f.Metric, f.Rate, pt.Flags, PastKneeFlags())
						break
					}
				}
				if !slices.Contains(ContractTriggers(pt.Flags), ContractInfeasible) {
					t.Errorf("%s %s at %g r/s: contract triggers %v, want infeasible", c.Name, f.Metric, f.Rate, ContractTriggers(pt.Flags))
				}
			} else if slices.Contains(pt.Flags, LatencyAtLeast) {
				t.Errorf("%s %s at %g r/s: flagged past the knee below it: %v", c.Name, f.Metric, f.Rate, pt.Flags)
			}
			if !closeRel(pt.Value, want, tol) {
				t.Errorf("%s %s at %g r/s (%s): TPOT %.10g, reference %.10g", c.Name, f.Metric, f.Rate, f.Flag, pt.Value, want)
			}
			if m, ok := slo.MeanTPOT.(Answer); !ok || !closeRel(m.Value, f.Mean, tol) {
				t.Errorf("%s %s at %g r/s: mean %v, reference %.10g", c.Name, f.Metric, f.Rate, slo.MeanTPOT, f.Mean)
			}
		}
		for _, x := range c.Capacity {
			q := quantile[x.Metric]
			tail := NewAnalyticTail(d, q, d.KVPerRequest, c.Out, SpecDecode{})
			if tail.Margin != x.Margin {
				t.Errorf("%s %s: margin %g, reference %g", c.Name, x.Metric, tail.Margin, x.Margin)
			}
			if k, ok := KneeRate(d).(Answer); !ok || !closeRel(k.Value, x.Knee, tol) {
				t.Errorf("%s: knee %v, reference %.10g", c.Name, KneeRate(d), x.Knee)
			}
			res := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: c.SLO, Percentile: q, Ratio: TPOTRatio{Analytic: &tail}}, Headroom: 1})
			r, ok := res.(Answer)
			if !ok || !closeRel(r.Value, x.Rate, tol) {
				t.Errorf("%s %s: rate for %g s %v, reference %.10g", c.Name, x.Metric, c.SLO, res, x.Rate)
				continue
			}
			inverse++
			// The sizer's mean target (MeanFor, the controller's) is the
			// forward's mean at that rate, where the SLO binds.
			if x.Rate < x.Knee*(1-1e-6) {
				if got := tail.MeanFor(c.SLO); !closeRel(got, x.Mean, tol) {
					t.Errorf("%s %s: MeanFor %.10g, reference mean at the capacity %.10g", c.Name, x.Metric, got, x.Mean)
				}
			}
		}
	}
	if infeasible == 0 || forward == infeasible || inverse == 0 {
		t.Errorf("coverage: %d forward (%d infeasible), %d inverse", forward, infeasible, inverse)
	}
	t.Logf("%d cases: %d forward (%d past the knee), %d inverse", len(g.Cases), forward, infeasible, inverse)
}
