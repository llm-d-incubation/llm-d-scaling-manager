package learnreplay

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// The what-if TTFT staircase's recordings, four of its six phases as goldens
// (docs/proposals/slo-capacity-planner-ttft.md, "As built (M2)"). The router's
// and the driver's figures live outside the repository; what these tests
// hold is what the recordings themselves say: S2's gate, and the router's
// flow-control series.

// staircaseFixtures is the staircase's goldens, in the order they ran: both
// gate states: off for buckets A and B, on for buckets B and C.
var staircaseFixtures = []string{"ttft-staircase-a-off", "ttft-staircase-b-off", "ttft-staircase-b-on",
	"ttft-staircase-c-on"}

// staircaseCycles is what one phase's replay says of S2's gate
// (slo-tiers.md, "What this leaves for S2's gate"), by cycle: slo analyzed
// on every cycle of every phase, so each count is of cycles with slo listed.
type staircaseCycles struct {
	// cycles is the slo analyzer's TTFT readings, one a cycle.
	cycles int
	// vp and a are the cycles with V_P, and with a, from P1.
	vp, a int
	// decodeLine is the cycles with a decode line that prices.
	decodeLine int
	// vpAndDecode is the cycles with V_P and a decode line at once, and
	// allAtOnce those with a too: what S2's gate asks of one cycle.
	vpAndDecode, allAtOnce int
	// priced is the cycles S1 answered with a number.
	priced int
}

// staircaseSeries is what one phase's recording holds of the router's
// flow-control series, by cycle.
type staircaseSeries struct {
	// gaugeEmpty and gaugeQueued are the cycles the queue gauge read 0, and
	// above 0; gaugeEmptyIdle those of gaugeEmpty with no arrivals.
	gaugeEmpty, gaugeQueued, gaugeEmptyIdle int
	// noGauge is the cycles with no gauge at all, and gaugeless those of them
	// after the first cycle that held one: a gauge that went missing.
	noGauge, gaugeless int
	// waitBuckets is the cycles holding the wait histogram.
	waitBuckets int
}

var ttftStaircase = []struct {
	fixture string
	on      bool
	gate    staircaseCycles
	series  staircaseSeries
}{
	{"ttft-staircase-a-off", false,
		staircaseCycles{cycles: 128, vp: 116},
		staircaseSeries{noGauge: 128}},
	{"ttft-staircase-b-off", false,
		staircaseCycles{cycles: 289, vp: 276},
		staircaseSeries{noGauge: 289, waitBuckets: 15}},
	{"ttft-staircase-b-on", true,
		staircaseCycles{cycles: 289, vp: 276, decodeLine: 34, vpAndDecode: 34},
		staircaseSeries{gaugeEmpty: 281, gaugeQueued: 4, gaugeEmptyIdle: 3, noGauge: 4, waitBuckets: 284}},
	{"ttft-staircase-c-on", true,
		staircaseCycles{cycles: 292, vp: 279},
		staircaseSeries{gaugeEmpty: 245, gaugeQueued: 43, gaugeEmptyIdle: 3, noGauge: 4, waitBuckets: 288}},
}

// logField reads one field of a funcr JSON line. Not a JSON decode: the
// slo-ttft-variant line holds NaN, which is no JSON number.
func logField(t *testing.T, line, field string) string {
	t.Helper()
	m := regexp.MustCompile(`[{,]"` + field + `":"?([^",}]*)`).FindStringSubmatch(line)
	require.NotNil(t, m, "no %s in %s", field, line)
	return m[1]
}

// loggedPositive reports whether a logged number is above zero.
func loggedPositive(t *testing.T, s string) bool {
	t.Helper()
	v, err := strconv.ParseFloat(s, 64)
	require.NoError(t, err)
	return v > 0
}

// staircaseRecording is a golden's recording, uncompressed.
func staircaseRecording(t *testing.T, fixture string) []byte {
	t.Helper()
	gz, err := os.ReadFile(filepath.Join(goldenDir, fixture, RecordingName))
	require.NoError(t, err)
	raw, err := gunzip(gz)
	require.NoError(t, err)
	return raw
}

// readGate replays a recording and counts S2's gate from the slo analyzer's
// own line for each cycle, with slo.SwitchSLOSizes off: on, the line's a is
// the joint a₀ (withJointFixedLatency), and the gate counts P1's.
func readGate(t *testing.T, raw []byte) staircaseCycles {
	t.Helper()
	var lines []string
	logger := funcr.NewJSON(func(obj string) {
		if strings.Contains(obj, `"msg":"slo-ttft-variant"`) {
			lines = append(lines, obj)
		}
	}, funcr.Options{Verbosity: 10})
	_, err := Replay(logr.NewContext(context.Background(), logger), raw, Options{Mode: Normal,
		Switches: map[string]map[string]bool{PackageSLO: {slo.SwitchSLOSizes: false}}})
	require.NoError(t, err)
	var got staircaseCycles
	for _, l := range lines {
		vp, a := loggedPositive(t, logField(t, l, "vp")), loggedPositive(t, logField(t, l, "a"))
		decode := logField(t, l, "decodeVariant") != "none"
		got.cycles++
		count := func(n *int, yes bool) {
			if yes {
				*n++
			}
		}
		count(&got.vp, vp)
		count(&got.a, a)
		count(&got.decodeLine, decode)
		count(&got.vpAndDecode, vp && decode)
		count(&got.allAtOnce, vp && a && decode)
		count(&got.priced, logField(t, l, "reason") == constants.SLOTTFTReasonPriced)
	}
	return got
}

