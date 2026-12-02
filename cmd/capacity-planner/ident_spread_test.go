package main

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// backtest takes --rank-mixture-ident-spread only with the model whose
// spread it rules, --experimental-ttft=v2, and not with
// --rank-mixture-min-fit-window, whose minimum it replaces; it refuses it
// otherwise as a usage error. An accepted line is stopped at the next check,
// which refuses --recording with --fit, so no backtest runs; it must not
// have been refused for the rule.
func TestBacktest_IdentSpreadFlag(t *testing.T) {
	const refused = "--rank-mixture-ident-spread is a rule of the rank mixture's spread: give it with --experimental-ttft=v2"
	const window = "--rank-mixture-ident-spread fits the spread on a fit window of any length, in place of the minimum " +
		"--rank-mixture-min-fit-window sets: give one"
	const split = "--recording splits one recording; --fit and --test name two: give one way"
	ident := "--" + rankMixtureIdentSpreadFlag
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--experimental-ttft=v2", ident}, split},
		{[]string{"--experimental-ttft=v2", "--rank-mixture-fit-steps", ident}, split},
		{[]string{"--experimental-ttft=v2", "--" + rankMixtureMinFitWindowFlag, "12h", ident}, split},
		{[]string{"--experimental-ttft=v2", "--" + rankMixtureMinFitWindowFlag, "2h", ident}, window},
		{[]string{ident}, refused},
		{[]string{"--experimental-ttft", ident}, refused},
		{[]string{"--experimental-ttft=v2nl-line", ident}, refused},
	} {
		args := append([]string{"backtest", "--recording", "r.jsonl.gz", "--fit", "f.jsonl.gz"}, c.args...)
		err := run(context.Background(), args, io.Discard, io.Discard)
		require.Error(t, err, "%v", c.args)
		assert.Equal(t, 2, exitCode(err), "%v", c.args)
		assert.Contains(t, err.Error(), c.want, "%v", c.args)
		if c.want == split {
			assert.NotContains(t, err.Error(), rankMixtureIdentSpreadFlag, "accepted: %v", c.args)
		}
	}
}

// checkIdentSpread on its own: the rule with v2 alone, or with the default
// window, passes; with a shorter window, the variant or no model it is
// refused.
func TestCheckIdentSpread(t *testing.T) {
	ok := []backtestFlags{
		{},
		{rankMixtureTTFT: true, rankMixtureIdentSpread: true},
		{rankMixtureTTFT: true, rankMixtureIdentSpread: true, fitWindow: rankMixtureFit{minFitWindow: 12 * time.Hour}},
		{rankMixtureTTFT: true, fitWindow: rankMixtureFit{minFitWindow: 2 * time.Hour}},
	}
	for _, f := range ok {
		assert.NoError(t, f.checkIdentSpread(), "%+v", f)
	}
	bad := []backtestFlags{
		{rankMixtureIdentSpread: true},
		{rankMixtureTTFT: true, rankMixtureNLLine: true, rankMixtureIdentSpread: true},
		{rankMixtureTTFT: true, rankMixtureIdentSpread: true, fitWindow: rankMixtureFit{minFitWindow: 2 * time.Hour}},
	}
	for _, f := range bad {
		assert.Error(t, f.checkIdentSpread(), "%+v", f)
	}
}

// The flag reaches the request; without it the request asks nothing of the
// rule.
func TestBacktest_IdentSpreadFlagReachesTheRequest(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := backtestFlags{rankMixtureTTFT: true, rankMixtureIdentSpread: on}
		var req whatifapi.BacktestRequest
		f.rankMixtureRequest(&req, &whatifapi.Resolved{})
		assert.Equal(t, on, req.RankMixtureIdentSpread)
	}
}
