package learnreplay

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// v2RestartRecordings is the recordings the v2 window's restart is run on:
// the restart golden, and the Qwen3-32B warm-up the planner parity test
// reads, on which the TPOT model prices.
var v2RestartRecordings = []string{
	filepath.Join("testdata", "goldens", "pd-restart", RecordingName),
	filepath.Join("..", "..", "..", "..", "cmd", "capacity-planner", "testdata", "staircase-q32", "warmup.jsonl.gz"),
}

// v2RestartCounts is what a restart sweep saw: the cycles observed, those at
// which the live window's TPOT fit priced, and those at which a controller
// restarted with no snapshot refit to another fit than the live one.
type v2RestartCounts struct {
	cycles, tpotPriced, coldDiffers int
	worstRaw                        float64
	worstAt                         string
}

// sweepV2Restarts replays the recording's model through four slo analyzers
// observing its v2 inputs as ModelV2At does, all with the switch
// slo.SwitchV2WindowEvidence on but the last: live, which runs through;
// restored, made at every cycle from the snapshot live wrote after the
// cycle before (through JSON, as the store holds it) and handed this cycle;
// cold, made at every cycle with no snapshot and handed this cycle; and raw,
// with the switch off, which keeps its window as cycles. At every cycle each
// refits, and check compares the fits.
func sweepV2Restarts(t *testing.T, recording string, check func(cycle int, live, restored, cold, raw slo.ModelFit)) {
	t.Helper()
	b, err := os.ReadFile(recording)
	require.NoError(t, err)
	b, err = gunzip(b)
	require.NoError(t, err)
	src := BytesSource(b)
	ns, model, _, err := resolveModel(src, StateQuery{})
	require.NoError(t, err)
	on := map[string]bool{slo.SwitchV2WindowEvidence: true}
	var (
		live, raw *slo.Analyzer
		snap      map[string]slo.ModelWindowSnapshot
		n         int
		inputErr  error
	)
	opts := Options{Mode: Normal, discardRecording: true, sloOptional: true}
	opts.stop = func(r *replayer, ev learnrec.RawEvent) bool {
		if ev.Kind != saturation.KindAnalyze {
			return false
		}
		rawIn, _ := learnrec.Raw(ev.Data).Member("Input")
		in, err := decodeInput(rawIn)
		if err != nil {
			inputErr = err
			return true
		}
		if in.Namespace != ns || in.ModelID != model {
			return false
		}
		n++
		fresh := func(switches map[string]bool) *slo.Analyzer {
			a := slo.New(nil, r.store).WithClock(r.clock).WithModelRefits(365*24*time.Hour, false)
			require.NoError(t, a.SetSwitchesForReplay(switches))
			return a
		}
		if live == nil {
			live, raw = fresh(on), fresh(map[string]bool{slo.SwitchV2WindowEvidence: false})
		}
		restored, cold := fresh(on), fresh(on)
		if snap != nil {
			got := restored.RestoreModelWindows(snap)
			require.Equal(t, 1, got.Restored, "cycle %d: %+v", n, got)
		}
		for _, a := range []*slo.Analyzer{live, restored, cold, raw} {
			a.ObserveModelInputs(in, in.RouterLatency)
		}
		lf, _ := live.RefitModel(ns, model)
		rf, _ := restored.RefitModel(ns, model)
		cf, _ := cold.RefitModel(ns, model)
		wf, _ := raw.RefitModel(ns, model)
		check(n, lf, rf, cf, wf)

		out, errs := live.ExportModelWindows(nil)
		require.Empty(t, errs)
		js, err := json.Marshal(out)
		require.NoError(t, err)
		snap = nil
		require.NoError(t, json.Unmarshal(js, &snap))
		return false
	}
	_, err = replayFrom(context.Background(), src, opts)
	require.NoError(t, err)
	require.NoError(t, inputErr)
	require.Positive(t, n, "the recording holds the model's cycles")
}

// fitReports is the fit reports of a v2 refit, as the restart compares
// them: the fit itself, not the pointers it is held by.
func fitReports(f slo.ModelFit) map[string]any {
	out := map[string]any{"cycles": f.Cycles, "prefillPods": f.PrefillPods, "ttftAbstained": f.TTFT.Abstained(),
		"tpotAbstained": f.TPOT.Abstained, "tpotRatio": [2]float64{f.TPOT.Ratio(0.9), f.TPOT.Ratio(0.95)},
		"tpotTop": f.TPOT.Top, "ttftTop": f.TTFT.Top, "ttftHeldOut": f.TTFT.HeldOut}
	if f.TTFT.Fitted != nil {
		out["ttft"] = f.TTFT.Fitted.Report
	}
	if f.TPOT.Fitted != nil {
		out["tpot"] = f.TPOT.Fitted.Report
	}
	return out
}