// No committed phase holds S2's gate on one cycle: V_P, a, slo and a decode line that
// prices. So S1 prices no cycle of the staircase, and the staircase's
// validation rests on the warm-up's state and the frozen prediction, not on
// these replays. The counts are frozen: a change that lets a phase price one
// moves them, which is the moment to read the phase as S2's evidence.
//
// Since J1 (slo.SwitchTTFTJointInputs) V_P is there on almost every loaded
// cycle: the inverted V_P stands where P1 refused one (b-off's 29 and c-on's
// 36 cycles of P1's V_P are P1's still). What is missing is a: P1 refuses it
// on every cycle of all four, and the joint model's a0 is not P1's a.
func TestGoldens_TTFTStaircaseHoldsNoS2GateCycle(t *testing.T) {
	t.Parallel() // reads the goldens, writes nowhere
	for _, c := range ttftStaircase {
		got := readGate(t, staircaseRecording(t, c.fixture))
		t.Logf("%s: %+v", c.fixture, got)
		assert.Positive(t, got.cycles, c.fixture)
		assert.Equal(t, c.gate, got, c.fixture)
	}
}

// readSeries counts what a recording's inputs hold of the router's
// flow-control series.
func readSeries(t *testing.T, raw []byte) staircaseSeries {
	t.Helper()
	rec, err := learnrec.Read(raw)
	require.NoError(t, err)
	var got staircaseSeries
	seen := false
	for _, ev := range rec.Events {
		if ev.Kind != saturation.KindAnalyze {
			continue
		}
		var d saturation.AnalyzeEvent
		require.NoError(t, ev.DecodeData(&d))
		in, err := decodeInput(d.Input)
		require.NoError(t, err)
		switch q := in.SchedulerQueue; {
		case q == nil:
			got.noGauge++
			if seen {
				got.gaugeless++
			}
		case q.QueueSize > 0:
			seen = true
			got.gaugeQueued++
		default:
			seen = true
			got.gaugeEmpty++
			if in.ArrivalRate == 0 {
				got.gaugeEmptyIdle++
			}
		}
		if in.RouterLatency != nil && len(in.RouterLatency.FlowControlWaitBuckets) > 0 {
			got.waitBuckets++
		}
	}
	return got
}

// An on gate publishes the queue gauge at 0 while the queue is empty, once a
// request has passed; an off gate never publishes it. The first is what
// slo-tiers.md's "declared enabled with no series" assumed, and no recording
// before these could say: the on phases are the first with the gate on.
//
// Each on phase's first 4 cycles hold no gauge: no request had reached the
// new router yet. So a router that has served nothing reads as no series, and
// that much of the mismatch stays. The wait histogram is no signal of the
// gate: the two off phases that follow an on phase hold it for their first
// minutes.
func TestGoldens_TTFTStaircaseFlowControlSeries(t *testing.T) {
	t.Parallel() // reads the goldens, writes nowhere
	for _, c := range ttftStaircase {
		got := readSeries(t, staircaseRecording(t, c.fixture))
		t.Logf("%s: %+v", c.fixture, got)
		assert.Equal(t, c.series, got, c.fixture)
		if c.on {
			assert.Equal(t, 4, got.noGauge, "%s: the cycles before the first request", c.fixture)
			assert.Zero(t, got.gaugeless, "%s: the gauge went missing after it first appeared", c.fixture)
			assert.Positive(t, got.gaugeEmpty, "%s: an on gate with an empty queue published no gauge", c.fixture)
			assert.Positive(t, got.gaugeEmptyIdle, "%s: no idle cycle read the gauge", c.fixture)
		} else {
			assert.Equal(t, got.noGauge, got.gaugeEmpty+got.gaugeQueued+got.noGauge, "%s: an off gate published the gauge", c.fixture)
		}
	}
}

