package learnreplay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// onlineCoverage is what one replay of a recording published per slo
// Analyze: how many cycles carried any predicted TTFT and TPOT, by learner,
// and the online figures, by objective and statistic, in cycle order.
type onlineCoverage struct {
	cycles     int
	byLearner  map[string]int
	figures    map[string][]float64
	asks       map[string]int
	askReasons map[string]int
	// ahead is, per objective at its judged statistic, each cycle's online
	// figure and band and the router's figure judged aheadCycles later.
	ahead map[string][]aheadPoint
}

// aheadCycles is how far ahead an online figure is scored: one router
// window of 15 s cycles, so the window it is scored on shares no request
// with the one it was read from.
const aheadCycles = 20

// aheadPoint is one cycle's online figure, its band, and what the router
// judged then (NaN where it judged nothing).
type aheadPoint struct {
	value, lo, hi, observed float64
}

// numberOf is a recorded number: a JSON number, or NaN for anything else
// (a recording writes NaN and the infinities as strings).
func numberOf(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return math.NaN()
}

// aheadScore is, over the points whose figure aheadCycles later was judged,
// how many there are, the median |ln(figure/later)|, and the share of them
// inside the band.
func aheadScore(ps []aheadPoint) (n int, medianLog, covered float64) {
	var errs []float64
	in := 0
	for i := 0; i+aheadCycles < len(ps); i++ {
		p, later := ps[i], ps[i+aheadCycles].observed
		if !(p.value > 0) || !(later > 0) || math.IsInf(later, 0) {
			continue
		}
		errs = append(errs, math.Abs(math.Log(p.value/later)))
		if later >= p.lo && later <= p.hi {
			in++
		}
	}
	if len(errs) == 0 {
		return 0, math.NaN(), math.NaN()
	}
	sort.Float64s(errs)
	return len(errs), errs[len(errs)/2], float64(in) / float64(len(errs))
}

// replayOnline replays raw with the online learner on alone (on) or the
// controller's switches (off) and counts what each slo Analyze published.
func replayOnline(t *testing.T, raw []byte, on bool) onlineCoverage {
	t.Helper()
	var switches map[string]map[string]bool
	if on {
		switches = map[string]map[string]bool{PackageSLO: {slo.SwitchOnlineLatency: true}}
	}
	return replayOnlineWith(t, raw, switches)
}

// replayOnlineWith replays raw under switches and counts what each slo
// Analyze published.
func replayOnlineWith(t *testing.T, raw []byte, switches map[string]map[string]bool) onlineCoverage {
	t.Helper()
	cov := onlineCoverage{byLearner: map[string]int{}, figures: map[string][]float64{}, asks: map[string]int{},
		askReasons: map[string]int{}, ahead: map[string][]aheadPoint{}}
	logger := funcr.NewJSON(func(obj string) {
		if !strings.Contains(obj, `"msg":"slo-online"`) {
			return
		}
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(obj), &line))
		for _, k := range []string{"ttftAsk", "tpotAsk"} {
			if v, _ := line[k].(float64); v > 0 {
				cov.asks[fmt.Sprintf("%s=%v", k, v)]++
				cov.askReasons[fmt.Sprintf("%s:%v", k, line[k+"Reason"])]++
			}
		}
	}, funcr.Options{Verbosity: 10})
	opts := Options{Mode: Normal, Switches: switches}
	rep, err := Replay(logr.NewContext(context.Background(), logger), raw, opts)
	require.NoError(t, err)
	sc := bufio.NewScanner(bytes.NewReader(rep.Recording))
	sc.Buffer(make([]byte, 0, 1<<20), 1<<30)
	for sc.Scan() {
		var ev struct {
			Kind string
			Data struct {
				Published *struct {
					Predicted []struct {
						Objective, Statistic, Learner string
						Seconds                       float64
						Band                          *struct{ Lower, Upper any }
					}
					Objectives []struct {
						Objective, Statistic string
						Observed             any
					}
				}
			}
		}
		if !bytes.Contains(sc.Bytes(), []byte(`"Kind":"slo.Analyze"`)) {
			continue
		}
		require.NoError(t, json.Unmarshal(sc.Bytes(), &ev))
		cov.cycles++
		seen := map[string]bool{}
		if ev.Data.Published == nil {
			continue
		}
		for _, p := range ev.Data.Published.Predicted {
			seen[p.Learner+"/"+p.Objective] = true
			if p.Learner == "online" {
				k := p.Objective + "/" + p.Statistic
				cov.figures[k] = append(cov.figures[k], p.Seconds)
			}
		}
		for k := range seen {
			cov.byLearner[k]++
		}
		for _, o := range ev.Data.Published.Objectives {
			pt := aheadPoint{value: math.NaN(), observed: numberOf(o.Observed)}
			for _, p := range ev.Data.Published.Predicted {
				if p.Learner == "online" && p.Objective == o.Objective && p.Statistic == o.Statistic && p.Band != nil {
					pt.value, pt.lo, pt.hi = p.Seconds, numberOf(p.Band.Lower), numberOf(p.Band.Upper)
				}
			}
			cov.ahead[o.Objective+"/"+o.Statistic] = append(cov.ahead[o.Objective+"/"+o.Statistic], pt)
		}
	}
	require.NoError(t, sc.Err())
	return cov
}

