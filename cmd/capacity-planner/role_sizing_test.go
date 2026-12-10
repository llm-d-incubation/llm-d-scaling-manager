package main

import (
	"flag"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// roleFleet is the learned state's priced prefill with a decode line of
// two pods behind it, flow control on, asked --ttft-sizes-decode target.
func roleFleet(t *testing.T, target time.Duration) *pricedFleet {
	t.Helper()
	pf := fleetOf(t, learnedState(), answerFlags{ttftSizesDecode: target})
	require.Nil(t, pf.refused)
	require.NotNil(t, pf.sizes, "--ttft-sizes-decode asks")
	pf.fleet.Decode = &whatif.Decode{Line: itl.Model{A: 0.004438, B: 0.001557}, Band: whatif.DefaultBand(), CapacityTokens: 131072,
		KVPerRequest: 1500, OutputTokens: 1000, ReplicaCap: 64, Replicas: 2}
	pf.fleet.FlowControl = whatif.FlowControl{State: whatif.FlowControlOn, QueueThreshold: whatif.FlowControlQueueThreshold,
		KVThreshold: whatif.FlowControlKVThreshold}
	pf.sizes.gpus = whatif.RoleCosts{Prefill: 1, Decode: 1}
	// Four prefill pods, balanced: prefill has slack.
	pf.fleet.Prefill.Replicas, pf.fleet.Prefill.Imbalance = 4, 1
	if pf.q == 0 {
		pf.q = 0.9
	}
	return pf
}

// --ttft-sizes-decode is off by default, read only by replicas-to-slo, and
// refuses a negative target.
func TestRoleSizing_TheFlag(t *testing.T) {
	for _, c := range []struct {
		q    string
		args []string
		want string
	}{
		{replicasQuestion, []string{"--ttft-sizes-decode", "300ms"}, ""},
		{rateQuestion, []string{"--ttft-sizes-decode", "300ms"}, "read only by replicas-to-slo"},
		{replicasQuestion, []string{"--ttft-sizes-decode", "-1s"}, "want 0 (off)"},
	} {
		f := answerFlags{question: c.q, set: map[string]bool{}}
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		f.register(fs)
		require.NoError(t, fs.Parse(c.args))
		fs.Visit(func(fl *flag.Flag) { f.set[fl.Name] = true })
		err := f.checkTTFT()
		if c.want == "" {
			assert.NoError(t, err, "%s %v", c.q, c.args)
			continue
		}
		require.Error(t, err, "%s %v", c.q, c.args)
		assert.Contains(t, err.Error(), c.want)
	}
	off := fleetOf(t, learnedState(), answerFlags{})
	assert.Nil(t, off.sizes)
	off.roleSizing(1)
	assert.NotContains(t, strings.Join(off.in.Assumed, "; "), "--ttft-sizes-decode")
}

// Above the two decode pods' onset no prefill count meets: the planner
// sizes decode up, names decode as binding, and reports the rebalance with
// its reason where prefill's slack is beyond its band.
func TestRoleSizing_ReportsTheBindingRoleAndTheRebalance(t *testing.T) {
	pf := roleFleet(t, 10*time.Second)
	on, ok := whatif.FlowControlOnsets(pf.fleet).(whatif.Onsets)
	require.True(t, ok)
	rate := 30.0
	require.Greater(t, rate, on.Decode, "above the two decode pods' onset")
	t.Logf("prefill %d pods, onsets %+v, rate %g", pf.fleet.Prefill.Replicas, on, rate)
	pf.roleSizing(rate)
	lines := strings.Join(pf.in.Assumed, "\n")
	t.Logf("%s", lines)
	assert.Contains(t, lines, "decode binds")
	assert.Contains(t, lines, "rebalance: decode binds the TTFT target")
	assert.Contains(t, lines, "grow decode first")

	// The same question with prefill's GPUs unread is not sized, and says so.
	pf = roleFleet(t, 10*time.Second)
	pf.sizes.gpus.Prefill = 0
	pf.roleSizing(rate)
	assert.Contains(t, strings.Join(pf.in.Assumed, "\n"), "roles not sized for TTFT p90")
}
