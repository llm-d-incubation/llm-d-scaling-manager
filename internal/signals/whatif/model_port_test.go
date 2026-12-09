package whatif

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The parity tests of the model port (docs/plans/engine/model-port-1208.md):
// each component against golden values the research reference produced on
// fixed synthetic inputs (testdata/model_port_golden.json; the generator
// extracts the reference functions unchanged and runs them).

type modelPortGolden struct {
	Constants struct {
		V0   float64   `json:"v0"`
		Seta float64   `json:"seta"`
		Dec  []float64 `json:"dec"`
		M90  float64   `json:"m_p90"`
		M95  float64   `json:"m_p95"`
	} `json:"constants"`
	Quadrature struct {
		GX40 []float64 `json:"gx40"`
		GW40 []float64 `json:"gw40"`
		FX8  []float64 `json:"fx8"`
		FW8  []float64 `json:"fw8"`
	} `json:"quadrature"`
	Ratios []struct {
		Q, U, Bbar float64
		Spec       bool
		K          int
		Abar, Out  float64
		V0, Fano   float64
		R          float64
	} `json:"ratios"`
	T1 []struct {
		A, S, Prompt, Out, SLO, M, T1 float64
		D                             int
		Metric                        string
	} `json:"t1"`
	Hold []struct {
		Tau, R, C, KVB float64
		ADec           float64 `json:"a_dec"`
		Prompt         float64
		LamD           float64 `json:"lam_d"`
		Z              *float64
		Inf            bool
	} `json:"hold"`
	Onset []struct {
		Tau, R, C, KVB float64
		ADec           float64 `json:"a_dec"`
		Prompt         float64
		D              int
		N              float64
		Mbar0          float64 `json:"mbar0"`
		Pole           float64
		LamMax         float64 `json:"lam_max"`
		Onset          float64
	} `json:"onset"`
	C29 []struct {
		P, O   []float64
		AI     []float64 `json:"a_i"`
		Lam    float64
		A, C   float64
		B      float64
		Bcap   float64
		B0     float64 `json:"B0"`
		Ctx0   float64
		SurvR  []float64 `json:"surv_r"`
		SurvW  []float64 `json:"surv_w"`
		LamAdm float64   `json:"lam_adm"`
		T      float64   `json:"T"`
		R90    float64
		R95    float64
	} `json:"c29"`
	Surv []struct {
		UB, Cum, R, W []float64
	} `json:"surv"`
	Contract []struct {
		N                 int
		NSat              int `json:"n_sat"`
		Flag              string
		LFloor            float64 `json:"l_floor"`
		Floor, Scale, SLO float64
	} `json:"contract"`
}

