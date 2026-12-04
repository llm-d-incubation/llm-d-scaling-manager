package whatif

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// curveRanks is the ranks of every step curveSteps builds.
const curveRanks = 4

// curveSteps is count steps of curveRanks ranks whose busiest rank's share
// over the mean is ratio(u), u the step's requests a second a rank, the
// other ranks even: total rates from 2 to 8 requests a second (u 0.5 to 2),
// each rank's prefill time its M/G/1-PS mean on S(x) = 0.05 s +
// x / 20000 tok/s, so FitCore's service line fits.
func curveSteps(count int, ratio func(u float64) float64) []MixtureStep {
	const n = curveRanks
	t0 := time.Unix(1_000_000, 0)
	out := make([]MixtureStep, 0, count)
	for i := range count {
		rate := 2 + 6*float64(i%13)/12
		xm := 1500 + 100*float64(i%7)
		es := 0.05 + xm/20000
		top := ratio(rate/float64(n)) / float64(n)
		ranks := make([]MixtureRank, n)
		for k := range ranks {
			p := (1 - top) / float64(n-1)
			if k == 0 {
				p = top
			}
			lam := rate * p
			ranks[k] = MixtureRank{Rate: lam, PrefillTime: es / (1 - lam*es), Computed: xm, Prompt: 4 * xm}
		}
		out = append(out, MixtureStep{At: t0.Add(time.Duration(i) * 5 * time.Minute), Rate: rate, Ranks: ranks,
			Computed: expHist(xm), Prompt: expHist(4 * xm)})
	}
	return out
}

func falling(u float64) float64 { return 1 + 0.6*math.Pow(u, -0.5) }

// The fit recovers a ratio that falls as 1 + C u^-K, and holds it at the
// rows' 5th and 95th percentile loads: past the busiest the ratio is r(UHi),
// the floor, and under the quietest r(ULo).
func TestShareLoadCurve_RecoversAFallingRatio(t *testing.T) {
	c := fitShareLoadCurve(curveSteps(48, falling), 4)
	require.True(t, c.Identified(), c.Refused)
	assert.InDelta(t, 0.6, c.C, 1e-9)
	assert.InDelta(t, 0.5, c.K, 1e-9)
	assert.Equal(t, 48, c.Rows)
	// The 5th and 95th percentiles of the loads 0.5 to 2 the steps cycle
	// through (type 7, on 13 levels).
	assert.InDelta(t, 0.5, c.ULo, 0.05)
	assert.InDelta(t, 2, c.UHi, 0.05)
	assert.InDelta(t, falling(1), c.At(1), 1e-9)
	assert.Equal(t, c.At(c.UHi), c.At(100), "held at the floor past the fit's busiest loads")
	assert.Equal(t, c.At(c.ULo), c.At(0.01), "held under its quietest")
	assert.Greater(t, c.At(c.ULo), c.At(c.UHi))
}

// The curve is refused, and v2 keeps its mean profile, where the ratio does
// not fall with the load, where too few steps read it, and where the steps
// sit at about one load.
func TestShareLoadCurve_Refusals(t *testing.T) {
	flat := func(float64) float64 { return 1.3 }
	rising := func(u float64) float64 { return 1 + 0.2*u }
	for name, c := range map[string]ShareLoadCurve{
		"flat":    fitShareLoadCurve(curveSteps(48, flat), 4),
		"rising":  fitShareLoadCurve(curveSteps(48, rising), 4),
		"too few": fitShareLoadCurve(curveSteps(MinShareCurveRows-1, falling), 4),
	} {
		assert.False(t, c.Identified(), name)
		assert.NotEmpty(t, c.Refused, name)
	}
	one := curveSteps(48, falling)
	for i := range one {
		for k := range one[i].Ranks {
			one[i].Ranks[k].Rate *= 4 / one[i].Rate
		}
		one[i].Rate = 4
	}
	c := fitShareLoadCurve(one, 4)
	assert.False(t, c.Identified())
	assert.Contains(t, c.Refused, "span")
	assert.False(t, ShareLoadCurve{}.Identified(), "the zero value is not fitted")
}

// The profile on the curve keeps its order and its sum, its busiest share
// is r(u)/n, and no share falls below 0 where the curve asks for more
// spread than the profile can give.
func TestSharesOnCurve_ScalesTheProfile(t *testing.T) {
	m := RankMixture{Shares: []float64{0.4, 0.3, 0.2, 0.1},
		ShareCurve: ShareLoadCurve{C: 0.6, K: 0.5, ULo: 0.25, UHi: 4, Rows: 48}}
	for _, rate := range []float64{1, 2, 4, 8, 16} {
		s := m.sharesAt(rate)
		var sum float64
		for i, p := range s {
			sum += p
			assert.GreaterOrEqual(t, p, 0.0)
			if i > 0 {
				assert.LessOrEqual(t, p, s[i-1])
			}
		}
		assert.InDelta(t, 1, sum, 1e-12, "rate %g", rate)
		// g = (r - 1)/0.6 is capped at 0.25/0.15, where the least share is
		// 0: at r up to 2 the busiest share is r(u)/n.
		if r := m.ShareCurve.At(rate / 4); r <= 2 {
			assert.InDelta(t, r/4, s[0], 1e-12, "rate %g: busiest share r(u)/n", rate)
		}
	}
	// At u = 0.25, r = 2.2: g = 1.2/0.6 = 2 would put the least share at
	// 0.25 - 0.15*2 < 0; it is capped where the least share is 0.
	s := m.sharesAt(1)
	assert.InDelta(t, 0, s[3], 1e-12)
	assert.InDelta(t, 0.25+0.15*0.25/0.15, s[0], 1e-12)
	// An even profile has no spread to scale.
	even := RankMixture{Shares: []float64{0.25, 0.25, 0.25, 0.25}, ShareCurve: m.ShareCurve}
	assert.Equal(t, even.Shares, even.sharesAt(2))
}

