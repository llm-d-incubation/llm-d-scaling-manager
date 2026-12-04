package whatif

import (
	"strings"
	"testing"
)

// A class's row is read where the class has one, the pooled row otherwise,
// and the constant only where nothing is calibrated.
func TestDecodeFallbackBandFor_ClassThenPooledThenConstant(t *testing.T) {
	old := DecodeFallbackBands
	t.Cleanup(func() { DecodeFallbackBands = old })
	DecodeFallbackBands = []FallbackBand{{Cell: "moe-ep", Factor: 2, Clusters: 3}, {Cell: "", Factor: 2.5, Clusters: 20}}
	if b := DecodeFallbackBandFor("moe-ep"); b.Factor != 2 {
		t.Fatalf("moe-ep read %+v", b)
	}
	if b := DecodeFallbackBandFor("dense"); b.Factor != 2.5 {
		t.Fatalf("dense read %+v, want the pooled row", b)
	}
	DecodeFallbackBands = nil
	if b := DecodeFallbackBandFor("dense"); b != DecodeFallbackBand {
		t.Fatalf("nothing calibrated read %+v, want DecodeFallbackBand", b)
	}
}

// A class band of fewer than MinCalibrationClusters clusters is wide
// whatever its factor, and says so; the old constant, which names no
// clusters, keeps its reading.
func TestFallbackBand_WideOnFewClusters(t *testing.T) {
	thin := FallbackBand{Cell: "moe-ep", Factor: 1.8, Coverage: 0.9, Figures: 100, Recordings: 3, Clusters: 3}
	if !thin.Wide() {
		t.Fatal("a 3-cluster class band is not wide")
	}
	if !strings.Contains(thin.Words(), "wide: fewer than 5 clusters") {
		t.Fatalf("words %q do not say why it is wide", thin.Words())
	}
	if (FallbackBand{Factor: 1.8, Clusters: MinCalibrationClusters}).Wide() {
		t.Fatal("a band of the minimum clusters and a narrow factor is wide")
	}
	if DecodeFallbackBand.Wide() {
		t.Fatal("the constant's reading moved")
	}
	if (FallbackBand{Factor: 3.2, Clusters: 9}).Wide() == false {
		t.Fatal("a factor over EstimateWideFactor is not wide")
	}
}

// The prior is its class's row, else pooled, else none.
func TestDecodeClassPriorFor_ClassThenPooled(t *testing.T) {
	old := DecodeClassPriors
	t.Cleanup(func() { DecodeClassPriors = old })
	DecodeClassPriors = []DecodePrior{{Cell: "moe-ep", Ratio: 1}, {Cell: "", Ratio: 3}}
	if p, ok := DecodeClassPriorFor("moe-ep"); !ok || p.Ratio != 1 {
		t.Fatalf("moe-ep read %+v %v", p, ok)
	}
	if p, ok := DecodeClassPriorFor("unknown"); !ok || p.Ratio != 3 {
		t.Fatalf("unknown read %+v %v, want the pooled row", p, ok)
	}
	DecodeClassPriors = []DecodePrior{{Cell: "moe-ep", Ratio: 1}}
	if _, ok := DecodeClassPriorFor("dense"); ok {
		t.Fatal("a prior with no row and no pooled row")
	}
}