func loadModelPortGolden(t *testing.T) modelPortGolden {
	t.Helper()
	b, err := os.ReadFile("testdata/model_port_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g modelPortGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func closeRel(got, want, tol float64) bool {
	return math.Abs(got-want) <= tol*max(math.Abs(want), 1e-300)
}

func TestModelPortConstantsMatchReference(t *testing.T) {
	g := loadModelPortGolden(t)
	if g.Constants.V0 != SpecTailV0 || g.Constants.Seta != SpecTailAcceptSpread {
		t.Errorf("speculative constants v0 %v seta %v, reference %v %v", SpecTailV0, SpecTailAcceptSpread, g.Constants.V0, g.Constants.Seta)
	}
	if len(g.Constants.Dec) != len(SpecTailDecay) {
		t.Fatalf("decay length %d, reference %d", len(SpecTailDecay), len(g.Constants.Dec))
	}
	for i, d := range g.Constants.Dec {
		if SpecTailDecay[i] != d {
			t.Errorf("decay[%d] %v, reference %v", i, SpecTailDecay[i], d)
		}
	}
	// The fixture's margins are C31's; C36 replaced them, and
	// TestC36Parity holds the constants to C36's reference.
	if g.Constants.M90 != 0.0265 || g.Constants.M95 != 0.065 {
		t.Errorf("fixture C31 margins %v %v, want 0.0265 0.065", g.Constants.M90, g.Constants.M95)
	}
	for name, pair := range map[string][2][]float64{
		"gx40": {tailGX40[:], g.Quadrature.GX40}, "gw40": {tailGW40[:], g.Quadrature.GW40},
		"fx8": {tailFX8[:], g.Quadrature.FX8}, "fw8": {tailFW8[:], g.Quadrature.FW8},
	} {
		if len(pair[0]) != len(pair[1]) {
			t.Fatalf("%s length %d, reference %d", name, len(pair[0]), len(pair[1]))
		}
		for i := range pair[0] {
			if pair[0][i] != pair[1][i] {
				t.Errorf("%s[%d] %v, reference %v", name, i, pair[0][i], pair[1][i])
			}
		}
	}
}

func TestTailRatioParity(t *testing.T) {
	g := loadModelPortGolden(t)
	if len(g.Ratios) == 0 {
		t.Fatal("no ratio cases in the fixture")
	}
	for i, c := range g.Ratios {
		spec := SpecDecode{}
		if c.Spec {
			spec = SpecDecode{Tokens: c.K, Accepted: c.Abar}
		}
		got := tailRatio(c.Q, c.U, c.Bbar, spec, c.Out, c.V0, c.Fano)
		if !closeRel(got, c.R, 1e-9) {
			t.Errorf("case %d (q %g u %g nbar %g spec %v k %d acc %g out %g): R %.12g, reference %.12g",
				i, c.Q, c.U, c.Bbar, c.Spec, c.K, c.Abar, c.Out, got, c.R)
		}
		// The public law picks the same regime the reference does.
		wantV0, wantFano := 0.0, 1.0
		if spec.Speculating() {
			wantV0, wantFano = SpecTailV0, 0
		}
		if c.V0 == wantV0 && c.Fano == wantFano {
			if pub := TailRatio(c.Q, c.U, c.Bbar, spec, c.Out); !closeRel(pub, c.R, 1e-9) {
				t.Errorf("case %d: TailRatio %.12g, reference %.12g", i, pub, c.R)
			}
		}
	}
	t.Logf("%d ratio cases", len(g.Ratios))
}

func TestAnalyticTailMeanForParity(t *testing.T) {
	g := loadModelPortGolden(t)
	if len(g.T1) == 0 {
		t.Fatal("no T1 cases in the fixture")
	}
	converged, cycled := 0, 0
	for i, c := range g.T1 {
		q := 0.9
		if c.Metric == "tpot_p95" {
			q = 0.95
		}
		// One token a sequence and one token of capacity: fill k is the
		// running sequences, and LineA the per-sequence cost s.
		tail := AnalyticTail{Q: q, Margin: c.M, LineA: c.S, LineB: c.A, CapacityTokens: 1, TokensPerSeq: 1, OutputTokens: c.Out}
		got := tail.MeanFor(c.SLO)
		percentileAt := func(T float64) float64 { return T * tail.RatioAt(max(T-c.A, 0)/c.S) }
		switch {
		case closeRel(got, c.T1, 1e-6):
			converged++
		case percentileAt(c.T1) > c.SLO*(1+1e-6) && closeRel(percentileAt(got), c.SLO, 1e-9):
			// The reference's fixed point cycled and stopped on a mean whose
			// percentile misses the SLO; the root meets it.
			cycled++
			t.Logf("case %d: reference T1 %.10g misses the SLO (percentile %.10g > %g); root %.10g",
				i, c.T1, percentileAt(c.T1), c.SLO, got)
		default:
			t.Errorf("case %d (%s m %g slo %g): T1 %.10g, reference %.10g", i, c.Metric, c.M, c.SLO, got, c.T1)
		}
		// The existing fill search with the analytic ratio lands on the same
		// mean TPOT.
		d := Decode{Line: itl.Model{A: c.S, B: c.A}, CapacityTokens: 1}
		target := TPOTTarget{Seconds: c.SLO, Percentile: q, Ratio: TPOTRatio{Analytic: &tail}}
		r, flags, u := target.ratio()
		if u != nil {
			t.Fatalf("case %d: refused: %v", i, u)
		}
		if len(flags) != 1 || flags[0] != AnalyticTPOTTail {
			t.Errorf("case %d: flags %v, want [%s]", i, flags, AnalyticTPOTTail)
		}
		k, _ := d.fillForTPOT(c.SLO, r, 0)
		if T := d.itlAt(k); !closeRel(T, got, 1e-9) {
			t.Errorf("case %d: fill search mean %.10g, MeanFor %.10g", i, T, got)
		}
	}
	if cycled > 1 || converged+cycled != len(g.T1) {
		t.Errorf("%d converged and %d cycled reference cases of %d: want at most 1 cycled", converged, cycled, len(g.T1))
	}
	t.Logf("%d T1 cases: %d match the reference, %d where the reference cycled", len(g.T1), converged, cycled)
}

func TestAnalyticTailFloor(t *testing.T) {
	tail := AnalyticTail{Q: 0.9, Margin: TailMarginP90, LineA: 2e-4, LineB: 0.01, CapacityTokens: 1, TokensPerSeq: 1, OutputTokens: 200}
	if got, want := tail.Floor(), 0.01*math.Exp(TailMarginP90); !closeRel(got, want, 1e-12) {
		t.Errorf("non-speculative floor %g, want B exp(m) %g", got, want)
	}
	// Below the floor no fill meets the SLO, and MeanFor reads under B.
	if T := tail.MeanFor(0.9 * tail.Floor()); T >= tail.LineB {
		t.Errorf("MeanFor under the floor %g, want under B %g", T, tail.LineB)
	}
}

func TestGateHoldParity(t *testing.T) {
	g := loadModelPortGolden(t)
	if len(g.Hold) == 0 {
		t.Fatal("no hold cases in the fixture")
	}
	for i, c := range g.Hold {
		row := GateRow{Tau: c.Tau, Rate: c.R, Capacity: c.C, KVBytes: c.KVB, ADec: c.ADec}
		got := row.Hold(c.LamD, c.Prompt)
		switch {
		case c.Inf:
			if !math.IsInf(got, 1) {
				t.Errorf("case %d: Z %g, reference +Inf", i, got)
			}
		case c.Z == nil:
			t.Fatalf("case %d: no reference value", i)
		case !closeRel(got, *c.Z, 1e-12):
			t.Errorf("case %d (lamD %g): Z %.15g, reference %.15g", i, c.LamD, got, *c.Z)
		}
	}
	t.Logf("%d hold cases", len(g.Hold))
}

func TestGateOnsetParity(t *testing.T) {
	g := loadModelPortGolden(t)
	if len(g.Onset) == 0 {
		t.Fatal("no onset cases in the fixture")
	}
	for i, c := range g.Onset {
		row := GateRow{Tau: c.Tau, Rate: c.R, Capacity: c.C, KVBytes: c.KVB, ADec: c.ADec}
		lamMax := min(c.Pole, row.LinkPole(c.D, c.Prompt))
		if !closeRel(lamMax, c.LamMax, 1e-12) {
			t.Errorf("case %d: lamMax %g, reference %g", i, lamMax, c.LamMax)
		}
		hold := func(lam float64) float64 {
			mbar := math.Inf(1)
			if lam < c.Pole {
				mbar = c.Mbar0 / (1 - lam/c.Pole)
			}
			return mbar + row.Hold(lam/float64(c.D), c.Prompt)
		}
		if got := GateOnset(c.N, c.D, hold, lamMax); !closeRel(got, c.Onset, 1e-12) {
			t.Errorf("case %d (D %d n %g): X* %.15g, reference %.15g", i, c.D, c.N, got, c.Onset)
		}
	}
	t.Logf("%d onset cases", len(g.Onset))
}

func TestInflightTailParity(t *testing.T) {
	g := loadModelPortGolden(t)
	if len(g.C29) == 0 {
		t.Fatal("no C29 cases in the fixture")
	}
	for i, c := range g.C29 {
		mix := make([]InflightRequest, len(c.P))
		for j := range mix {
			mix[j] = InflightRequest{Prompt: c.P[j], Output: c.O[j], DecodeStart: c.AI[j]}
		}
		law := DecodeStepLaw{Fixed: c.A, PerSeq: c.C, PerToken: c.B}
		rate, step := InflightAdmitted(mix, c.Lam, law, c.Bcap)
		if !closeRel(rate, c.LamAdm, 1e-12) || !closeRel(step, c.T, 1e-12) {
			t.Errorf("case %d: admitted %.15g step %.15g, reference %.15g %.15g", i, rate, step, c.LamAdm, c.T)
		}
		st := InflightState{Running: c.B0, Context: c.Ctx0, Remaining: c.SurvR, Weights: c.SurvW}
		r90, r95 := InflightTail(mix, c.Lam, law, c.Bcap, st)
		if !closeRel(r90, c.R90, 1e-9) || !closeRel(r95, c.R95, 1e-9) {
			t.Errorf("case %d (n %d B0 %g): R90 %.12g R95 %.12g, reference %.12g %.12g", i, len(mix), c.B0, r90, r95, c.R90, c.R95)
		}
	}
	t.Logf("%d C29 cases", len(g.C29))
}

func TestSurvivorLawParity(t *testing.T) {
	g := loadModelPortGolden(t)
	if len(g.Surv) == 0 {
		t.Fatal("no survivor-law cases in the fixture")
	}
	for i, c := range g.Surv {
		edges := make([]float64, len(c.UB))
		for j, e := range c.UB {
			edges[j] = e
			if e < 0 {
				edges[j] = math.Inf(1)
			}
		}
		rem, w, ok := SurvivorLaw(edges, c.Cum)
		if !ok || len(rem) != len(c.R) || len(w) != len(c.W) {
			t.Fatalf("case %d: ok %v, %d/%d points, reference %d", i, ok, len(rem), len(w), len(c.R))
		}
		for j := range rem {
			if !closeRel(rem[j], c.R[j], 1e-12) || !closeRel(w[j]+1e-300, c.W[j]+1e-300, 1e-12) {
				t.Errorf("case %d point %d: (%g, %g), reference (%g, %g)", i, j, rem[j], w[j], c.R[j], c.W[j])
			}
		}
	}
	if _, _, ok := SurvivorLaw([]float64{10, math.Inf(1)}, []float64{0, 0}); ok {
		t.Error("an empty histogram gave a survivor law")
	}
}

func TestContractParity(t *testing.T) {
	g := loadModelPortGolden(t)
	if len(g.Contract) == 0 {
		t.Fatal("no contract cases in the fixture")
	}
	for i, c := range g.Contract {
		lat := func(n int) float64 { return c.Floor + c.Scale/float64(n) }
		a := Contract(lat, c.SLO, ContractSearchMax)
		if a.N != c.N || string(a.Flag) != c.Flag || a.NSat != c.NSat || !closeRel(a.LFloor+1e-300, c.LFloor+1e-300, 1e-12) {
			t.Errorf("case %d: %+v, reference n %d flag %s n_sat %d floor %g", i, a, c.N, c.Flag, c.NSat, c.LFloor)
		}
	}
}

func TestContractPrecedenceAndTriggers(t *testing.T) {
	lat := func(n int) float64 { return 1 / float64(n) }
	a := Contract(lat, 0.3, 0, ContractTriggers([]Flag{ExtrapolatedFill, DecodeClassPrior, KVBoundSlots})...)
	if a.N != 4 || a.Flag != ContractPriorOnly {
		t.Errorf("answer %+v, want n 4 flagged prior-only", a)
	}
	if want := []ContractFlag{ContractExtrapolated, ContractPriorOnly}; len(a.Triggers) != 2 || a.Triggers[0] != want[0] || a.Triggers[1] != want[1] {
		t.Errorf("triggers %v, want %v", a.Triggers, want)
	}
	inf := Contract(func(int) float64 { return math.Inf(1) }, 1, 8, ContractExtrapolated)
	if inf.N != 8 || inf.Flag != ContractInfeasible || !math.IsInf(inf.LFloor, 1) {
		t.Errorf("all-infinite answer %+v, want n 8 infeasible with an infinite floor", inf)
	}
}
