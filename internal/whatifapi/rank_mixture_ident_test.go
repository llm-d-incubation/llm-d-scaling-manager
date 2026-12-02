package whatifapi

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// identCount is the TTFT figures the model priced in out, and those of them
// carrying flag.
func identCount(out *BacktestResponse, flag whatif.Flag) (priced, flagged int) {
	for _, st := range out.Steps {
		for _, p := range st.TTFT {
			if slices.Contains(p.Predicted.Flags, string(whatif.RankMixtureTTFT)) && p.Predicted.Value != nil {
				priced++
				if slices.Contains(p.Predicted.Flags, string(flag)) {
					flagged++
				}
			}
		}
	}
	return priced, flagged
}

// On a 2 h fit window v2 abstains at the default for the uncalibrated
// spread; with RankMixtureIdentSpread it fits the spread on the window,
// does not abstain for it, says the window is short, and flags every TTFT
// it prices RankMixtureShortFitWindow.
func TestBacktest_IdentSpreadPricesAShortWindow(t *testing.T) {
	r := &stubResolver{}
	short := rmFit(t, r, 480)
	ts, tl := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = btMixture(ts)
	def := btRun(t, short, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4})
	require.NotNil(t, def.RankMixture)
	assert.Contains(t, def.RankMixture.Abstained, "spread not calibrated")
	assert.False(t, def.RankMixture.IdentSpread)
	assert.Zero(t, def.RankMixture.FitTopRate)

	out := btRun(t, short, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4, RankMixtureIdentSpread: true})
	rm := out.RankMixture
	require.NotNil(t, rm)
	assert.Empty(t, rm.Abstained)
	assert.True(t, rm.IdentSpread)
	assert.False(t, rm.SpreadDefaulted)
	assert.True(t, rm.ShortFitWindow)
	assert.Positive(t, rm.FitTopRate)
	priced, flagged := identCount(out, whatif.RankMixtureShortFitWindow)
	assert.Greater(t, priced, 20)
	assert.Equal(t, priced, flagged)

	// The assumed lines say what the rule did, with the window's own
	// length; nothing was asked, so none says a window was.
	var rule string
	for _, a := range out.Assumed {
		assert.NotContains(t, a, "0s asked", "no minimum was asked: %q", a)
		if strings.Contains(a, "identifiability rule") {
			rule = a
		}
	}
	require.NotEmpty(t, rule, "%q", out.Assumed)
	assert.Contains(t, rule, "(--rank-mixture-ident-spread): the fit window is 2h0m0s, shorter than 12h0m0s")
	assert.Contains(t, rule, "spread is fitted on it, floored at 1")
	assert.Contains(t, rule, string(whatif.RankMixtureLoadExtrapolated))
	for _, a := range def.Assumed {
		assert.NotContains(t, a, "identifiability rule", "the rule is off at the default")
	}
}

// Under the rule, a spread the folds did not solve for is said to be priced
// at 1 and flagged; a window of the default length is not called short.
func TestIdentSpreadLine(t *testing.T) {
	r := whatif.RankMixtureReport{IdentSpread: true, SpreadUnidentified: true, FitTopRate: 7.5}
	line := identSpreadLine(r)
	assert.Contains(t, line, "did not solve for the prompt term's spread, so it is priced at 1")
	assert.Contains(t, line, string(whatif.RankMixtureSpreadUnidentified))
	assert.Contains(t, line, "7.5 requests a second")
	assert.NotContains(t, line, "shorter than")
	assert.NotContains(t, line, "fitted on it")
}

// A test step priced at a rate above the fit window's highest step rate is
// flagged RankMixtureLoadExtrapolated and still priced; a test inside the
// fit's rates carries no such flag.
func TestBacktest_IdentSpreadFlagsLoadAboveTheFit(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	run := func(name string, x float64) *BacktestResponse {
		ts, tl := btSeries(240, 0, 1)
		for i := range ts {
			ts[i].Rate *= x
		}
		test := btEntry(t, r, name, ts, tl, btConfig("H100"))
		test.mixture = btMixture(ts)
		return btRun(t, fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4, RankMixtureIdentSpread: true})
	}
	in := run("test-in", 0.8)
	require.Empty(t, in.RankMixture.Abstained)
	p, f := identCount(in, whatif.RankMixtureLoadExtrapolated)
	assert.Greater(t, p, 20)
	assert.Zero(t, f, "inside the fit's rates")
	above := run("test-above", 1.1)
	require.Empty(t, above.RankMixture.Abstained)
	p, f = identCount(above, whatif.RankMixtureLoadExtrapolated)
	assert.Positive(t, f, "above the fit's rates")
	assert.Less(t, f, p)
	// Without the rule nothing is flagged for load.
	off := btRun(t, fit, btEntryMixture(t, r, "test-off", 1.1), BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4})
	_, f = identCount(off, whatif.RankMixtureLoadExtrapolated)
	assert.Zero(t, f)
}

// btEntryMixture is a test entry of 240 cycles at x times btSeries's rate,
// with its per-rank series.
func btEntryMixture(t *testing.T, r *stubResolver, name string, x float64) *inputsEntry {
	t.Helper()
	ts, tl := btSeries(240, 0, 1)
	for i := range ts {
		ts[i].Rate *= x
	}
	e := btEntry(t, r, name, ts, tl, btConfig("H100"))
	e.mixture = btMixture(ts)
	return e
}

// The rule is v2's: with the variant, or with no model, it is the caller's
// error.
func TestBacktest_IdentSpreadIsV2s(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 480)
	test := btEntryMixture(t, r, "test", 1)
	for _, m := range []string{"", string(whatif.QueueRankMixtureNLLine)} {
		_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: m, PrefillSlots: 4, RankMixtureIdentSpread: true}, time.Time{}, "")
		require.Error(t, err, m)
		assert.Contains(t, err.Error(), "rankMixtureIdentSpread", m)
	}
}

// The rule replaces the minimum fit window: asked together they are the
// caller's error, and a server's default window is not applied to a
// request that asks for the rule.
func TestBacktest_IdentSpreadRefusesAMinFitWindow(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 480)
	test := btEntryMixture(t, r, "test", 1)
	_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4,
		RankMixtureIdentSpread: true, RankMixtureMinFitWindow: "2h"}, time.Time{}, "")
	require.Error(t, err)
	assert.True(t, IsInputError(err))
	assert.Contains(t, err.Error(), "rankMixtureMinFitWindow")

	s := &Server{minFitWindow: 2 * time.Hour}
	ident := BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), RankMixtureIdentSpread: true}
	s.rankMixtureDefaults(&ident)
	assert.Empty(t, ident.RankMixtureMinFitWindow, "the rule replaces the server's window")
	plain := BacktestRequest{TTFTModel: string(whatif.QueueRankMixture)}
	s.rankMixtureDefaults(&plain)
	assert.Equal(t, "2h0m0s", plain.RankMixtureMinFitWindow, "without the rule the server's window applies")
}

// A fit whose folds did not solve for the spread is identified under the
// rule, at a spread of 1; without it, it abstains.
func TestRankMixture_IdentSpreadUnsolvedDoesNotAbstain(t *testing.T) {
	q := func(rule bool) *rankMixtureQ {
		return &rankMixtureQ{report: RankMixtureReport{Spread: 1, FoldSpread: []float64{whatif.MaxSpread, 1.3}, Slots: 4, A0: 0.5,
			Beta: 1e-5, IdentSpread: rule, SpreadUnidentified: rule}}
	}
	assert.Contains(t, q(false).identified().report.Abstained, "spread not identified")
	assert.Empty(t, q(true).identified().report.Abstained)
}