// readRecording reads a recording, gzipped or not.
func readRecording(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		g, err := gzip.NewReader(f)
		require.NoError(t, err)
		r = g
	}
	raw, err := io.ReadAll(r)
	require.NoError(t, err)
	return raw
}

// percentiles is the 10th, 50th and 90th percentile of vs.
func percentiles(vs []float64) [3]float64 {
	s := append([]float64(nil), vs...)
	sort.Float64s(s)
	at := func(q float64) float64 { return s[int(math.Min(float64(len(s)-1), q*float64(len(s))))] }
	return [3]float64{at(0.1), at(0.5), at(0.9)}
}

// TestOnlineLatency_ReplayCoverage replays the recording named by
// LLMSM_ONLINE_REPLAY (a path, gzipped or not) with the online learner off
// and on and prints how many slo cycles published a predicted figure, by
// learner and objective, and the online figures' spread: the before and
// after of a shadow run or a lab recording. Skipped without the variable.
func TestOnlineLatency_ReplayCoverage(t *testing.T) {
	path := os.Getenv("LLMSM_ONLINE_REPLAY")
	if path == "" {
		t.Skip("LLMSM_ONLINE_REPLAY names no recording")
	}
	raw := readRecording(t, path)
	for _, on := range []bool{false, true} {
		cov := replayOnline(t, raw, on)
		t.Logf("switch %v: %d slo cycles; cycles publishing, by learner/objective: %v", on, cov.cycles, cov.byLearner)
		keys := make([]string, 0, len(cov.figures))
		for k := range cov.figures {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := percentiles(cov.figures[k])
			t.Logf("  online %s: %d figures, p10 %.4g p50 %.4g p90 %.4g s", k, len(cov.figures[k]), p[0], p[1], p[2])
		}
		t.Logf("  asks: %v reasons: %v", cov.asks, cov.askReasons)
		for _, k := range slices.Sorted(maps.Keys(cov.ahead)) {
			n, med, in := aheadScore(cov.ahead[k])
			t.Logf("  %s %d cycles ahead: %d scored, median |ln(figure/later)| %.4f, band holds %.3f", k, aheadCycles, n, med, in)
		}
	}
}

// onlineStaircase is, for each staircase recording, its slo cycles and how
// many of them publish an online TTFT and TPOT with the switch on; off, none
// does, and no other learner publishes on any (the staircases observe no
// model for the v2 learners). The first four cycles of a-off, and five of
// the TTFT cycles of b-on and c-on, have no router window of enough
// requests yet. Only a-off asks (prefill pods, on an identified model):
// b-off, b-on and c-on overload, and an anchored queue the delta cannot
// explain asks nothing (no count's upper bound meets the target). With
// slo-always-answer on they ask the largest count searched (four times the
// two running prefill pods), flagged SLOUnmetAtMax.
var onlineStaircase = []struct {
	fixture            string
	cycles, ttft, tpot int
	asksPrefill        bool
}{
	{"ttft-staircase-a-off", 128, 124, 124, true},
	{"ttft-staircase-b-off", 289, 289, 289, false},
	{"ttft-staircase-b-on", 289, 284, 289, false},
	{"ttft-staircase-c-on", 292, 287, 292, false},
}

