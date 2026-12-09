package whatif

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// C38 and C39 parity (docs/plans/engine/model-port-1208.md §7): the
// reference's functions (dmean jf_c39.py: c38_pi1, _c38_install's fixed
// point, _c38_window_eps, c38_eps, _c39_merge and the C36 forward and
// capacity), unchanged, run by goport/golden_c38c39.py on golden_c36's stub
// window and on synthetic windows of a stub run table.

type c38c39Golden struct {
	c36Golden
	PI1        [][2]float64 `json:"pi1"`
	ClassRatio float64      `json:"class_ratio"`
	Pool       []struct {
		FK          string       `json:"fk"`
		Run         string       `json:"run"`
		Accelerator string       `json:"accelerator"`
		GPUs        int          `json:"gpus"`
		Model       string       `json:"model"`
		Cycles      [][2]float64 `json:"cycles"`
		Ratio       float64      `json:"ratio"`
		EpsW        *float64     `json:"eps_w"`
		Eps         float64      `json:"eps"`
		N           int          `json:"n"`
		RatioPrior  float64      `json:"ratio_prior"`
		SameKey     bool         `json:"same_key"`
	} `json:"pool"`
}

func TestC38C39Parity(t *testing.T) {
	var g c38c39Golden
	readGolden(t, "testdata/c38c39_golden.json", &g)
	const tol = 1e-6
	if len(g.PI1) == 0 || len(g.Pool) == 0 || len(g.Cases) == 0 {
		t.Fatalf("empty fixture: %d pi1, %d windows, %d cases", len(g.PI1), len(g.Pool), len(g.Cases))
	}
	for _, x := range g.PI1 {
		if got := itl.SingleStepFraction(x[0]); !closeRel(got, x[1], tol) {
			t.Errorf("pi1(%g) = %.10g, reference %.10g", x[0], got, x[1])
		}
	}

	// C38: each window's own eps, then the pool over other runs' windows
	// on the same hardware and model.
	windows := make([]PriorWindow, 0, len(g.Pool))
	identified := 0
	for _, w := range g.Pool {
		var s itl.SequenceReadings
		for _, c := range w.Cycles {
			s.Note(itl.SequenceReading{Sequences: c[0], ITLSec: c[1]})
		}
		eps, ok := s.SingleStepShare()
		switch {
		case ok != (w.EpsW != nil):
			t.Errorf("%s: identified %v, reference %v", w.FK, ok, w.EpsW != nil)
		case ok && !closeRel(eps, *w.EpsW, tol):
			t.Errorf("%s: window eps %.10g, reference %.10g", w.FK, eps, *w.EpsW)
		}
		if ok {
			identified++
		}
		windows = append(windows, PriorWindow{
			Key: HardwareKey{Accelerator: w.Accelerator, GPUs: w.GPUs, Model: w.Model}, Run: w.Run,
			Ratio: w.Ratio, StepShare: eps, StepShareIdentified: ok,
		})
	}
	var pooledNonZero, fellBack int
	for i, w := range g.Pool {
		key, run := windows[i].Key, windows[i].Run
		eps, n := PooledStepShare(windows, key, run)
		if n != w.N || !closeRel(eps, w.Eps, tol) {
			t.Errorf("%s: pooled eps %.10g over %d, reference %.10g over %d", w.FK, eps, n, w.Eps, w.N)
		}
		if eps != 0 {
			pooledNonZero++
		}
		// C39: the class prior's ratio, within hardware first.
		p, same := PooledDecodePrior(DecodePrior{Ratio: g.ClassRatio}, windows, key, run)
		if same != w.SameKey || !closeRel(p.Ratio, w.RatioPrior, tol) {
			t.Errorf("%s: prior ratio %.10g (same key %v), reference %.10g (%v)", w.FK, p.Ratio, same, w.RatioPrior, w.SameKey)
		}
		if !same {
			fellBack++
		}
	}
	if identified == 0 || identified == len(g.Pool) || pooledNonZero == 0 || pooledNonZero == len(g.Pool) || fellBack == 0 {
		t.Errorf("coverage: %d of %d windows identified, %d pooled to a nonzero eps, %d fell back to all hardware",
			identified, len(g.Pool), pooledNonZero, fellBack)
	}

	// The step law in the forward and the inverse.
	withEps := 0
	for _, c := range g.Cases {
		if c.Eps != 0 {
			withEps++
		}
	}
	if withEps == 0 || withEps == len(g.Cases) {
		t.Errorf("coverage: %d of %d cases with eps", withEps, len(g.Cases))
	}
	checkDecodeParity(t, g.c36Golden)
	t.Logf("pool: %d windows, %d identified, %d pooled nonzero, %d fell back; %d cases, %d with eps",
		len(g.Pool), identified, pooledNonZero, fellBack, len(g.Cases), withEps)
}

// A share of 0 prices the line exactly as before: the same figures to the
// bit, so C36's fleets and an online controller with no pool do not move.
func TestSingleStepShareZeroIsTheLine(t *testing.T) {
	d := c36Decode(0.012, 1.5e-8, 0, 1.2e6, 1024, 1, 1000, 400)
	for _, k := range []float64{0, 1e-6, 0.01, 0.3, 0.9} {
		if got, want := d.itlAt(k), d.Line.ITLAt(k); got != want {
			t.Errorf("itlAt(%g) = %v, line %v", k, got, want)
		}
	}
	e := d
	e.SingleStepShare = 0.05
	if !(e.itlAt(0) < d.itlAt(0)) || !closeRel(e.itlAt(0), d.Line.B*0.95, 1e-12) {
		t.Errorf("one sequence: itlAt(0) = %v with eps 0.05, want %v", e.itlAt(0), d.Line.B*0.95)
	}
	if hi := e.full().fill; !closeRel(e.itlAt(hi), d.itlAt(hi), 1e-9) {
		t.Errorf("at the slots the step share must vanish: %v against %v", e.itlAt(hi), d.itlAt(hi))
	}
}
