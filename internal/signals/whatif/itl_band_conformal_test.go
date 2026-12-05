package whatif

import (
	"math"
	"strings"
	"testing"
)

// statMean is the mean, as the bands name the statistic.
const statMean = "mean"

// itlRows is an envelope of ITL band rows: the production P/D cell at the
// mean, pooled at the mean, and pooled over every statistic; and a cell of
// too few clusters, which no figure reads.
func itlRows() Envelope {
	row := func(cell, stat string, q float64, clusters int) EstimateBandRow {
		return EstimateBandRow{Source: EstimateITLBand, Family: EstimateTPOT, Statistic: stat, Cell: cell, Q: q,
			Coverage: EstimateCoverage, Clusters: clusters, Figures: 100}
	}
	return Envelope{EstimateBands: []EstimateBandRow{
		row("R=pd,L=long", statMean, 0.2, 6), row("", statMean, 0.1, 9), row("", "", 0.3, 9), row("R=agg", statMean, 0.9, 4),
	}}
}

var (
	pdLong   = ModelClass{ClassAxisRoles: "pd", ClassAxisFitWindow: "long", ClassAxisPods: "multi"}
	aggShort = ModelClass{ClassAxisRoles: "agg", ClassAxisFitWindow: "short"}
)

func TestCalibrateITLBand_WidensEachEdgeByTheClassRow(t *testing.T) {
	a := Answer{Value: 0.020, Band: &Interval{Lo: 0.019, Hi: 0.022, Blocks: 6}, Flags: []Flag{AssumedShape}}
	got := itlRows().CalibrateITLBand(a, statMean, pdLong)
	if got.Value != a.Value || len(got.Flags) != 1 || got.Flags[0] != AssumedShape {
		t.Fatalf("the value or its flags moved: %+v", got)
	}
	b := got.Band
	if b == nil || b.Calibration == nil || b.Calibration.Cell != "R=pd,L=long" || b.Calibration.Statistic != statMean {
		t.Fatalf("band %+v: want the R=pd,L=long mean row named", b)
	}
	if !nearITL(b.Lo, 0.019*math.Exp(-0.2)) || !nearITL(b.Hi, 0.022*math.Exp(0.2)) || b.Blocks != 6 {
		t.Errorf("band [%g, %g] blocks %d, want [%g, %g] blocks 6", b.Lo, b.Hi, b.Blocks, 0.019*math.Exp(-0.2), 0.022*math.Exp(0.2))
	}
	if a.Band.Calibration != nil || a.Band.Lo != 0.019 {
		t.Errorf("the answer given was changed: %+v", *a.Band)
	}
}

// A class with no row of its own, or one of too few clusters, reads the
// pooled row at its statistic, then over every statistic.
func TestCalibrateITLBand_FallsBackToPooled(t *testing.T) {
	for _, c := range []struct {
		name  string
		class ModelClass
		stat  string
		q     float64
		cell  string
	}{
		{"agg cell under 5 clusters", aggShort, statMean, 0.1, ""},
		{"no p90 row of the cell", pdLong, "p90", 0.3, ""},
		{"no class read", nil, statMean, 0.1, ""},
	} {
		got := itlRows().CalibrateITLBand(Answer{Value: 0.02}, c.stat, c.class).Band
		if got == nil || got.Calibration == nil || got.Calibration.Cell != c.cell || got.Calibration.Q != c.q {
			t.Errorf("%s: band %+v, want the pooled row of q %g", c.name, got, c.q)
			continue
		}
		// A figure with no band is banded [v, v] and widened about it.
		if !nearITL(got.Lo, 0.02*math.Exp(-c.q)) || !nearITL(got.Hi, 0.02*math.Exp(c.q)) {
			t.Errorf("%s: [%g, %g], want v e^-q to v e^q", c.name, got.Lo, got.Hi)
		}
	}
}

// The band holds its figure, wherever the bootstrap's sat.
func TestCalibrateITLBand_HoldsItsFigure(t *testing.T) {
	a := Answer{Value: 0.02, Band: &Interval{Lo: 0.021, Hi: 0.024}}
	got := itlRows().CalibrateITLBand(a, statMean, pdLong).Band
	if !(got.Lo <= 0.02 && 0.02 <= got.Hi) || !nearITL(got.Lo, 0.02*math.Exp(-0.2)) {
		t.Errorf("band [%g, %g] about 0.02: want it to hold the figure, its low edge from the figure", got.Lo, got.Hi)
	}
}

func TestCalibrateITLBand_LeavesWhatItCannotBand(t *testing.T) {
	for _, v := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if got := itlRows().CalibrateITLBand(Answer{Value: v}, statMean, pdLong); got.Band != nil {
			t.Errorf("value %v: banded %+v", v, *got.Band)
		}
	}
	if got := (Envelope{}).CalibrateITLBand(Answer{Value: 0.02}, statMean, pdLong); got.Band != nil {
		t.Errorf("no rows: banded %+v", *got.Band)
	}
	// Another source's rows are not an ITL band's.
	e := Envelope{EstimateBands: []EstimateBandRow{{Source: EstimateModel, Family: EstimateTPOT, Q: 0.5, Coverage: 0.8, Clusters: 9, Figures: 9}}}
	if got := e.CalibrateITLBand(Answer{Value: 0.02}, statMean, pdLong); got.Band != nil {
		t.Errorf("a model row banded an ITL band: %+v", *got.Band)
	}
}