// staircaseSwitchMoves is what each switch of replaySwitches, alone from all
// off, moves in the staircase goldens; staircaseSeamMoves what each earlier
// seam, off alone from all on, moves in them. Measured at the commit that
// added them, with the recordings made at 59772fce2. Every other switch and
// seam moves none of them.
//
//   - slo.SwitchTTFTPrice is S1: slo is listed, so each cycle has a reading.
//   - saturation.SwitchStartBlendsFirstSamples moves RoleStartSeconds (121.5
//     to 111.7 on the first row of b-off).
//   - saturation.SwitchK2FirstReadingWaits moves b-off and c-on, and
//     saturation.SwitchKVPerRequestOutputDispersion all four.
var staircaseSwitchMoves = map[string][]string{
	saturation.SwitchStartBlendsFirstSamples: {
		"ttft-staircase-a-off/composite-results.csv", "ttft-staircase-a-off/results.csv",
		"ttft-staircase-b-off/composite-results.csv", "ttft-staircase-b-off/results.csv",
		"ttft-staircase-b-on/composite-results.csv", "ttft-staircase-b-on/results.csv",
		"ttft-staircase-c-on/composite-results.csv", "ttft-staircase-c-on/results.csv",
	},
	slo.SwitchTTFTPrice: {
		"ttft-staircase-a-off/slo-published.csv",
		"ttft-staircase-b-off/slo-published.csv",
		"ttft-staircase-b-on/slo-published.csv",
		"ttft-staircase-c-on/slo-published.csv",
	},
}

var staircaseSeamMoves = map[string][]string{
	saturation.SwitchK2FirstReadingWaits: {
		"ttft-staircase-b-off/variant-capacities.csv",
		"ttft-staircase-c-on/variant-capacities.csv",
	},
	saturation.SwitchKVPerRequestOutputDispersion: {
		"ttft-staircase-a-off/composite-results.csv", "ttft-staircase-a-off/composite-roles.csv",
		"ttft-staircase-a-off/composite-variants.csv", "ttft-staircase-a-off/store-records.csv",
		"ttft-staircase-a-off/variant-capacities.csv", "ttft-staircase-a-off/warm-pool-pressure.csv",
		"ttft-staircase-b-off/composite-results.csv", "ttft-staircase-b-off/composite-roles.csv",
		"ttft-staircase-b-off/composite-variants.csv", "ttft-staircase-b-off/results.csv",
		"ttft-staircase-b-off/store-records.csv", "ttft-staircase-b-off/variant-capacities.csv",
		"ttft-staircase-b-on/composite-results.csv", "ttft-staircase-b-on/composite-roles.csv",
		"ttft-staircase-b-on/results.csv", "ttft-staircase-b-on/variant-capacities.csv",
		"ttft-staircase-c-on/composite-results.csv", "ttft-staircase-c-on/composite-roles.csv",
		"ttft-staircase-c-on/results.csv", "ttft-staircase-c-on/variant-capacities.csv",
	},
}

// staircaseBase is the sha256 of each output replaySwitches moves, replayed
// with all of its switches off: the staircase goldens have no base commit.
// The prefill TTFT hold (saturation prefill_ttft_hold.go, a fix with no
// switch) moved every staircase's all-off replay, so these, and the
// staircase entries of switchBase, are that replay's.
// The composite-results.csv and results.csv digests are that replay's after
// fix/panel-client-ready named the hold in the result (RoleTTFTHold, no
// switch): each is the earlier file with that field added on the cycles the
// hold fires, and nothing else.
var staircaseBase = map[string]string{
	"ttft-staircase-a-off/composite-results.csv": "5ec017d232c199c3c43c4d60dd0eb73514b88937f6bb97fa27fb50855a372791",
	"ttft-staircase-a-off/results.csv":           "9979795e150b0ffd105f8a70d9c8e33396634ab07d120f54b2e28dac48988797",
	"ttft-staircase-a-off/slo-published.csv":     "d08ec336ae845d257b51e51a09d824d4dd9ff69e648ea665a26aac271776445f",
	"ttft-staircase-b-off/composite-results.csv": "31d9265f02a7a526c4f367f771757edca4f46c90a3179179e95a1afdff63f5bb",
	"ttft-staircase-b-off/results.csv":           "6af13a8bdacfbff914ee64e6b5188c9ccc8ea5362fe38f20e4f4140cd68b781d",
	"ttft-staircase-b-off/slo-published.csv":     "b80436315ca91b6be8c58f0f0ada03448c2e16f4258759af1df11cab10ac2beb",
	"ttft-staircase-b-on/composite-results.csv":  "018dcee9f17e6e1139f96713ca36d99dc7b772ce0f8d3aef763d75a8bbe10f1f",
	"ttft-staircase-b-on/results.csv":            "36726ee646dbdac125782d1729d0068acd7dbb973a3d1862bcef099949655adc",
	"ttft-staircase-b-on/slo-published.csv":      "28d8b2aac88fbb33babed2502651640158ccfb65e0ce22e43e6fc942373a1bfa",
	"ttft-staircase-c-on/composite-results.csv":  "75abda9d976e2eb809a9de7e99d80cdd726fefbb9d9a0b65141294a2c0e8b2da",
	"ttft-staircase-c-on/results.csv":            "a2c948a2d5158031a0f291e56bde3d598649514c3b142a96fee07578ecb8e3e8",
	"ttft-staircase-c-on/slo-published.csv":      "ad46354cbb452fec5116aadac1cefd387638136226fcf495c25e5bd73c999a6f",
}
