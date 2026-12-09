package itl

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The C38 single-sequence share is fitted, not only priced: the reference
// (dmean jf_c39 negpost) fits tau = a (1 - eps pi1(n)) + c n with eps known,
// so a is the batched intercept, and prices a (1 - eps pi1(n)) + c n. A line
// fitted without eps and priced with it cuts the step twice wherever its
// readings sit near one sequence (review-1209 goport/eps_fit_doublecount.py:
// 0.4-3.6% low). The cases are that script's five, the readings drawn from
// the reference law; ref is the reference fit's price at each n, printed by
// the reference (gen_golden.py, beside the script).
type stepShareGolden struct {
	name         string
	sequenceAxis bool
	// perFull is C/KVreq, the sequences a full cache holds: n = k perFull on
	// the line by fill.
	perFull    float64
	refA, refC float64
	// x is each reading's axis (n on the line by sequences, k by fill), n
	// its sequences and itl its ITL; at the n priced and ref the reference's
	// price there.
	x, n, itl, at, ref []float64
}

const goldenStepShare = 0.055

var stepShareGoldens = []stepShareGolden{
	{name: "S both-regimes", sequenceAxis: true, perFull: 0, refA: 0.014200000000000001, refC: 9.2600000000000028e-05,
		x:   []float64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 24, 24, 24, 24, 24, 24, 24, 24, 24, 24, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 96, 96, 96, 96, 96, 96, 96, 96, 96, 96},
		n:   []float64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 1.3, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 24, 24, 24, 24, 24, 24, 24, 24, 24, 24, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 96, 96, 96, 96, 96, 96, 96, 96, 96, 96},
		itl: []float64{0.0135116, 0.0135116, 0.0135116, 0.0135116, 0.0135116, 0.0135116, 0.0135116, 0.0135116, 0.0135116, 0.0135116, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.013734521392327831, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.014221888881421983, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.01463575421499228, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.015311142412195689, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002},
		at:  []float64{1, 1.5, 2, 3, 5, 10, 40, 100},
		ref: []float64{0.0135116, 0.0138501638407888, 0.014067820547091273, 0.014338344149627345, 0.01463575421499228, 0.015125645265462744, 0.017904000000000003, 0.023460000000000002}},
	{name: "S batched-only", sequenceAxis: true, perFull: 0, refA: 0.014199999999999992, refC: 9.2599999999999988e-05,
		x:   []float64{24, 24, 24, 24, 24, 24, 24, 24, 24, 24, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 96, 96, 96, 96, 96, 96, 96, 96, 96, 96, 192, 192, 192, 192, 192, 192, 192, 192, 192, 192},
		n:   []float64{24, 24, 24, 24, 24, 24, 24, 24, 24, 24, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 96, 96, 96, 96, 96, 96, 96, 96, 96, 96, 192, 192, 192, 192, 192, 192, 192, 192, 192, 192},
		itl: []float64{0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.016422399999292389, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.018644800000000003, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.023089600000000002, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999, 0.031979199999999999},
		at:  []float64{1, 1.5, 2, 3, 5, 10, 40, 100},
		ref: []float64{0.013511599999999992, 0.013850163840788791, 0.014067820547091265, 0.014338344149627336, 0.014635754214992271, 0.015125645265462735, 0.017903999999999993, 0.023459999999999991}},
	{name: "F C/KVreq 6.67", sequenceAxis: false, perFull: 6.6699999999999999, refA: 0.014200000000000011, refC: 9.2599999999998117e-05,
		x:   []float64{0.14999999999999999, 0.17499999999999999, 0.20000000000000001, 0.22500000000000001, 0.25, 0.27500000000000002, 0.30000000000000004, 0.32500000000000001, 0.34999999999999998, 0.375, 0.40000000000000002, 0.42500000000000004, 0.45000000000000007, 0.47499999999999998, 0.5, 0.52500000000000002, 0.55000000000000004, 0.57500000000000007, 0.59999999999999998, 0.625, 0.65000000000000002, 0.67500000000000004, 0.70000000000000007, 0.72500000000000009, 0.75000000000000011, 0.77500000000000002, 0.80000000000000004},
		n:   []float64{1.0004999999999999, 1.1672499999999999, 1.3340000000000001, 1.50075, 1.6675, 1.8342500000000002, 2.0010000000000003, 2.1677499999999998, 2.3344999999999998, 2.5012499999999998, 2.6680000000000001, 2.8347500000000001, 3.0015000000000005, 3.16825, 3.335, 3.5017499999999999, 3.6685000000000003, 3.8352500000000003, 4.0019999999999998, 4.1687500000000002, 4.3354999999999997, 4.5022500000000001, 4.6690000000000005, 4.8357500000000009, 5.0025000000000004, 5.1692499999999999, 5.3360000000000003},
		itl: []float64{0.013512036669876718, 0.01364459304983151, 0.013755719042675011, 0.013850559668087948, 0.013932659829472345, 0.014004568316237805, 0.014068180347836674, 0.014124943903112391, 0.014175990172832225, 0.014222219396158973, 0.014264359263013853, 0.014303005801033709, 0.014338652715201867, 0.014371712900864524, 0.014402534522161359, 0.014431413235587155, 0.014458601626952033, 0.014484316599491436, 0.014508745232269599, 0.014532049480390774, 0.014554369986950555, 0.014575829205569515, 0.014596533981832071, 0.014616577705550167, 0.014636042119206535, 0.014654998848323553, 0.01467351070487731},
		at:  []float64{1, 1.5, 2, 3, 5},
		ref: []float64{0.013511600000000009, 0.013850163840788805, 0.014067820547091279, 0.01433834414962735, 0.014635754214992282}},
	{name: "F C/KVreq 20", sequenceAxis: false, perFull: 20, refA: 0.014199999999999997, refC: 9.2599999999999811e-05,
		x:   []float64{0.14999999999999999, 0.17499999999999999, 0.20000000000000001, 0.22500000000000001, 0.25, 0.27500000000000002, 0.30000000000000004, 0.32500000000000001, 0.34999999999999998, 0.375, 0.40000000000000002, 0.42500000000000004, 0.45000000000000007, 0.47499999999999998, 0.5, 0.52500000000000002, 0.55000000000000004, 0.57500000000000007, 0.59999999999999998, 0.625, 0.65000000000000002, 0.67500000000000004, 0.70000000000000007, 0.72500000000000009, 0.75000000000000011, 0.77500000000000002, 0.80000000000000004},
		n:   []float64{3, 3.5, 4, 4.5, 5, 5.5, 6.0000000000000009, 6.5, 7, 7.5, 8, 8.5, 9.0000000000000018, 9.5, 10, 10.5, 11, 11.500000000000002, 12, 12.5, 13, 13.5, 14.000000000000002, 14.500000000000002, 15.000000000000002, 15.5, 16},
		itl: []float64{0.014338344149627345, 0.014431119345734702, 0.014508459198395725, 0.014575544896486178, 0.01463575421499228, 0.01469133683167115, 0.014743807857820427, 0.014794192093616725, 0.014843182611334689, 0.014891246785390775, 0.01493869838179053, 0.014985746933100381, 0.01503253158741499, 0.015079144241511877, 0.015125645265462744, 0.015172074122028952, 0.015218456489320492, 0.015264809005963279, 0.015311142412195689, 0.015357463616853527, 0.015403777050201158, 0.01545008554502534, 0.015496390907959141, 0.015542694288473128, 0.015588996416337871, 0.015635297753949527, 0.015681598593757926},
		at:  []float64{1, 1.5, 2, 3, 5, 10},
		ref: []float64{0.013511599999999997, 0.013850163840788795, 0.01406782054709127, 0.014338344149627341, 0.014635754214992277, 0.015125645265462739}},
	{name: "F C/KVreq 200", sequenceAxis: false, perFull: 200, refA: 0.014200000000000003, refC: 9.2600000000000028e-05,
		x:   []float64{0.14999999999999999, 0.17499999999999999, 0.20000000000000001, 0.22500000000000001, 0.25, 0.27500000000000002, 0.30000000000000004, 0.32500000000000001, 0.34999999999999998, 0.375, 0.40000000000000002, 0.42500000000000004, 0.45000000000000007, 0.47499999999999998, 0.5, 0.52500000000000002, 0.55000000000000004, 0.57500000000000007, 0.59999999999999998, 0.625, 0.65000000000000002, 0.67500000000000004, 0.70000000000000007, 0.72500000000000009, 0.75000000000000011, 0.77500000000000002, 0.80000000000000004},
		n:   []float64{30, 35, 40, 45, 50, 55.000000000000007, 60.000000000000007, 65, 70, 75, 80, 85.000000000000014, 90.000000000000014, 95, 100, 105, 110.00000000000001, 115.00000000000001, 120, 125, 130, 135, 140, 145.00000000000003, 150.00000000000003, 155, 160},
		itl: []float64{0.016977999999997807, 0.017440999999999984, 0.017904, 0.018367000000000001, 0.01883, 0.019293000000000001, 0.019756000000000003, 0.020219000000000001, 0.020681999999999999, 0.021145000000000001, 0.021608000000000002, 0.022071, 0.022534000000000002, 0.022997, 0.023460000000000002, 0.023923, 0.024386000000000001, 0.024849000000000003, 0.025312000000000001, 0.025774999999999999, 0.026238000000000001, 0.026701000000000003, 0.027164000000000001, 0.027627000000000006, 0.028090000000000004, 0.028553000000000002, 0.029016},
		at:  []float64{1, 1.5, 2, 3, 5, 10, 40, 100},
		ref: []float64{0.013511600000000002, 0.013850163840788802, 0.014067820547091275, 0.014338344149627346, 0.014635754214992282, 0.015125645265462746, 0.017904000000000003, 0.023460000000000005}},
}