// assertStaircaseAsks holds a replay's asks to the staircase's row: an
// overloaded one asks nothing; a-off asks only for prefill pods, only on an
// identified model.
func assertStaircaseAsks(t *testing.T, fixture string, asksPrefill bool, cov onlineCoverage) {
	t.Helper()
	if !asksPrefill {
		assert.Empty(t, cov.asks, "%s: overloaded, nothing asked", fixture)
		return
	}
	assert.NotEmpty(t, cov.asks, fixture)
	for k := range cov.asks {
		assert.True(t, strings.HasPrefix(k, "ttftAsk="), "%s: %s", fixture, k)
	}
	for k := range cov.askReasons {
		assert.Equal(t, "ttftAsk:model", k, fixture)
	}
}

// assertAskedTheMax holds an overloaded staircase's asks with always answer
// on: some cycles ask, every ask is the largest count searched, and every
// reason is SLOUnmetAtMax.
func assertAskedTheMax(t *testing.T, fixture string, cov onlineCoverage) {
	t.Helper()
	assert.NotEmpty(t, cov.asks, "%s: overloaded, the largest count searched is asked", fixture)
	for k := range cov.asks {
		assert.Equal(t, "ttftAsk=8", k, "%s: four times the two running prefill pods", fixture)
	}
	for k := range cov.askReasons {
		assert.Equal(t, "ttftAsk:SLOUnmetAtMax", k, fixture)
	}
}

// On the four staircases the online learner publishes a TTFT and a TPOT on
// every cycle a router reading of enough requests stands, with the switch
// on, and nothing with it off; an overloaded staircase asks nothing, and
// the largest count searched with slo-always-answer on.
func TestGoldens_OnlineLatencyOnTheStaircases(t *testing.T) {
	t.Parallel() // reads the goldens, writes nowhere
	for _, c := range onlineStaircase {
		raw := staircaseRecording(t, c.fixture)
		off, on := replayOnline(t, raw, false), replayOnline(t, raw, true)
		t.Logf("%s: %d cycles; off %v; on %v; asks %v %v", c.fixture, on.cycles, off.byLearner, on.byLearner, on.asks, on.askReasons)
		assert.Empty(t, off.byLearner, "%s: off publishes no figure", c.fixture)
		assert.Equal(t, c.cycles, on.cycles, c.fixture)
		assert.Equal(t, c.ttft, on.byLearner["online/ttft"], c.fixture)
		assert.Equal(t, c.tpot, on.byLearner["online/tpot"], c.fixture)
		assert.Len(t, on.byLearner, 2, "%s: only the online learner publishes", c.fixture)
		assertStaircaseAsks(t, c.fixture, c.asksPrefill, on)
		if !c.asksPrefill {
			always := replayOnlineWith(t, raw, map[string]map[string]bool{
				PackageSLO: {slo.SwitchOnlineLatency: true, slo.SwitchAlwaysAnswer: true}})
			assertAskedTheMax(t, c.fixture, always)
		}
	}
}

// The planner's replay runs the online learner: PlannerSwitches turns it
// on, and under all of the planner's switches it publishes on the same
// staircase cycles as alone, and an overloaded staircase still asks
// nothing.
func TestPlannerSwitches_TheOnlineLatencyIsOn(t *testing.T) {
	t.Parallel() // reads the goldens, writes nowhere
	on, set := PlannerSwitches()[PackageSLO][slo.SwitchOnlineLatency]
	require.True(t, set, "PlannerSwitches names the online learner")
	require.True(t, on)
	for _, c := range onlineStaircase {
		cov := replayOnlineWith(t, staircaseRecording(t, c.fixture), PlannerSwitches())
		t.Logf("%s planner: %v asks %v %v", c.fixture, cov.byLearner, cov.asks, cov.askReasons)
		assert.Equal(t, c.ttft, cov.byLearner["online/ttft"], c.fixture)
		assert.Equal(t, c.tpot, cov.byLearner["online/tpot"], c.fixture)
		if !c.asksPrefill {
			assert.Empty(t, cov.asks, "%s: overloaded, nothing asked", c.fixture)
		}
	}
}
