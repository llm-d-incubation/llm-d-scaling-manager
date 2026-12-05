package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// withSelfCheck turns the self-check on, as it is outside the tests, with a
// fixed release.
func withSelfCheck(t *testing.T) {
	t.Helper()
	defaultSelfCheck, selfCheckVersion = true, func() string { return "vtest" }
	t.Cleanup(func() { defaultSelfCheck, selfCheckVersion = false, plannerVersion })
}

// selfCheckQ32 is at-replicas on the q32 staircase's warm-up recording, at
// the measured shape (the last cycles'), which is other traffic than the load.
var selfCheckQ32 = []string{"at-replicas", "--recording", q32Recording, "--ttft", "2s@p90", "--shape", "measured"}

// The answer carries its self-check: the line, why, and what to trust,
// ahead of the answer. The JSON answer carries it too. On the q32 warm-up
// the mean TPOT reads within 20% in 14 of 14 steps (median ratio 1.02) and
// the mean TTFT within 20% in 3 of 7 (median ratio 1.21), under the 50% the
// ttft-within rule wants: inconsistent, TTFT is not trusted and an issue is
// offered. With --prefill-v3 (opt-in) the mean TTFT reads 3.15x the
// measured mean, within 20% in 0 of 7, so the ttft-bias rule fails too.
// Before the decode line was read per group at its minute-mean
// fill (saturation.SwitchITLLineMeanFillSEGate, on in the planner since
// v0.14.1), 4 of the 7 read within 20% (median ratio 1.20) and the
// self-check was weak: the new line moves one TTFT step out of the band and
// brings TPOT's median from 0.98 to 1.02. The self-check is what an issue
// would carry, so in neither output does it name the recording, its
// namespace, model or variants, the issue's link included (the issue's own
// body is internal/whatifapi's TestSelfCheck_IssueHoldsNoName). (Each run
// replays the q32 warm-up: three runs, not more.)
func TestSelfCheckGolden(t *testing.T) {
	withSelfCheck(t)
	// The load is the warm-up's 1000/1000 phase, the shape priced its last
	// cycles' 8k/26: of different traffic, so no verdict is given (#297;
	// at its own shape the window's 2 + 2 ran at 0.8x the knee, not past
	// it) and none is judged for trust (#298; TestReport_JudgeTrust holds
	// the exit 4).
	checkGolden(t, "at-replicas-q32-self-check", whatif.ExitRefused, selfCheckQ32)
	out, code := runCmd(t, append(selfCheckQ32, "-o", "json")...)
	require.Equal(t, whatif.ExitRefused, code, out)
	var rep whatifapi.ReportResponse
	require.NoError(t, json.Unmarshal([]byte(out), &rep))
	assert.Equal(t, whatif.ExitRefused, rep.ExitCode)
	sc := rep.SelfCheck
	require.NotNil(t, sc)
	// Inconsistent on TTFT alone: one step of 7 short of the ttft-within
	// rule's 50% (3 of 7 within 20%), since the ITL-line switch.
	assert.Equal(t, whatifapi.SelfCheckInconsistent, sc.Status, sc.Line)
	assert.Equal(t, []string{"ttft"}, sc.Untrusted)
	assert.NotEmpty(t, sc.IssueURL)
	require.NotNil(t, sc.TTFT)
	assert.Equal(t, "mean", sc.TTFT.Statistic)
	assert.Equal(t, []string{"ttft-within"}, failedChecks(sc), "%+v", sc.Checks)
	require.NotEmpty(t, rep.Shapes)
	assert.Equal(t, whatifapi.VerdictNotJudged, rep.Shapes[0].Verdict.Verdict)
	assert.Contains(t, rep.Shapes[0].Verdict.Summary, phasesWords)
	assert.NotContains(t, rep.Shapes[0].Verdict.Summary, contradictsWords, "its hot cycles are not at the shape priced")
	assert.Empty(t, rep.Shapes[0].Verdict.Trust, "a verdict not given is not judged for trust")
	text, err := os.ReadFile(filepath.Join("testdata", "at-replicas-q32-self-check.golden"))
	require.NoError(t, err)
	block := selfCheckBlock(string(text))
	require.Contains(t, block, "Self-check:")
	js, err := json.Marshal(sc)
	require.NoError(t, err)
	for _, name := range []string{rep.Source.Model, rep.Source.Namespace, rep.Fleet.PrefillVariant, rep.Fleet.DecodeVariant, "warmup", "staircase-q32"} {
		require.NotEmpty(t, name)
		assert.NotContains(t, block, name, "the text self-check names it")
		assert.NotContains(t, string(js), name, "the JSON self-check names it")
	}

	// --no-self-check: no self-check, in either output.
	out, code = runCmd(t, append(selfCheckQ32, "-o", "json", "--no-self-check")...)
	require.Equal(t, whatif.ExitRefused, code, out)
	var off whatifapi.ReportResponse
	require.NoError(t, json.Unmarshal([]byte(out), &off))
	assert.Nil(t, off.SelfCheck)

	// --prefill-v3 (opt-in): the v3 figure reads 3.15x the measured mean,
	// so the ttft-bias rule fails beside ttft-within.
	out, code = runCmd(t, append(selfCheckQ32, "-o", "json", "--prefill-v3")...)
	require.Equal(t, whatif.ExitRefused, code, out)
	var v3 whatifapi.ReportResponse
	require.NoError(t, json.Unmarshal([]byte(out), &v3))
	require.NotNil(t, v3.SelfCheck)
	assert.Equal(t, []string{"ttft-bias", "ttft-within"}, failedChecks(v3.SelfCheck), "%+v", v3.SelfCheck.Checks)
}

// failedChecks is the names of the self-check's rules that failed, in order.
func failedChecks(sc *whatifapi.SelfCheck) []string {
	var failed []string
	for _, r := range sc.Checks {
		if !r.Passed {
			failed = append(failed, r.Name)
		}
	}
	return failed
}

// selfCheckBlock is the self-check's lines of a text answer: its
// "Self-check:" line and the indented lines under it, "" with none.
func selfCheckBlock(out string) string {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "Self-check:") })
	if i < 0 {
		return ""
	}
	j := i + 1
	for j < len(lines) && strings.HasPrefix(lines[j], "  ") {
		j++
	}
	return strings.Join(lines[i:j], "\n")
}
