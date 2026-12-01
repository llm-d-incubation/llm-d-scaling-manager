package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// identTruth is the model syntheticSteps draws from, with a spread of 1.5.
func identTruth() RankMixture {
	m := RankMixture{S0: 0.25, V: 20000, Shares: []float64{0.3, 0.25, 0.25, 0.2}, A0: 0.4, Spread: 1.5,
		KV: KVDeferral{P0: 0.02, P1: 0.3, M0: 0.3, M1: 1.2, Known: true, RhoLo: 0, RhoHi: 1}}
	m.BetaOverhead, m.BetaDecode = 4e-6, 3e-6
	m.Beta = m.BetaOverhead + m.BetaDecode
	return m
}

// Under the identifiability rule the spread is fitted on a window shorter
// than MinSpreadFitWindow (8 h here) and recovered; at the default it is 1,
// not calibrated. The variant does not read the rule.
func TestIdentSpread_FitsTheSpreadOnAShortWindow(t *testing.T) {
	steps := syntheticSteps(t, identTruth(), 96)
	def, dd, err := FitRankMixture(steps, RankMixtureSwitches{}.Options(4))
	require.NoError(t, err)
	assert.True(t, dd.SpreadDefaulted, "8 h is under the 12 h default")
	assert.Equal(t, 1.0, def.Spread)

	o := RankMixtureSwitches{IdentSpread: true}.Options(4)
	assert.Zero(t, o.MinSpreadSpan)
	assert.True(t, o.IdentSpread)
	m, diag, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	assert.False(t, diag.SpreadDefaulted)
	assert.False(t, diag.SpreadUnidentified)
	assert.InDelta(t, 1.5, m.Spread, 0.15)

	nl := RankMixtureSwitches{IdentSpread: true, NLLine: true}.Options(4)
	assert.Equal(t, MinSpreadFitWindow, nl.MinSpreadSpan, "the variant keeps its window")
	assert.False(t, nl.IdentSpread)
}

// Where the folds cannot solve for the spread (the window's p90 past what
// any spread up to MaxSpread gives), the rule prices a spread of 1, says so,
// and A0, refitted at 1, holds the mean: it does not go negative as at the
// bound. Without the rule the spread is the bound.
func TestIdentSpread_AnUnsolvedSpreadIsOne(t *testing.T) {
	steps := syntheticSteps(t, identTruth(), 96)
	for i := range steps {
		steps[i].RouterP90 *= 4
	}
	o := RankMixtureOptions{SpreadFloor: MinSpread}
	bound, bd, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	assert.True(t, bd.SpreadAtBound)
	assert.Equal(t, MaxSpread, bound.Spread)
	assert.False(t, bd.SpreadUnidentified)

	o.IdentSpread = true
	m, diag, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	assert.True(t, diag.SpreadUnidentified)
	assert.False(t, diag.SpreadAtBound)
	assert.Equal(t, 1.0, m.Spread)
	assert.Equal(t, []float64{MaxSpread, MaxSpread}, diag.FoldSpread, "the folds' own fits are reported as they came")
	assert.Positive(t, m.A0)
}

// A report fitted under the rule whose spread was not solved does not
// abstain for it, and every figure carries RankMixtureSpreadUnidentified;
// the same report without the rule abstains, as before.
func TestIdentSpread_UnidentifiedDoesNotAbstain(t *testing.T) {
	rep := func(unident bool) *RankMixtureFitted {
		return &RankMixtureFitted{Report: RankMixtureReport{Spread: 1, FoldSpread: []float64{MaxSpread, MaxSpread}, Slots: 4,
			A0: 0.4, Beta: 1e-5, IdentSpread: unident, SpreadUnidentified: unident}}
	}
	assert.Contains(t, rep(false).Identified().Report.Abstained, "spread not identified")
	r := rep(true).Identified().Report
	assert.Empty(t, r.Abstained)
	assert.Equal(t, []Flag{RankMixtureSpreadUnidentified}, r.ShortFlags())
	r.ShortFitWindow = true
	assert.Equal(t, []Flag{RankMixtureShortFitWindow, RankMixtureSpreadUnidentified}, r.ShortFlags())
	assert.Nil(t, RankMixtureReport{}.ShortFlags())
}

// With no prompt term (Beta 0, NoPrompt) there is no spread to fit: under
// the rule the spread stays 1 and is not reported unidentified, however far
// the window's p90 is from what the model gives.
func TestIdentSpread_NoPromptTermIsNotUnidentified(t *testing.T) {
	steps := syntheticSteps(t, identTruth(), 96)
	for i := range steps {
		steps[i].RouterP90 *= 4
	}
	m, diag, err := FitRankMixture(steps, RankMixtureOptions{SpreadFloor: MinSpread, IdentSpread: true, NoPrompt: true})
	require.NoError(t, err)
	require.Zero(t, m.Beta, "no prompt term")
	assert.False(t, diag.SpreadUnidentified)
	assert.False(t, diag.SpreadAtBound)
	assert.Equal(t, 1.0, m.Spread)
}
