package itl

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sequenceReadings is readings of a step that costs b + an*n per token at n
// sequences, 0.001 of fill a sequence, n from lo to hi in even
// steps, each repeated sequenceRepeats times, with relative noise.
// sequenceRepeats is how many readings each n of sequenceReadings holds.
const sequenceRepeats = 12

func sequenceReadings(b, an float64, lo, hi float64, steps int, noise float64, seed uint64) *SequenceReadings {
	r := rand.New(rand.NewPCG(seed, 1))
	var s SequenceReadings
	for i := range steps {
		n := lo + (hi-lo)*float64(i)/float64(steps-1)
		for range sequenceRepeats {
			t := (b + an*n) * (1 + noise*(r.Float64()-0.5))
			s.Note(SequenceReading{Sequences: n, Fill: n * 1000 / 1e6, ITLSec: t})
		}
	}
	return &s
}

// The line by sequences recovers B and A_n on three engine classes (#512's
// cases, now shared), and refuses what does not identify it, saying why.
func TestSequenceLine_RecoversTheLineAndRefusesWhatDoesNotIdentifyIt(t *testing.T) {
	for _, c := range []struct {
		name          string
		b, an, lo, hi float64
	}{
		{"small dense", 0.008, 0.0003, 1, 64},
		{"large dense", 0.020, 0.0002, 2, 200},
		{"MoE", 0.0044, 0.00042, 1, 28},
	} {
		l := sequenceReadings(c.b, c.an, c.lo, c.hi, 40, 0.05, 1).Fit(false)
		require.True(t, l.Identified(), "%s: %s", c.name, l.Why)
		assert.InEpsilon(t, c.b, l.Line.B, 0.1, c.name)
		assert.InEpsilon(t, c.an, l.Line.A, 0.1, c.name)
	}
	for _, c := range []struct {
		name   string
		s      *SequenceReadings
		reason string
	}{
		{"under 4x", sequenceReadings(0.008, 0.0003, 6, 20, 30, 0.05, 2), "under 4x"},
		{"two groups", sequenceReadings(0.008, 0.0003, 4, 15, 30, 0.05, 3), "2 groups"},
		{"falling", sequenceReadings(0.020, -0.0001, 1, 64, 30, 0.0, 4), "does not rise"},
		{"empty", &SequenceReadings{}, "0 groups"},
	} {
		l := c.s.Fit(false)
		assert.False(t, l.Identified(), c.name)
		assert.Contains(t, l.Why, c.reason, c.name)
	}
}

// At one request shape fill and sequences are one axis: the VIF is infinite
// and the readings are collinear. Two shapes at the same fills move them
// apart, and each axis's R^2 says which carries the ITL.
func TestSequenceLine_CollinearAtOneShapeApartAtTwo(t *testing.T) {
	one := sequenceReadings(0.008, 0.0003, 1, 64, 40, 0.05, 5).Fit(false)
	assert.True(t, math.IsInf(one.VIF, 1) || one.VIF > 1e6, "VIF %g", one.VIF)
	assert.True(t, one.Collinear())

	// Two shapes: KV a sequence 1000 and 8000 tokens, so the fill of n
	// sequences differs eightfold; the step follows n.
	var s SequenceReadings
	r := rand.New(rand.NewPCG(6, 1))
	for _, kv := range []float64{1000, 8000} {
		for i := range 40 {
			n := 1 + 63*float64(i)/39
			for range 12 {
				s.Note(SequenceReading{Sequences: n, Fill: n * kv / 1e6, ITLSec: (0.008 + 0.0003*n) * (1 + 0.05*(r.Float64()-0.5))})
			}
		}
	}
	two := s.Fit(false)
	require.True(t, two.Identified(), two.Why)
	assert.False(t, two.Collinear(), "VIF %g", two.VIF)
	assert.Greater(t, two.R2Sequences, two.R2Fill)
	assert.Greater(t, two.R2Sequences, 0.9)
}

// An aggregated pod's ITL is its decode step stretched by 1/(1 - R_p*b): the
// deflated line recovers the decode step from one shape, b read at the
// fewest sequences.
func TestSequenceLine_DeflatedRecoversTheDecodeStep(t *testing.T) {
	const b, an, bp = 0.006, 0.0002, 2e-5 // 20 us a prefill token
	var s SequenceReadings
	for i := range 40 {
		n := 2 + 62*float64(i)/39
		rp := 400 * n // prefill tokens a second rise with the load
		rho := rp * bp
		for range 12 {
			s.Note(SequenceReading{Sequences: n, Fill: n * 1000 / 1e7, ITLSec: (b + an*n) / (1 - rho),
				PrefillRead: true, PrefillTokenRate: rp, PrefillSecPerToken: bp})
		}
	}
	l := s.Fit(false)
	require.True(t, l.Identified(), l.Why)
	require.True(t, l.DeflatedIdentified(), l.DeflatedWhy)
	assert.InEpsilon(t, bp, l.PrefillSecPerToken, 1e-9)
	// The group means are of (b + an*n)(1 - rho) / (1 - rho) = b + an*n.
	assert.InEpsilon(t, b, l.Deflated.B, 1e-6)
	assert.InEpsilon(t, an, l.Deflated.A, 1e-6)
	assert.Greater(t, l.Line.A, l.Deflated.A, "the stretched line's slope holds the share")

	// A group whose readings did not read R_p refuses the deflated line,
	// and leaves the line by sequences as it was.
	var u SequenceReadings
	for i := range 40 {
		n := 2 + 62*float64(i)/39
		for range 12 {
			u.Note(SequenceReading{Sequences: n, Fill: n * 1000 / 1e7, ITLSec: b + an*n, PrefillSecPerToken: bp})
		}
	}
	ul := u.Fit(false)
	require.True(t, ul.Identified())
	assert.False(t, ul.DeflatedIdentified())
	assert.Contains(t, ul.DeflatedWhy, "read no prefill token rate")
}