// Issue #482's acceptance: on a window whose imbalance falls with the load,
// the switch prices a light load at the light-load ratio and a heavy one at
// the heavy-load ratio. Off (the negative control), both price the window's
// mean profile, the light load less lopsided than it was measured and the
// heavy one more.
func TestShareLoadCurve_ALightLoadPricesTheLightRatio(t *testing.T) {
	steps := curveSteps(48, falling)
	o := RankMixtureOptions{NoKV: true, NoPrompt: true}
	off, _, err := FitCore(steps, o)
	require.NoError(t, err)
	o.ShareLoadCurve = true
	on, _, err := FitCore(steps, o)
	require.NoError(t, err)
	require.True(t, on.ShareCurve.Identified(), on.ShareCurve.Refused)
	assert.Equal(t, off.Shares, on.Shares, "the mean profile is the same; only the profile priced moves")

	light, heavy := 2.0, 8.0 // u 0.5 and 2 requests a second a rank
	assert.InDelta(t, falling(0.5), 4*on.sharesAt(light)[0], 0.01)
	assert.InDelta(t, falling(2), 4*on.sharesAt(heavy)[0], 0.01)
	assert.Equal(t, off.Shares, off.sharesAt(light))
	assert.Equal(t, off.Shares, off.sharesAt(heavy))
	assert.Less(t, 4*off.sharesAt(light)[0], falling(0.5), "off: a light load priced less lopsided than measured")
	assert.Greater(t, 4*off.sharesAt(heavy)[0], falling(2), "off: a heavy load priced more lopsided than measured")

	// The draws read the profile priced: the busiest rank's utilization at
	// the heavy load is lower with the curve.
	h := pointHist(1500)
	on.V, off.V = 20000, 20000
	don, u := on.Draws(heavy, h, h, 4000)
	require.Nil(t, u)
	doff, u := off.Draws(heavy, h, h, 4000)
	require.Nil(t, u)
	assert.Less(t, don.Checks.Rho[0], doff.Checks.Rho[0])
}

// The switch reaches v2's fit only: the variant reads its shares at the load
// already (SharesAtLoad, which comes first), and the aggregated model does
// not read it.
func TestShareLoadCurve_V2Only(t *testing.T) {
	assert.False(t, RankMixtureSwitches{}.Options(4).ShareLoadCurve, "the zero value is off")
	assert.True(t, DefaultRankMixtureShareLoadCurve, "the planner's default, provisional: client CV")
	assert.True(t, RankMixtureSwitches{ShareLoadCurve: true}.Options(4).ShareLoadCurve)
	assert.False(t, RankMixtureSwitches{ShareLoadCurve: true, NLLine: true}.Options(4).ShareLoadCurve)
	assert.False(t, RankMixtureSwitches{ShareLoadCurve: true, Agg: true}.Options(4).ShareLoadCurve)
	steps := curveSteps(48, falling)
	m, _, err := FitCore(steps, RankMixtureOptions{NoKV: true, NoPrompt: true, ShareLoadCurve: true, SharesAtLoad: true})
	require.NoError(t, err)
	assert.Zero(t, m.ShareCurve, "with SharesAtLoad the curve is not fitted")
	assert.NotNil(t, m.ShareRows)
}

// The assumed line names the curve where it priced and why not where it
// was refused, and is the default's without the switch.
func TestRankMixture_AssumedNamesTheShareCurve(t *testing.T) {
	m := RankMixture{S0: 0.1, V: 10000, Shares: []float64{0.6, 0.4}, Spread: 1}
	base := m.Assumed()
	assert.NotContains(t, base, "busiest share over the mean 1 +")
	m.ShareCurve = ShareLoadCurve{C: 0.6, K: 0.5, ULo: 0.5, UHi: 2, Rows: 48}
	assert.Contains(t, m.Assumed(), "the busiest share over the mean 1 + 0.6 u^-0.5")
	assert.True(t, strings.HasPrefix(m.Assumed(), base))
	m.ShareCurve.Refused = "the busiest share does not fall with the load (exponent 0.1)"
	assert.Contains(t, m.Assumed(), "is not priced (the busiest share does not fall")
}