// goldenLine is a case's line fitted as the tracker fits it and fitted again
// at the golden eps, with its slope per sequence.
func goldenLine(t *testing.T, c stepShareGolden, eps float64) (b, aPerSeq float64) {
	t.Helper()
	if c.sequenceAxis {
		var s SequenceReadings
		at := time.Unix(0, 0)
		for i := range c.x {
			s.Note(SequenceReading{Sequences: c.n[i], ITLSec: c.itl[i], At: at})
		}
		for _, rw := range []bool{false, true} {
			l := s.Fit(rw)
			if !l.Identified() {
				t.Fatalf("%s: the line by sequences is not identified: %s", c.name, l.Why)
			}
			if l.StepMoments.IsZero() {
				t.Fatalf("%s: no moments kept", c.name)
			}
			m := l.LineAt(eps)
			if rw {
				// Every group holds ten readings: weighted or not, one line.
				if relTo(m.B, b) > 1e-12 || relTo(m.A, aPerSeq) > 1e-12 {
					t.Errorf("%s: row-weighted refit %+v, unweighted B %g A %g", c.name, m, b, aPerSeq)
				}
				continue
			}
			b, aPerSeq = m.B, m.A
		}
		return b, aPerSeq
	}
	obs := make([]Observation, len(c.x))
	for i := range c.x {
		obs[i] = Observation{K: c.x[i], ITLSec: c.itl[i], Sequences: c.n[i]}
	}
	line, ok := Fit(obs)
	if !ok {
		t.Fatalf("%s: no line by fill", c.name)
	}
	m := FitMoments(obs).LineAt(line, eps)
	return m.B, m.A / c.perFull
}