// A controller restarted at any cycle of the restart golden, and of the
// recording the planner parity test reads, from the snapshot of the v2
// windows written the cycle before, refits on the next cycle to the fit the
// controller that never restarted refits to, to the bit. The negative
// control: restarted with no snapshot (the switch off, or no store), it
// refits to another fit on every cycle but the first, and the TPOT fit the
// live window prices it does not. The window kept as steps fits as its
// cycles fit, to the last bits, with the same gates.
func TestModelWindowEvidence_ARestartAtEveryCycleOfARecording(t *testing.T) {
	for _, recording := range v2RestartRecordings {
		t.Run(filepath.Base(filepath.Dir(recording)), func(t *testing.T) {
			var c v2RestartCounts
			sweepV2Restarts(t, recording, func(cycle int, live, restored, cold, raw slo.ModelFit) {
				c.cycles++
				l := fitReports(live)
				assert.Equal(t, l, fitReports(restored), "cycle %d: the restored controller's refit", cycle)
				if live.TPOT.Abstained == "" {
					c.tpotPriced++
					assert.NotEmpty(t, cold.TPOT.Abstained, "cycle %d: no TPOT fit without the snapshot", cycle)
				}
				if cycle > 1 {
					if assert.NotEqual(t, l, fitReports(cold), "cycle %d: without the snapshot another fit", cycle) {
						c.coldDiffers++
					}
				}
				worst, at, diffs := relDiffs(l, fitReports(raw))
				assert.Empty(t, diffs, "cycle %d: the window as steps has the cycles' shape and gates", cycle)
				if worst > c.worstRaw {
					c.worstRaw, c.worstAt = worst, fmt.Sprintf("cycle %d %s", cycle, at)
				}
			})
			t.Logf("%d cycles; TPOT priced on %d; without the snapshot another fit on %d; as steps against as cycles, "+
				"largest relative difference %.3g (%s)", c.cycles, c.tpotPriced, c.coldDiffers, c.worstRaw, c.worstAt)
			assert.Equal(t, c.cycles-1, c.coldDiffers)
			assert.LessOrEqual(t, c.worstRaw, v2WindowEvidenceTolerance)
		})
	}
}

// relDiffs is the largest relative difference between the numbers of two
// values as JSON, with the paths where their shapes or their other values
// differ. A sentence (an abstained or assumed text) is read for whether it
// is set: it prints its numbers to three figures.
func relDiffs(a, b any) (float64, string, []string) {
	tree := func(v any) any {
		raw, err := json.Marshal(v)
		if err != nil {
			return err.Error()
		}
		var out any
		if err := json.Unmarshal(raw, &out); err != nil {
			return err.Error()
		}
		return out
	}
	var worst float64
	var worstAt string
	var diffs []string
	var walk func(path string, x, y any)
	walk = func(path string, x, y any) {
		switch xv := x.(type) {
		case map[string]any:
			yv, ok := y.(map[string]any)
			if !ok || len(xv) != len(yv) {
				diffs = append(diffs, path)
				return
			}
			for _, k := range slices.Sorted(maps.Keys(xv)) {
				walk(path+"."+k, xv[k], yv[k])
			}
		case []any:
			yv, ok := y.([]any)
			if !ok || len(xv) != len(yv) {
				diffs = append(diffs, path)
				return
			}
			for i := range xv {
				walk(fmt.Sprintf("%s[%d]", path, i), xv[i], yv[i])
			}
		case float64:
			yv, ok := y.(float64)
			if !ok {
				diffs = append(diffs, path)
				return
			}
			if d := math.Abs(xv-yv) / (math.Max(math.Abs(xv), math.Abs(yv)) + diffFloor); d > worst {
				worst, worstAt = d, path
			}
		case string:
			if yv, ok := y.(string); !ok || (xv == "") != (yv == "") {
				diffs = append(diffs, path)
			}
		default:
			if x != y {
				diffs = append(diffs, path)
			}
		}
	}
	walk("", tree(a), tree(b))
	return worst, worstAt, diffs
}

// v2WindowEvidenceTolerance is the largest share a figure of the v2 fits
// moves by on the recordings when the window is kept as steps: the pooled
// histograms summed in another order. Measured at 4.9e-16 on the Qwen3-32B
// warm-up; with each reading a float32, a TTFT slope moved 7.2 % at one
// cycle.
const v2WindowEvidenceTolerance = 1e-12

// diffFloor is the size under which two figures count as equal zeros: a
// spread of shares or a CV that is 0 in exact arithmetic reads 1e-17 one
// way and 1e-9 the other, a relative difference of 1 between two noughts.
const diffFloor = 1e-6
