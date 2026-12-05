package whatif

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// everyReason is every refusal reason this package returns. A reason added
// to the package and not here fails TestAlwaysAnswer_InventoryCoversEveryReason.
var everyReason = []Reason{
	NoLine, PinnedDefaultB, NoCapacity, NoBatchCap, NoTraffic, TokenGapPercentile, NoTPOTHistogram,
	TPOTQuantileUnbounded, TPOTBucketTooWide, TargetBelowFloor, TargetNearFloor, Saturated, NoDecodeReplicas,
	MalformedHistogram, TooManySlots, InvalidInput, NoPrefillCapacity, NoFixedLatency, NoImbalance,
	NoPrefillReplicas, FlowControlUnknown, AboveDecodeOnset, DecodeTTFTUnderLoad, PastLowerBoundKnee, KVBelowContext,
}

// The inventory (release notes: NOTES-always-answer.md): every reason is
// answered, as a rate and as a latency, with a figure and a band at the safe
// edge, flagged AnsweredRefusal and Refused<Reason>; only the documented
// exceptions stand. The rate is never above its at-least rate; the latency
// never under its at-least latency; each answer writes to JSON (no +Inf).
func TestAlwaysAnswer_EveryReasonAFigureAndABandOrTheException(t *testing.T) {
	exceptions := map[Reason]bool{InvalidInput: true, TokenGapPercentile: true}
	for _, r := range everyReason {
		for _, atLeast := range []float64{0, 0.25} {
			u := Unanswerable{Reason: r, Detail: "d"}
			rate := AnswerRefused(u, atLeast, true)
			tpot := AnswerRefusedLatency(u, atLeast, false)
			ttft := AnswerRefusedLatency(u, atLeast, true)
			if exceptions[r] {
				assert.Equal(t, Result(u), rate, "%s stands as a rate", r)
				assert.Equal(t, Result(u), tpot, "%s stands as a TPOT", r)
				assert.Equal(t, Result(u), ttft, "%s stands as a TTFT", r)
				assert.True(t, Stands(r), r)
				continue
			}
			assert.False(t, Stands(r), r)

			a, ok := rate.(Answer)
			require.True(t, ok, "%s: rate answered", r)
			require.NotNil(t, a.Band, r)
			assert.True(t, a.Band.Lo <= a.Value && a.Value <= a.Band.Hi, "%s: rate inside its band", r)
			assert.LessOrEqual(t, a.Value, atLeast, "%s: rate at or under the at-least rate", r)
			assert.True(t, a.HasFlag(AnsweredRefusal) && a.HasFlag(RefusedReason(r)), r)

			l, ok := tpot.(Answer)
			require.True(t, ok, "%s: TPOT answered", r)
			require.NotNil(t, l.Band, r)
			assert.True(t, l.Band.Lo <= l.Value && l.Value <= l.Band.Hi, "%s: TPOT inside its band", r)
			assert.GreaterOrEqual(t, l.Value, atLeast, "%s: TPOT at or above the at-least latency", r)
			assert.True(t, l.HasFlag(AnsweredRefusal) && l.HasFlag(RefusedReason(r)), r)
			switch {
			case PastCapacity(r):
				assert.Equal(t, UnboundedLatency, l.Value, "%s: past capacity is unbounded", r)
				assert.True(t, l.HasFlag(LatencyUnbounded), r)
			case atLeast > 0:
				assert.InDelta(t, atLeast*AlwaysAnswerFactor, l.Value, 1e-12, r)
				assert.Equal(t, atLeast, l.Band.Lo, r)
				assert.True(t, l.HasFlag(LatencyAtLeast), r)
			default:
				assert.Equal(t, UnboundedLatency, l.Value, r)
				assert.True(t, l.HasFlag(NothingKnown) && l.HasFlag(LatencyUnbounded), r)
			}

			tt, ok := ttft.(TTFT)
			require.True(t, ok, "%s: TTFT answered", r)
			require.NotNil(t, tt.Fallback, "%s: the TTFT's band", r)
			assert.Equal(t, l.Value, tt.Seconds, r)
			assert.Equal(t, r, tt.Fallback.Refused, r)
			assert.True(t, tt.Fallback.Lo <= tt.Seconds && tt.Seconds <= tt.Fallback.Hi, "%s: TTFT inside its band", r)

			for _, x := range []any{a, l, tt} {
				_, err := json.Marshal(x)
				require.NoError(t, err, "%s writes to JSON", r)
			}
		}
	}
}

// A latency answered at its safe edge misses any target a sizer asks of it
// where it is unbounded, and a TTFT meets no target under its at-least.
func TestAnswerRefusedLatency_MeetsNoTargetItCannotProve(t *testing.T) {
	sat := AnswerRefusedLatency(Unanswerable{Reason: Saturated}, 0.2, true)
	met, known := TTFTMeets(sat, TTFTTarget{Seconds: 10})
	assert.False(t, met)
	assert.True(t, known, "a saturated TTFT is a known miss")
	gap := AnswerRefusedLatency(Unanswerable{Reason: NoFixedLatency}, 0.2, true)
	met, _ = TTFTMeets(gap, TTFTTarget{Seconds: 0.25})
	assert.False(t, met, "0.2 x 1.57 is over 0.25")
}

// everyReason names every Reason constant the package declares, so a new
// refusal is answered or listed as an exception before it ships.
func TestAlwaysAnswer_InventoryCoversEveryReason(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	require.NoError(t, err)
	declared := map[string]bool{}
	for _, p := range pkgs {
		for _, f := range p.Files {
			for _, d := range f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.CONST {
					continue
				}
				for _, s := range g.Specs {
					v := s.(*ast.ValueSpec)
					if id, ok := v.Type.(*ast.Ident); ok && id.Name == "Reason" {
						for _, n := range v.Names {
							declared[n.Name] = true
						}
					}
				}
			}
		}
	}
	require.NotEmpty(t, declared, "the parse found the package's reasons")
	listed := map[string]bool{}
	for _, r := range everyReason {
		listed[string(r)] = true
	}
	assert.Equal(t, declared, listed)
}

// AtLeastLatency descends from the rate to the highest lower rate a price
// answers, and is 0 where none does.
func TestAtLeastLatency_TheHighestLowerRateAnswered(t *testing.T) {
	knee := 10.0
	price := func(x float64) Result {
		if x >= knee {
			return Unanswerable{Reason: Saturated}
		}
		return Answer{Value: 1 / (knee - x)}
	}
	got := AtLeastLatency(price, 20)
	// 20 x 0.8^4 = 8.192 is the first rate under the knee.
	assert.InDelta(t, 1/(knee-8.192), got, 1e-12)
	assert.Zero(t, AtLeastLatency(func(float64) Result { return Unanswerable{Reason: NoLine} }, 20))
	assert.Zero(t, AtLeastLatency(price, 0))
	ttft := func(x float64) Result { return TTFT{Seconds: x} }
	assert.InDelta(t, 8.0, AtLeastLatency(ttft, 10), 1e-12, "a TTFT's seconds")
}