func relTo(got, want float64) float64 { return math.Abs(got/want - 1) }

func TestStepShareFitGolden(t *testing.T) {
	for _, c := range stepShareGoldens {
		b, a := goldenLine(t, c, goldenStepShare)
		if r := relTo(b, c.refA); r > 1e-6 {
			t.Errorf("%s: B %.9g, reference a %.9g (rel %.3e)", c.name, b, c.refA, r)
		}
		if r := relTo(a, c.refC); r > 1e-6 {
			t.Errorf("%s: A a sequence %.9g, reference c %.9g (rel %.3e)", c.name, a, c.refC, r)
		}
		for i, n := range c.at {
			got := b*(1-goldenStepShare*SingleStepFraction(n)) + a*n
			if r := relTo(got, c.ref[i]); r > 1e-6 {
				t.Errorf("%s: priced at n %g reads %.9g, reference %.9g (rel %+.3e)", c.name, n, got, c.ref[i], got/c.ref[i]-1)
			}
		}
	}
}

// TestStepShareFitZeroIsTheLine: at eps 0, or with no moments kept (a line a
// learned state restored), the line prices as it was fitted, to the bit.
func TestStepShareFitZeroIsTheLine(t *testing.T) {
	for _, c := range stepShareGoldens {
		if c.sequenceAxis {
			var s SequenceReadings
			for i := range c.x {
				s.Note(SequenceReading{Sequences: c.n[i], ITLSec: c.itl[i]})
			}
			l := s.Fit(false)
			if got := l.LineAt(0); got != l.Line {
				t.Errorf("%s: LineAt(0) %+v, line %+v", c.name, got, l.Line)
			}
			continue
		}
		obs := make([]Observation, len(c.x))
		for i := range c.x {
			obs[i] = Observation{K: c.x[i], ITLSec: c.itl[i], Sequences: c.n[i]}
		}
		line, _ := Fit(obs)
		if got := FitMoments(obs).LineAt(line, 0); got != line {
			t.Errorf("%s: LineAt(0) %+v, line %+v", c.name, got, line)
		}
		if got := (StepMoments{}).LineAt(line, goldenStepShare); got != line {
			t.Errorf("%s: no moments: %+v, line %+v", c.name, got, line)
		}
		obs[3].Sequences = 0
		if !FitMoments(obs).IsZero() {
			t.Errorf("%s: a reading with no sequences read still kept moments", c.name)
		}
	}
}