// An axis row still reads as before beside the cell rows: a cell row is
// never read as pooled, nor an axis row as a cell.
func TestEstimateBand_CellRowsBesideAxisRows(t *testing.T) {
	e := Envelope{EstimateBands: []EstimateBandRow{
		{Source: EstimateModel, Family: EstimateTPOT, Axis: AxisRole, Value: "pd", Q: 0.4, Coverage: 0.8, Clusters: 6, Figures: 9},
		{Source: EstimateModel, Family: EstimateTPOT, Cell: "R=pd,L=long", Q: 0.7, Coverage: 0.8, Clusters: 6, Figures: 9},
		{Source: EstimateModel, Family: EstimateTPOT, Q: 0.1, Coverage: 0.8, Clusters: 9, Figures: 9},
	}}
	if r, _ := e.EstimateBand(EstimateModel, "", EstimateTPOT, statMean, map[string]string{AxisRole: "pd", ClassAxisFitWindow: "long"}); r.Q != 0.7 {
		t.Errorf("pd long: q %g, want the widest of its axis and its cell rows, 0.7", r.Q)
	}
	if r, _ := e.EstimateBand(EstimateModel, "", EstimateTPOT, statMean, map[string]string{AxisRole: "pd"}); r.Q != 0.4 {
		t.Errorf("pd: q %g, want its axis row, 0.4", r.Q)
	}
	if r, _ := e.EstimateBand(EstimateModel, "", EstimateTPOT, statMean, map[string]string{AxisRole: "agg"}); r.Q != 0.1 {
		t.Errorf("agg: q %g, want the pooled row, 0.1", r.Q)
	}
}

func TestParseEnvelope_RefusesABadITLBandRow(t *testing.T) {
	for name, row := range map[string]string{
		"a cell that does not parse": `{"source":"itl-band","family":"tpot","cell":"R=nope","logQuantile":0.1,"coverage":0.8,"clusters":5,"figures":9}`,
		"an axis and a cell":         `{"source":"model","family":"tpot","axis":"R","value":"pd","cell":"R=pd","logQuantile":0.1,"coverage":0.8,"clusters":5,"figures":9}`,
		"a TTFT ITL band":            `{"source":"itl-band","family":"ttft","logQuantile":0.1,"coverage":0.8,"clusters":5,"figures":9}`,
		"an ITL band with a side":    `{"source":"itl-band","bound":"atLeast","family":"tpot","logQuantile":0.1,"coverage":0.8,"clusters":5,"figures":9}`,
		"an ITL band on an axis":     `{"source":"itl-band","family":"tpot","axis":"R","value":"pd","logQuantile":0.1,"coverage":0.8,"clusters":5,"figures":9}`,
		"a held-out coverage past 1": `{"source":"itl-band","family":"tpot","logQuantile":0.1,"coverage":0.8,"heldOutCoverage":1.01,"clusters":5,"figures":9}`,
	} {
		if _, err := ParseEnvelope([]byte(`{"rows":[],"estimateBands":[` + row + `]}`)); err == nil || !strings.Contains(err.Error(), "estimate band 0") {
			t.Errorf("%s: err %v, want the row refused", name, err)
		}
	}
	if _, err := ParseEnvelope([]byte(`{"rows":[],"estimateBands":[{"source":"itl-band","family":"tpot","statistic":"mean","cell":"R=pd,L=long","logQuantile":0.1,"coverage":0.8,"heldOutCoverage":0.79,"clusters":5,"figures":9}]}`)); err != nil {
		t.Errorf("a good ITL band row: %v", err)
	}
}

func nearITL(a, b float64) bool { return math.Abs(a-b) <= 1e-12*math.Max(1, math.Abs(b)) }

// The shipped rows are the held-out calibration's, scored once per MoE class
// (release-tools bands/prereg.md): the class cells M=moe-ep (the production
// P/D days, five clusters, marked wide since each fold held four) and
// M=unknown (the lab recordings), and the pool, each at the mean and over
// every statistic; a class with no cell reads the pool.
func TestDefaultEnvelope_ITLBandRows(t *testing.T) {
	e := DefaultEnvelope()
	for _, c := range []struct {
		class ModelClass
		stat  string
		cell  string
		q     float64
	}{
		{ModelClass{ClassAxisRoles: "pd", ClassAxisMoE: "moe-ep", ClassAxisFitWindow: "long"}, statMean, "M=moe-ep", 0.1476},
		{ModelClass{ClassAxisRoles: "pd", ClassAxisMoE: "moe-ep"}, "p90", "M=moe-ep", 0.1476},
		{ModelClass{ClassAxisRoles: "pd", ClassAxisMoE: "unknown", ClassAxisFitWindow: "short"}, statMean, "M=unknown", 0.4747},
		{ModelClass{ClassAxisRoles: "agg", ClassAxisMoE: "dense"}, "p95", "", 0.2745},
	} {
		r, ok := e.ITLBandCalibration(c.stat, c.class)
		if !ok || r.Cell != c.cell || r.Q != c.q || !(r.HeldOutCoverage > 0) {
			t.Errorf("%s %s: row %+v (ok %v), want cell %q q %g with a held-out coverage", c.class, c.stat, r, ok, c.cell, c.q)
		}
	}
}
