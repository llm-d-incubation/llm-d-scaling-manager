package whatif

import (
	"testing"
)

// The floors by count were read on the window's own requests: a floor at n
// sequences holds those sequences' context. At the same n sequences, a
// request a quarter as long holds a quarter of the KV, so its step does not
// pay the attention the floor was read with: where the floor holds the long
// request's TPOT up, the short one's is lower, by the line's slope times the
// fill the shorter context frees. At the readings' own length
// BelowBand.KVPerRequest changes nothing, to the bit. The negative control
// is the floor read as if every length held the readings' context: at
// every count the short request stepped exactly as slowly as the long one,
// and a short shape extrapolated from long readings needed more decode
// replicas than the readings' own shape.
func TestAShorterRequestStepsFasterAtTheFloorByCount(t *testing.T) {
	own := liveFallbackDecode(4)
	long := liveFallbackDecode(4)
	long.BelowBand.KVPerRequest = long.KVPerRequest
	short := liveFallbackDecode(4)
	short.KVPerRequest = long.KVPerRequest / 4
	short.BelowBand.KVPerRequest = long.KVPerRequest
	bound := 0
	for _, n := range []float64{2, 3, 4, 6, 8, 12} {
		kl, ks := n*long.KVPerRequest/long.CapacityTokens, n*short.KVPerRequest/short.CapacityTokens
		if got := CappedSequences(ks, short.CapacityTokens, short.KVPerRequest, float64(short.ReplicaCap)); got < n-1e-9 || got > n+1e-9 {
			t.Fatalf("fill %.6f holds %.4f short sequences, want %g", ks, got, n)
		}
		to, tl, ts := own.MeanTPOT(kl), long.MeanTPOT(kl), short.MeanTPOT(ks)
		if tl != to {
			t.Errorf("%g sequences: at the readings' own length the mean TPOT is %.6f ms, %.6f ms with none stated", n, 1000*tl, 1000*to)
		}
		if ts > tl {
			t.Errorf("%g sequences: a request a quarter as long reads %.4f ms, above the long one's %.4f ms", n, 1000*ts, 1000*tl)
		}
		if line := long.Line.A*long.seenFill(kl) + long.Line.B; tl > line {
			bound++
			if !(ts < tl) {
				t.Errorf("%g sequences: the floor holds the long request at %.4f ms (its line %.4f ms), and one a quarter as long steps as slowly, %.4f ms",
					n, 1000*tl, 1000*line, 1000*ts)
			}
		}
	}
	if bound == 0 {
		t.Fatal("the floor held no count up: the test checks nothing")
	}
}