// TestStepShareFitThroughTheTracker: the line by fill the tracker fits keeps
// its moments from the sequences each row ran (RowSequences), so the golden
// cases' refit is the reference's from the tracker's Reading and from a
// Refit of its windows; a row read per accepted token is not divided by its
// drafts again; and a window whose rows read no sequences keeps none, priced
// as it stands.
func TestStepShareFitThroughTheTracker(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, c := range stepShareGoldens {
		if c.sequenceAxis {
			continue
		}
		rows := make([]domain.ReplicaMetrics, len(c.x))
		for i := range c.x {
			rows[i] = domain.ReplicaMetrics{PodName: fmt.Sprintf("p%d", i), VariantName: "v", Ready: true,
				KvUsageInstant: c.x[i], AvgITL: c.itl[i], AvgITLKnown: true, GenerationTokenRate: c.n[i] / c.itl[i]}
		}
		tr := NewTracker()
		r := tr.Observe("key", "v", rows, Admission{}, now)
		if r.Tier != TierOLS || r.StepMoments.IsZero() {
			t.Fatalf("%s: tier %q, moments kept %v", c.name, r.Tier, !r.StepMoments.IsZero())
		}
		kr := tr.Readings("key")
		re := Refit(kr.All, kr.Steady, 0, 0, Admission{})
		if re.Tier != TierOLS || re.StepMoments != r.StepMoments {
			t.Errorf("%s: the refit kept other moments: %+v against %+v", c.name, re.StepMoments, r.StepMoments)
		}
		m := r.StepMoments.LineAt(r.Model, goldenStepShare)
		if d := relTo(m.B, c.refA); d > 1e-6 {
			t.Errorf("%s: the tracker's refit B %.9g, reference a %.9g (rel %.3e)", c.name, m.B, c.refA, d)
		}
		for i, n := range c.at {
			got := m.B*(1-goldenStepShare*SingleStepFraction(n)) + m.A/c.perFull*n
			if d := relTo(got, c.ref[i]); d > 1e-6 {
				t.Errorf("%s: the tracker's line priced at n %g reads %.9g, reference %.9g", c.name, n, got, c.ref[i])
			}
		}

		// Read per accepted token, a row with drafts accepted is n already.
		spec := slices.Clone(rows)
		for i := range spec {
			spec[i].SpecAcceptedPerStep, spec[i].SpecAcceptedPerStepKnown = 1.5, true
		}
		rs := NewTracker().Observe("key", "v", spec, Admission{Drafts: 3, PerTokenRows: true}, now)
		if rs.StepMoments != r.StepMoments {
			t.Errorf("%s: per-token rows kept other moments: %+v against %+v", c.name, rs.StepMoments, r.StepMoments)
		}

		// No sequences read: no moments, the line as it stands.
		for i := range rows {
			rows[i].GenerationTokenRate = 0
		}
		r0 := NewTracker().Observe("key", "v", rows, Admission{}, now)
		if !r0.StepMoments.IsZero() || r0.StepMoments.LineAt(r0.Model, goldenStepShare) != r0.Model {
			t.Errorf("%s: a window that read no sequences kept moments %+v", c.name, r0.StepMoments)
		}
	}
}
