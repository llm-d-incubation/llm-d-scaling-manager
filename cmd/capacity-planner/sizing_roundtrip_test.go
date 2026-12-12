package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The sizing round trip: every replica count the day plan and the replayed
// controller produce on a learner golden, priced back through the day plan's
// own forward models at the bucket's sized rate and shape, with the group
// that sized the bucket (whatifapi.DayPlanResponse.PriceAt). The forward
// models are scored elsewhere against what was measured; this is the
// inverse, where a count can move while every forward score stays put
// (docs/developer-guide/testing.md, The sizing round trip).
//
// It asserts:
//
//   - the planner's self-consistency, exactly: its count meets the plan's
//     own limit test at the bucket, and one fewer of either role misses it;
//   - the planner's latency round trip: its count meets the latency targets
//     below the decode knee, and one fewer misses them, but for the replicas
//     more the operating-point cap on a knee buys where it binds (one at a
//     P/D role's few replicas);
//   - a ratchet on the controller's class shares, both switch sets, in
//     testdata/sizing-roundtrip.golden: consistent, over, under and unpriced
//     buckets per role, against the smallest count the forward models say
//     meets the targets. A share that worsens by more than one bucket, or a
//     largest gap that grows, fails; -update rewrites the file;
//   - no silent unpriced: every unpriced bucket names its refusal;
//   - an anchor: the forward TPOT at the fleet that ran, over the TPOT it
//     measured, within 20% on at least the share of buckets the golden
//     records. Where under 60% of buckets are within 20%, the forward model
//     is not the truth there, and the latency round trip and the controller
//     shares are reported, not asserted; so are they on an aggregated plan
//     priced on an assumed term (assumedB);
//   - a measured crossing, forward-free: a producer's decode count against
//     the highest rate each decode count that ran met the TPOT target at.
//
// No sealed lab recording and no private day enters it: only the learner
// goldens, every one of them (TestSizingRoundTrip_EveryGoldenHasAFleet).

// sizingGoldenFile is the ratchet's golden.
const sizingGoldenFile = "testdata/sizing-roundtrip.golden"

// The SLO a recording whose policy sets none is planned and replayed at, as
// the replay server the panel runs on is started (--ttft-target 8s
// --tpot-target 20ms).
const (
	roundTripTTFT = 8.0
	roundTripTPOT = 0.020
)

// roundTripAnchorValid is the share of buckets whose forward TPOT is within
// 20% of the measured one, at or above which the forward model decides.
const roundTripAnchorValid = 0.6

// roundTripFleet is one fleet of a golden: the model and its variants, as
// learnreplay.StateQuery and InputsRequest.DecodeVariant name them. A golden
// of several models or decode variants has a fleet each.
type roundTripFleet struct {
	golden, model, decode string
}

// name is the fleet's name in the golden and in the subtest.
func (f roundTripFleet) name() string {
	return strings.Join([]string{f.golden, cmp.Or(f.model, "-"), cmp.Or(f.decode, "-")}, "/")
}

// roundTripFleets is every fleet of every learner golden. The aggregated
// and decode-only fleets are opened too: the day plan sizes their pods on
// the aggregated models (whatifapi.DayPlanResponse.Aggregated), one count
// priced back on TTFT and TPOT both where each prices, and the TTFT half
// skipped where it is not priced (a decode variant alone).
var roundTripFleets = []roundTripFleet{
	{golden: "acceptance", model: "model-01", decode: "variant-01"},
	{golden: "acceptance", model: "model-02"},
	{golden: "acceptance", model: "model-03", decode: "variant-04"},
	{golden: "acceptance", model: "model-03", decode: "variant-05"},
	{golden: "e1", model: "model-02"},
	{golden: "e1", model: "model-03"},
	{golden: "e1-tuned", model: "model-02"},
	{golden: "e1-tuned", model: "model-03"},
	{golden: "engine", model: "model-01", decode: "variant-01"},
	{golden: "engine", model: "model-02"},
	{golden: "engine", model: "model-03", decode: "variant-04"},
	{golden: "engine", model: "model-03", decode: "variant-05"},
	{golden: "mu-paths", decode: "variant-01"},
	{golden: "mu-paths", decode: "variant-03"},
	{golden: "ols-sweep"},
	{golden: "ols-sweep-slo"},
	{golden: "ols-sweep-slo-restart"},
	{golden: "pd-restart"},
	{golden: "start-restored", decode: "variant-01"},
	{golden: "start-seed", decode: "variant-01"},
	{golden: "start-seed", decode: "variant-02"},
	{golden: "start-seed-restart", decode: "variant-01"},
	{golden: "start-seed-restart-2", decode: "variant-01"},
	{golden: "throughput-sweep"},
	{golden: "throughput-sweep-restart"},
	{golden: "ttft-open-loop-long"},
	{golden: "ttft-open-loop-short"},
	{golden: "ttft-saturated"},
	{golden: "ttft-staircase-a-off"},
	{golden: "ttft-staircase-b-off"},
	{golden: "ttft-staircase-b-on"},
	{golden: "ttft-staircase-c-on"},
	{golden: "ttft-three-pods"},
}

// TestSizingRoundTrip_EveryGoldenHasAFleet fails on a learner golden the
// round trip does not open: a golden added must be added here too.
func TestSizingRoundTrip_EveryGoldenHasAFleet(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(stairDir, "goldens.yaml"))
	require.NoError(t, err)
	var list struct {
		Goldens []struct {
			Name string `json:"name"`
		} `json:"goldens"`
	}
	require.NoError(t, yaml.Unmarshal(b, &list))
	require.NotEmpty(t, list.Goldens, "goldens.yaml lists no golden")
	have := map[string]bool{}
	for _, f := range roundTripFleets {
		have[f.golden] = true
	}
	for _, g := range list.Goldens {
		if !have[g.Name] {
			t.Errorf("golden %s has no fleet in roundTripFleets: add each of its models (and decode variants)", g.Name)
		}
		delete(have, g.Name)
	}
	for n := range have {
		t.Errorf("roundTripFleets names %s, which goldens.yaml does not list", n)
	}
}

// Producers of a count.
const (
	producerPlanner = "planner"
	producerShipped = "ctl-" + whatifapi.ControllerAsShipped
	producerRecipe  = "ctl-" + whatifapi.ControllerPlannerRecipe
)

// Roles a share is counted for.
const (
	rolePrefillRT = "prefill"
	roleDecodeRT  = "decode"
)

// roundTripShares is one producer's classes at one role over a fleet's
// buckets: the count equal to the smallest that meets the latency targets
// (the other role held at the producer's), over or under it, or unpriced
// with the refusal that left it so. MaxOver and MaxUnder are the largest
// gaps, Under2 the buckets under by 2 or more (under2At, with the gap), and
// AtRefused the producer's count at each unpriced bucket, by count.
type roundTripShares struct {
	Consistent, Over, Under, Under2 int
	MaxOver, MaxUnder               int
	Unpriced                        map[string]int
	AtRefused                       map[int]int
	under2At                        map[time.Time]int
}

// roundTripAnchor is a fleet's anchor: of the buckets the fleet that ran was
// priced and measured at, how many read a forward TPOT within 20% of the
// measured, and the median ratio.
type roundTripAnchor struct {
	Priced, Within int
	Median         float64
	Source         string
}

// valid says the forward model decides on the fleet.
func (a roundTripAnchor) valid() bool {
	return a.Priced > 0 && float64(a.Within) >= roundTripAnchorValid*float64(a.Priced)
}

// roundTripMeasured is one producer's measured-crossing classes over the
// buckets: ok (its decode count met at a rate at or above the bucket's),
// over (one fewer met there), under (its count missed at a rate at or below)
// and none (no evidence near the rate).
type roundTripMeasured struct {
	OK, Over, Under, None int
	Counts                []int
	// class is each bucket's class, by its start.
	class map[time.Time]string
}

// Measured-crossing classes.
const (
	measuredOK    = "ok"
	measuredOver  = "over"
	measuredUnder = "under"
	measuredNone  = "none"
)

// roundTripResult is what one fleet gives the golden.
type roundTripResult struct {
	fleet    string
	shares   map[string]map[string]*roundTripShares // producer -> role
	anchor   *roundTripAnchor
	measured map[string]*roundTripMeasured
	asserted bool
}

// TestSizingRoundTrip is the round trip over every fleet of every golden;
// see the comment at the top of the file.
func TestSizingRoundTrip(t *testing.T) {
	start := time.Now()
	var mu sync.Mutex
	got := map[string]*roundTripResult{}
	t.Run("fleets", func(t *testing.T) {
		for _, f := range roundTripFleets {
			t.Run(f.name(), func(t *testing.T) {
				t.Parallel()
				r := roundTrip(t, f)
				mu.Lock()
				got[r.fleet] = r
				mu.Unlock()
			})
		}
	})
	t.Logf("sizing round trip: %d fleets in %s", len(got), time.Since(start).Round(time.Second))
	if t.Failed() {
		// A fleet that failed gave no lines, or lines that are not to be
		// ratcheted or recorded.
		return
	}
	lines := roundTripLines(got)
	if *update {
		require.NoError(t, os.WriteFile(sizingGoldenFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644))
		return
	}
	want, err := readRoundTripGolden(sizingGoldenFile)
	require.NoError(t, err, "go test ./cmd/capacity-planner -run TestSizingRoundTrip -update writes it")
	checkRoundTripRatchet(t, got, want)
}

// roundTrip prices one fleet's counts back, asserting what holds on any
// fleet (self-consistency, named refusals) and returning the rest for the
// ratchet.
func roundTrip(t *testing.T, f roundTripFleet) *roundTripResult {
	ctx := context.Background()
	out := &roundTripResult{fleet: f.name(), shares: map[string]map[string]*roundTripShares{}}
	flags := dayPlanFlags{recording: stair(f.golden), model: f.model, decodeVariant: f.decode,
		minRequests: whatifapi.DefaultMinRequests, bucket: whatifapi.DefaultDayPlanStep.String(), noSelfCheck: true}
	t0 := time.Now()
	phase := func(name string) {
		t.Logf("%s: %s %s", out.fleet, name, time.Since(t0).Round(time.Millisecond))
		t0 = time.Now()
	}
	defer phase("priced")
	res, err := resolveDay(ctx, &flags, io.Discard)
	require.NoError(t, err)
	phase("resolved")
	req, err := flags.request()
	require.NoError(t, err)
	req.ExperimentalModels = flags.rankMixtureTTFT || flags.tpotDistribution
	req.KeepSizing = true
	req.SLO = roundTripSLO(res.Inputs.Policy)
	// Each switch set's replay is its own controller over its own pass of
	// the recording: the two run side by side.
	ctl := map[string][]whatifapi.ReplayedCycle{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, set := range whatifapi.ControllerSwitchSets {
		wg.Go(func() {
			cycles, err := replayRoundTripController(f, set)
			assert.NoError(t, err, "controller %s", set)
			mu.Lock()
			ctl[set] = cycles
			mu.Unlock()
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	phase("controller replayed")
	plan, err := whatifapi.DayPlan(ctx, res, req, "schema-v"+strconv.Itoa(schemaVersion))
	phase("planned")
	require.NoError(t, err)
	require.Equal(t, res.Inputs.Fleet.Prefill == nil, plan.Aggregated != nil,
		"a fleet with no prefill role is planned on the aggregated models, and only such a fleet")
	// The planner always answers: no bucket of any fleet is refused, whatever
	// its models price (whatifapi's answerRefusedBucket answers each, flagged).
	for _, b := range plan.Buckets {
		assert.NotEqual(t, whatifapi.BucketRefused, b.Status, "%s: bucket %s refused, flags %v",
			f.name(), b.Start.UTC().Format(time.RFC3339), b.Flags)
	}
	step := time.Duration(plan.Step * float64(time.Second))
	p := &roundTripPricer{ctx: ctx, t: t, plan: plan, cache: map[roundTripKey]whatifapi.BucketPoint{}}
	measured := measuredByBucket(plan, res.Latency, step)
	out.anchor = p.anchor(measured)
	// An aggregated plan priced on an assumed term (the planner's line on a
	// B read from its floor) is new pricing on an assumption: its latency
	// round trip and the controller's shares are reported, not asserted,
	// whatever its anchor reads. Its self-consistency is asserted.
	out.asserted = out.anchor.valid() && !assumedB(plan)
	p.planner(out)
	byBucket := map[string]map[time.Time]whatifapi.FleetCounts{}
	for _, set := range whatifapi.ControllerSwitchSets {
		byBucket[set] = map[time.Time]whatifapi.FleetCounts{}
		for at, x := range controllerByBucket(ctl[set], plan, step) {
			byBucket[set][at] = x
		}
		out.shares["ctl-"+set] = p.shares(byBucket[set])
	}
	out.measured = p.measuredCrossing(measured, byBucket)
	if out.asserted {
		// An absolute guard where the anchor validates the forward model:
		// the controller never asks two or more replicas fewer than it
		// prices. A decode count the recording measured meeting the TPOT
		// target at the bucket's rate or above is not under, whatever the
		// forward model says (its decode knee reads low there): the measured
		// crossing decides where it has the evidence.
		for _, set := range whatifapi.ControllerSwitchSets {
			prod := "ctl-" + set
			for _, role := range []string{rolePrefillRT, roleDecodeRT} {
				s := out.shares[prod][role]
				if s == nil {
					// An aggregated fleet has no prefill role.
					continue
				}
				for _, at := range slices.SortedFunc(maps.Keys(s.under2At), time.Time.Compare) {
					x := byBucket[set][at]
					c := ""
					if m := out.measured[prod]; m != nil && role == roleDecodeRT {
						c = m.class[at]
					}
					if c == measuredOK || c == measuredOver {
						t.Logf("%s %s: controller %s asks %s %d, %d under the forward minimum, and %d measured meeting the TPOT target at this rate or above (measured %s): not under",
							out.fleet, at.Format(time.TimeOnly), set, role, x.Decode, s.under2At[at], x.Decode, c)
						continue
					}
					if role == roleDecodeRT && fallbackPricedAt(plan, at) {
						// The forward minimum is the planner's provisional
						// decode fallback line (saturation.decode-fallback-
						// line, off in the controller): it reads low, so it
						// sizes more, inside its calibrated band; or the
						// decode class prior where too few readings gave
						// even that (saturation.decode-class-prior), as
						// provisional. A count under it is reported, not
						// asserted, as an assumed B is.
						t.Logf("%s %s: controller %s asks %s %d, %d under the forward minimum priced on the planner's decode fallback line (%s): reported, not asserted",
							out.fleet, at.Format(time.TimeOnly), set, role, x.Decode, s.under2At[at], whatif.DecodeFallbackLine)
						continue
					}
					t.Errorf("%s %s: controller %s asks %s %d/%d, %d under the forward minimum, where the anchor validates the forward model (measured crossing %q)",
						out.fleet, at.Format(time.TimeOnly), set, role, x.Prefill, x.Decode, s.under2At[at], cmp.Or(c, measuredNone))
				}
			}
		}
	}
	return out
}

// roundTripSLO is the request's SLO: the policy's targets, and where it sets
// none, the replay server's (roundTripTTFT, roundTripTPOT).
func roundTripSLO(p whatifapi.PolicyInfo) *whatifapi.SLORequest {
	slo := &whatifapi.SLORequest{}
	if p.TTFT == nil {
		slo.TTFT = &whatifapi.Objective{Target: ptrTo(roundTripTTFT), Statistic: "p90"}
	}
	if p.TPOT == nil {
		slo.TPOT = &whatifapi.Objective{Target: ptrTo(roundTripTPOT), Statistic: "mean"}
	}
	if slo.TTFT == nil && slo.TPOT == nil {
		return nil
	}
	return slo
}

// replayRoundTripController replays the controller over f's recording with
// set's switches, as the replay server does (servedSources.ReplayController),
// at the SLO the page opens at where the recording's policy sets none: the
// server's.
func replayRoundTripController(f roundTripFleet, set string) (out []whatifapi.ReplayedCycle, err error) {
	ctx := context.Background()
	src := &servedSources{recordings: filepath.Join(stairDir, f.golden), warn: io.Discard}
	slo := whatifapi.ControllerSLO{
		TTFT: &whatifapi.PolicyObjective{Statistic: "p90", Seconds: roundTripTTFT, From: whatifapi.PolicyFromServer},
		TPOT: &whatifapi.PolicyObjective{Statistic: "mean", Seconds: roundTripTPOT, From: whatifapi.PolicyFromServer}}
	st, err := src.ReplayController(ctx, whatifapi.InputsRequest{Model: f.model, DecodeVariant: f.decode,
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "recording.jsonl.gz"}}, set, slo)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	for {
		c, ok, err := st.Next(ctx)
		if err != nil || !ok {
			return out, err
		}
		out = append(out, c)
	}
}

// controllerByBucket is the replayed controller's X per bucket of the plan's
// step, each role's median over the bucket's cycles that read it, as the day
// plan reads it (whatifapi.DayController.Needed). A bucket with a warm-up
// cycle is left out: its counts are a cold start's. With a plan, only its
// buckets; with none, every step the cycles fall in.
func controllerByBucket(cycles []whatifapi.ReplayedCycle, plan *whatifapi.DayPlanResponse, step time.Duration) map[time.Time]whatifapi.FleetCounts {
	type acc struct {
		p, d []int
		warm bool
	}
	by := map[time.Time]*acc{}
	for _, c := range cycles {
		at := c.At.UTC().Truncate(step)
		a := by[at]
		if a == nil {
			a = &acc{}
			by[at] = a
		}
		a.warm = a.warm || c.WarmUp
		if c.Controller.SuggestedRead {
			a.p, a.d = append(a.p, c.Controller.PrefillSuggested), append(a.d, c.Controller.DecodeSuggested)
		}
	}
	keep := func(time.Time) bool { return true }
	if plan != nil {
		starts := map[time.Time]bool{}
		for _, b := range plan.Buckets {
			starts[b.Start.UTC()] = true
		}
		keep = func(at time.Time) bool { return starts[at] }
	}
	out := map[time.Time]whatifapi.FleetCounts{}
	for at, a := range by {
		if a.warm || len(a.d) == 0 || !keep(at) {
			continue
		}
		out[at] = whatifapi.FleetCounts{Prefill: medianOfInts(a.p), Decode: medianOfInts(a.d)}
	}
	return out
}

// medianOfInts is the median of xs, the lower middle of an even count, as
// the day plan's medians.
func medianOfInts(xs []int) int {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[(len(s)-1)/2]
}

// roundTripMeasure is what a bucket measured: its mean rate, the fleet that
// ran, and its mean TPOT, the router's where it read one, else the engines'
// mean ITL.
type roundTripMeasure struct {
	start  time.Time
	actual whatifapi.FleetCounts
	rate   float64
	tpot   float64
	router bool
}

// measuredByBucket is each bucket's measured TPOT, over the cycles in it.
func measuredByBucket(plan *whatifapi.DayPlanResponse, lat []whatifapi.LatencySample, step time.Duration) []roundTripMeasure {
	type sums struct{ ts, tc, itl float64 }
	by := map[time.Time]*sums{}
	n := map[time.Time]int{}
	for _, l := range lat {
		at := l.At.UTC().Truncate(step)
		s := by[at]
		if s == nil {
			s = &sums{}
			by[at] = s
		}
		if r := l.Router; r != nil && r.TPOTCountRate > 0 {
			s.ts += r.TPOTSumRate
			s.tc += r.TPOTCountRate
		}
		if l.EngineITLMean > 0 {
			s.itl += l.EngineITLMean
			n[at]++
		}
	}
	var out []roundTripMeasure
	for _, b := range plan.Buckets {
		s := by[b.Start.UTC()]
		if s == nil || b.Actual == nil || b.Rate == nil || b.Actual.Decode < 1 || !(b.Rate.Mean > 0) {
			continue
		}
		m := roundTripMeasure{start: b.Start, actual: *b.Actual, rate: b.Rate.Mean}
		switch {
		case s.tc > 0:
			m.tpot, m.router = s.ts/s.tc, true
		case n[b.Start.UTC()] > 0:
			m.tpot = s.itl / float64(n[b.Start.UTC()])
		default:
			continue
		}
		out = append(out, m)
	}
	return out
}

// roundTripKey is one count priced at one bucket and rate.
type roundTripKey struct {
	start time.Time
	n     whatifapi.FleetCounts
	rate  string
}

// roundTripPricer prices counts at a plan's buckets, once each.
type roundTripPricer struct {
	ctx   context.Context
	t     *testing.T
	plan  *whatifapi.DayPlanResponse
	cache map[roundTripKey]whatifapi.BucketPoint
}

// at is n priced at the bucket that starts at start; ok false where the
// plan kept no group for it.
func (p *roundTripPricer) at(start time.Time, n whatifapi.FleetCounts, rate string) (whatifapi.BucketPoint, bool) {
	k := roundTripKey{start, n, rate}
	if v, ok := p.cache[k]; ok {
		return v, true
	}
	v, ok, err := p.plan.PriceAt(p.ctx, start, n, rate)
	require.NoError(p.t, err)
	if ok {
		p.cache[k] = v
	}
	return v, ok
}

// minimum is the smallest count of role, the other held at n's, that meets
// the role's latency target (at its band's low end) at the bucket's sized
// rate, within the plan's bound; why names the refusal where none does.
func (p *roundTripPricer) minimum(start time.Time, n whatifapi.FleetCounts, role string) (m int, why string) {
	return p.minimumOn(start, n, role, false)
}

// minimumOn is minimum, at each latency's point where point is set rather
// than its band's low end: the basis an aggregated plan sizes on, whose
// fallback line (a B read from its floor) carries a band a P/D figure does
// not.
func (p *roundTripPricer) minimumOn(start time.Time, n whatifapi.FleetCounts, role string, point bool) (m int, why string) {
	bound := p.plan.MaxReplicas.Decode
	if role == rolePrefillRT {
		bound = p.plan.MaxReplicas.Prefill
	}
	price := func(c int) (whatifapi.BucketPoint, bool) {
		x := n
		if role == rolePrefillRT {
			x.Prefill = c
		} else {
			x.Decode = c
		}
		return p.at(start, x, whatifapi.PriceAtSized)
	}
	// refused is the latency's refusal at pt, "" where it is priced.
	refused := func(pt whatifapi.BucketPoint) string {
		switch {
		case role == rolePrefillRT && pt.TTFTRefused != "":
			return "TTFT:" + pt.TTFTRefused
		case role == roleDecodeRT && pt.TPOTRefused != "":
			return "TPOT:" + pt.TPOTRefused
		case role == roleDecodeRT && pt.KneeRefused != "":
			return "DecodeKnee:" + pt.KneeRefused
		case role == roleDecodeRT && pt.Aggregated && !pt.MeetsTTFTBand && pt.TTFTRefused != "":
			return "TTFT:" + pt.TTFTRefused
		}
		return ""
	}
	for c := 1; c <= bound; c++ {
		pt, ok := price(c)
		if !ok {
			return 0, "NoBucketGroup"
		}
		if role == rolePrefillRT && pt.DecodeOnly {
			return 0, "PrefillNotPriced:" + p.refusal("prefill", "ttft")
		}
		tpotMet, ttftMet := pt.MeetsTPOTBand, pt.MeetsTTFTBand
		if point {
			tpotMet, ttftMet = pt.MeetsTPOT, pt.MeetsTTFT
		}
		met := tpotMet
		switch {
		case role == rolePrefillRT:
			met = ttftMet
		case pt.Aggregated:
			// One count serves both latencies (a TTFT not priced gates
			// nothing: whatifapi.BucketPoint.MeetsTTFTBand).
			met = met && ttftMet
		}
		if met {
			return c, ""
		}
		// A refusal that holds at the bound too (no line, a pinned B) holds
		// at every count: none meets. One that more replicas lift (a count
		// saturated at the rate) does not stop the scan.
		if why := refused(pt); why != "" {
			if top, _ := price(bound); refused(top) != "" {
				return 0, refused(top)
			}
		}
	}
	if top, _ := price(bound); refused(top) != "" {
		return 0, refused(top)
	}
	return 0, "Unmeetable"
}

// refusal is the reason the plan refused role's term with, "" none.
func (p *roundTripPricer) refusal(role, term string) string {
	for _, r := range p.plan.Refused {
		if r.Role == role && r.Term == term {
			return r.Reason
		}
	}
	return ""
}

// classify adds the count n produced at the bucket that starts at start to
// s, for role.
func (p *roundTripPricer) classify(s *roundTripShares, start time.Time, n whatifapi.FleetCounts, role string) {
	got := n.Decode
	if role == rolePrefillRT {
		got = n.Prefill
	}
	m, why := p.minimum(start, n, role)
	switch {
	case why != "":
		s.Unpriced[why]++
		s.AtRefused[got]++
	case got == m:
		s.Consistent++
	case got > m:
		s.Over++
		s.MaxOver = max(s.MaxOver, got-m)
	default:
		s.Under++
		s.MaxUnder = max(s.MaxUnder, m-got)
		if m-got >= 2 {
			s.Under2++
			if s.under2At == nil {
				s.under2At = map[time.Time]int{}
			}
			s.under2At[start] = m - got
		}
	}
}

// shares is a producer's classes over by, its count per bucket, by role.
func (p *roundTripPricer) shares(by map[time.Time]whatifapi.FleetCounts) map[string]*roundTripShares {
	out := map[string]*roundTripShares{}
	roles := []string{rolePrefillRT, roleDecodeRT}
	if p.plan.Aggregated != nil {
		// One count, the pods'.
		roles = []string{roleDecodeRT}
	}
	for _, role := range roles {
		out[role] = &roundTripShares{Unpriced: map[string]int{}, AtRefused: map[int]int{}}
	}
	for _, start := range slices.SortedFunc(maps.Keys(by), time.Time.Compare) {
		n := by[start]
		if n.Decode < 1 {
			continue
		}
		n.Prefill = max(n.Prefill, 1)
		if _, ok := p.at(start, n, whatifapi.PriceAtSized); !ok {
			// A bucket the plan did not reach a group for (no data, too
			// little): no forward model priced it, and none is asked.
			continue
		}
		for _, role := range roles {
			p.classify(out[role], start, n, role)
		}
	}
	return out
}

// planner checks the day plan's own counts: self-consistency exactly, and,
// where the anchor validates the forward model, the latency round trip. It
// adds the planner's shares to out.
func (p *roundTripPricer) planner(out *roundTripResult) {
	t := p.t
	by := map[time.Time]whatifapi.FleetCounts{}
	for _, b := range p.plan.Buckets {
		if b.Needed == nil {
			continue
		}
		n := whatifapi.FleetCounts{Prefill: 1, Decode: b.Needed.Decode}
		if b.Needed.Prefill != nil {
			n.Prefill = *b.Needed.Prefill
		}
		by[b.Start] = n
		at, ok := p.at(b.Start, n, whatifapi.PriceAtSized)
		require.True(t, ok, "%s: bucket %s is sized but the plan kept no group for it", out.fleet, b.Start)
		if slices.Contains(b.Flags, string(whatif.NothingKnown)) {
			// Answered at the largest count searched, nothing bounding the
			// pods: there is no limit of its own to meet, and the
			// self-consistency below has nothing to read.
			require.Contains(t, b.Flags, string(whatif.AnsweredRefusal), "%s %s", out.fleet, b.Start)
			continue
		}
		if !at.MeetsLimit {
			t.Errorf("%s %s: the planner's %d/%d misses its own limit at %.4g r/s (limit %s)", out.fleet, b.Start.Format(time.TimeOnly),
				n.Prefill, n.Decode, at.Rate, figureWords(at.Limit))
		}
		fewer := []whatifapi.FleetCounts{{Prefill: n.Prefill, Decode: n.Decode - 1}}
		if !at.DecodeOnly {
			fewer = append(fewer, whatifapi.FleetCounts{Prefill: n.Prefill - 1, Decode: n.Decode})
		}
		for _, x := range fewer {
			if x.Prefill < 1 || x.Decode < 1 {
				continue
			}
			if pt, _ := p.at(b.Start, x, whatifapi.PriceAtSized); pt.MeetsLimit {
				t.Errorf("%s %s: the planner sized %d/%d, but %d/%d meets its limit at %.4g r/s too (limit %s)", out.fleet,
					b.Start.Format(time.TimeOnly), n.Prefill, n.Decode, x.Prefill, x.Decode, at.Rate, figureWords(pt.Limit))
			}
		}
		for _, role := range []string{roleDecodeRT, rolePrefillRT} {
			if role == rolePrefillRT && at.DecodeOnly {
				continue
			}
			m, why := p.minimumOn(b.Start, n, role, at.Aggregated)
			got := n.Decode
			if role == rolePrefillRT {
				got = n.Prefill
			}
			if why != "" || !out.asserted {
				continue
			}
			// Replicas over what the latency asks are the operating point's
			// headroom on a knee: allowed where one fewer misses the limit
			// at the headroom and reaches it at headroom 1, and no more of
			// them than the cap buys on a knee linear in the count, the
			// latency minimum over the headroom (one, at the few replicas a
			// P/D role runs; more on an aggregated fleet of tens of pods).
			less := n
			if role == rolePrefillRT {
				less.Prefill--
			} else {
				less.Decode--
			}
			capOver := max(1, int(math.Ceil(float64(m)/p.plan.Headroom-1e-9))-m)
			// An over-ask on the safe side of a provisional figure is
			// reported, not asserted; an under-ask is asserted everywhere.
			// Decode priced on the fallback line or the class prior is such a
			// figure. So is a TTFT the TTFT fallback priced: the plan sizes
			// prefill where the fallback's band's upper side meets the
			// target (whatif.RateForTTFT on the fallback, widened past the
			// prefill work the pods were seen to serve), while the latency
			// minimum here reads its central figure (MeetsTTFT).
			over := t.Errorf
			if why := provisionalAt(p.plan, b.Start, role); why != "" {
				over = func(format string, args ...any) {
					t.Logf(format+": reported, not asserted ("+why+")", args...)
				}
			}
			switch {
			case got < m:
				t.Errorf("%s %s: the planner's %s %d misses the latency targets the forward models price at %.4g r/s; %d meets them",
					out.fleet, b.Start.Format(time.TimeOnly), role, got, at.Rate, m)
			case got > m && got-m <= capOver:
				pt, _ := p.at(b.Start, less, whatifapi.PriceAtSized)
				switch {
				case figureReachesRate(pt.LimitNoHeadroom, at.Rate):
				case role == roleDecodeRT && at.DecodeOnly && figureReachesRate(pt.DecodeKnee, at.Rate):
					// Decode alone is held at its knee's safe edge, the
					// band's lower edge, as the planner's fleet limit and
					// the plan's cap hold it (heldDecodeLimit): one fewer
					// reaches the rate at its point knee, not at that edge.
					// The band buys the replica, on the safe side of a knee
					// it does not know closer: reported, not asserted.
					t.Logf("%s %s: the planner's %s %d is %d over the latency minimum %d on the knee's band (one fewer: point knee %s, "+
						"held at headroom 1 %s, rate %.4g r/s): reported, not asserted", out.fleet, b.Start.Format(time.TimeOnly), role, got, got-m, m,
						figureWords(pt.DecodeKnee), figureWords(pt.LimitNoHeadroom), at.Rate)
				default:
					over("%s %s: the planner's %s %d is %d over the latency minimum %d, and the knee cap does not bind there "+
						"(limit at headroom 1 %s, rate %.4g r/s)", out.fleet, b.Start.Format(time.TimeOnly), role, got, got-m, m, figureWords(pt.LimitNoHeadroom), at.Rate)
				}
			case got > m:
				over("%s %s: the planner's %s %d is %d over the latency minimum %d at %.4g r/s, more than the %d the knee cap at headroom %.2f buys",
					out.fleet, b.Start.Format(time.TimeOnly), role, got, got-m, m, at.Rate, capOver, p.plan.Headroom)
			}
		}
	}
	out.shares[producerPlanner] = p.shares(by)
}

// anchor prices the fleet that ran at each measured bucket's mean rate and
// compares its TPOT with the measured one.
func (p *roundTripPricer) anchor(measured []roundTripMeasure) *roundTripAnchor {
	a := &roundTripAnchor{Source: "none"}
	var ratios []float64
	router, engine := 0, 0
	for _, m := range measured {
		pt, ok := p.at(m.start, whatifapi.FleetCounts{Prefill: max(m.actual.Prefill, 1), Decode: m.actual.Decode}, whatifapi.PriceAtMean)
		if !ok || pt.TPOT == nil || pt.TPOT.Value == nil {
			continue
		}
		r := *pt.TPOT.Value / m.tpot
		if math.IsNaN(r) || math.IsInf(r, 0) {
			continue
		}
		ratios = append(ratios, r)
		a.Priced++
		if math.Abs(r-1) <= 0.2 {
			a.Within++
		}
		if m.router {
			router++
		} else {
			engine++
		}
	}
	if len(ratios) > 0 {
		sort.Float64s(ratios)
		a.Median = ratios[(len(ratios)-1)/2]
	}
	switch {
	case router > 0 && engine > 0:
		a.Source = "router+engine"
	case router > 0:
		a.Source = "router"
	case engine > 0:
		a.Source = "engine"
	}
	return a
}

// measuredCrossing judges each producer's decode count against what the
// counts that ran measured: a bucket at count n and mean rate r that met the
// TPOT target says n holds every rate to r, one that missed says n does not
// hold r. The highest rate a count met at is its measured capacity; a miss
// below it is a transient, not the count's limit.
func (p *roundTripPricer) measuredCrossing(measured []roundTripMeasure, ctl map[string]map[time.Time]whatifapi.FleetCounts) map[string]*roundTripMeasured {
	if p.plan.TPOT == nil {
		return nil
	}
	target := p.plan.TPOT.Target
	met, missed := map[int][]float64{}, map[int][]float64{}
	for _, m := range measured {
		if m.tpot <= target {
			met[m.actual.Decode] = append(met[m.actual.Decode], m.rate)
		} else {
			missed[m.actual.Decode] = append(missed[m.actual.Decode], m.rate)
		}
	}
	if len(met)+len(missed) == 0 {
		return nil
	}
	counts := slices.Sorted(maps.Keys(met))
	for n := range missed {
		if !slices.Contains(counts, n) {
			counts = append(counts, n)
		}
	}
	slices.Sort(counts)
	top := func(n int) (float64, bool) {
		if len(met[n]) == 0 {
			return 0, false
		}
		return slices.Max(met[n]), true
	}
	judge := func(by map[time.Time]whatifapi.FleetCounts) *roundTripMeasured {
		out := &roundTripMeasured{Counts: counts, class: map[time.Time]string{}}
		for _, b := range p.plan.Buckets {
			n, ok := by[b.Start]
			if !ok || b.SizedRate == nil {
				continue
			}
			r := *b.SizedRate
			t1, ok1 := top(n.Decode - 1)
			t0, ok0 := top(n.Decode)
			c := measuredNone
			switch {
			case ok1 && t1 >= r:
				c = measuredOver
				out.Over++
			case ok0 && t0 >= r:
				c = measuredOK
				out.OK++
			case slices.ContainsFunc(missed[n.Decode], func(x float64) bool { return x <= r }):
				c = measuredUnder
				out.Under++
			default:
				out.None++
			}
			out.class[b.Start] = c
		}
		return out
	}
	planned := map[time.Time]whatifapi.FleetCounts{}
	for _, b := range p.plan.Buckets {
		if b.Needed != nil {
			planned[b.Start] = whatifapi.FleetCounts{Decode: b.Needed.Decode}
		}
	}
	out := map[string]*roundTripMeasured{producerPlanner: judge(planned)}
	for _, set := range whatifapi.ControllerSwitchSets {
		out["ctl-"+set] = judge(ctl[set])
	}
	return out
}

// figureReachesRate says f's value reaches rate.
func figureReachesRate(f whatifapi.Figure, rate float64) bool {
	return f.Value != nil && *f.Value >= rate
}

// figureWords is f in words, for a message.
func figureWords(f whatifapi.Figure) string {
	switch {
	case f.Refused != nil:
		return "refused " + f.Refused.Reason
	case f.Value == nil:
		return "not priced"
	}
	return fmt.Sprintf("%.4g %s", *f.Value, f.Unit)
}

// The golden's lines: one shares line per fleet, producer and role, one
// anchor line per P/D fleet, one measured line per fleet and producer with
// measured evidence. Each is its kind, its key fields and key=value fields.

// roundTripLines is got as the golden's lines, sorted.
func roundTripLines(got map[string]*roundTripResult) []string {
	lines := []string{
		"# The sizing round trip's ratchet (cmd/capacity-planner/sizing_roundtrip_test.go). Written by",
		"# go test ./cmd/capacity-planner -run TestSizingRoundTrip -update; never by hand.",
	}
	var body []string
	for _, r := range got {
		for prod, roles := range r.shares {
			for role, s := range roles {
				body = append(body, fmt.Sprintf("shares %s %s %s consistent=%d over=%d under=%d under2=%d maxOver=%d maxUnder=%d unpriced=%s atRefused=%s asserted=%t",
					r.fleet, prod, role, s.Consistent, s.Over, s.Under, s.Under2, s.MaxOver, s.MaxUnder, countsWords(s.Unpriced), intCountsWords(s.AtRefused), r.asserted))
			}
		}
		if a := r.anchor; a != nil {
			body = append(body, fmt.Sprintf("anchor %s - - priced=%d within20=%d median=%.2f source=%s validated=%t", r.fleet, a.Priced, a.Within, a.Median, a.Source, a.valid()))
		}
		for prod, m := range r.measured {
			cs := make([]string, len(m.Counts))
			for i, c := range m.Counts {
				cs[i] = strconv.Itoa(c)
			}
			body = append(body, fmt.Sprintf("measured %s %s decode ok=%d over=%d under=%d none=%d counts=%s", r.fleet, prod, m.OK, m.Over, m.Under, m.None, cmp.Or(strings.Join(cs, ","), "-")))
		}
	}
	slices.Sort(body)
	return append(lines, body...)
}

// countsWords is counts as reason:n pairs, sorted; "-" for none.
func countsWords(counts map[string]int) string {
	out := make([]string, 0, len(counts))
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		out = append(out, fmt.Sprintf("%s:%d", k, counts[k]))
	}
	return cmp.Or(strings.Join(out, ","), "-")
}

// intCountsWords is counts by count as n:buckets pairs, sorted; "-" for none.
func intCountsWords(counts map[int]int) string {
	out := make([]string, 0, len(counts))
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		out = append(out, fmt.Sprintf("%d:%d", k, counts[k]))
	}
	return cmp.Or(strings.Join(out, ","), "-")
}

// roundTripLine is one golden line: its key (kind, fleet, producer, role)
// and its fields.
type roundTripLine struct {
	key    string
	fields map[string]string
}

// parseRoundTripLine reads one line.
func parseRoundTripLine(s string) (roundTripLine, error) {
	parts := strings.Fields(s)
	if len(parts) < 4 {
		return roundTripLine{}, fmt.Errorf("line %q: want a kind, a fleet, a producer and a role", s)
	}
	l := roundTripLine{key: strings.Join(parts[:4], " "), fields: map[string]string{}}
	for _, kv := range parts[4:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return roundTripLine{}, fmt.Errorf("line %q: field %q has no =", s, kv)
		}
		l.fields[k] = v
	}
	return l, nil
}

// readRoundTripGolden is the golden's lines by key.
func readRoundTripGolden(path string) (map[string]roundTripLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]roundTripLine{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		s := strings.TrimSpace(sc.Text())
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		l, err := parseRoundTripLine(s)
		if err != nil {
			return nil, err
		}
		out[l.key] = l
	}
	return out, sc.Err()
}

// checkRoundTripRatchet fails where got is worse than want: a share worse by
// more than one bucket, a largest gap that grew, an anchor that lost more
// than one bucket within 20%, a measured under-ask more, a line missing from
// either side. A line whose fleet's anchor does not validate is reported,
// not asserted. Every unpriced share must name its refusal.
func checkRoundTripRatchet(t *testing.T, got map[string]*roundTripResult, want map[string]roundTripLine) {
	have := map[string]roundTripLine{}
	for _, s := range roundTripLines(got) {
		if strings.HasPrefix(s, "#") {
			continue
		}
		l, err := parseRoundTripLine(s)
		require.NoError(t, err)
		have[l.key] = l
	}
	num := func(l roundTripLine, k string) int {
		n, err := strconv.Atoi(l.fields[k])
		require.NoError(t, err, "%s: field %s", l.key, k)
		return n
	}
	total := func(s string) int {
		n := 0
		if s == "-" {
			return 0
		}
		for _, kv := range strings.Split(s, ",") {
			_, v, _ := strings.Cut(kv, ":")
			x, _ := strconv.Atoi(v)
			n += x
		}
		return n
	}
	improved := 0
	for _, k := range slices.Sorted(maps.Keys(have)) {
		g := have[k]
		if strings.HasPrefix(k, "shares ") {
			// Each unpriced share is reason:buckets; a reason, or a part of
			// one (TPOT:NoLine), that is empty is a silent refusal.
			for _, kv := range strings.Split(g.fields["unpriced"], ",") {
				if kv == "-" {
					continue
				}
				r := kv[:max(strings.LastIndex(kv, ":"), 0)]
				if r == "" || slices.Contains(strings.Split(r, ":"), "") {
					t.Errorf("%s: an unpriced bucket names no refusal (%s)", k, g.fields["unpriced"])
				}
			}
		}
		w, ok := want[k]
		if !ok {
			t.Errorf("%s: not in %s (go test ./cmd/capacity-planner -run TestSizingRoundTrip -update writes it)", k, sizingGoldenFile)
			continue
		}
		asserted, err := strconv.ParseBool(cmp.Or(g.fields["asserted"], "true"))
		require.NoError(t, err, "%s: asserted", k)
		var worse []string
		switch {
		case strings.HasPrefix(k, "shares "):
			if d := num(w, "consistent") - num(g, "consistent"); d > 1 {
				worse = append(worse, fmt.Sprintf("consistent %d -> %d", num(w, "consistent"), num(g, "consistent")))
			}
			for _, f := range []string{"over", "under", "under2"} {
				if d := num(g, f) - num(w, f); d > 1 {
					worse = append(worse, fmt.Sprintf("%s %d -> %d", f, num(w, f), num(g, f)))
				}
			}
			if d := total(g.fields["unpriced"]) - total(w.fields["unpriced"]); d > 1 {
				worse = append(worse, fmt.Sprintf("unpriced %s -> %s", w.fields["unpriced"], g.fields["unpriced"]))
			}
			for _, f := range []string{"maxOver", "maxUnder"} {
				if num(g, f) > num(w, f) {
					worse = append(worse, fmt.Sprintf("%s %d -> %d", f, num(w, f), num(g, f)))
				}
			}
		case strings.HasPrefix(k, "anchor "):
			if num(w, "within20")-num(g, "within20") > 1 {
				worse = append(worse, fmt.Sprintf("within20 %d -> %d of %d", num(w, "within20"), num(g, "within20"), num(g, "priced")))
			}
			asserted = true
		case strings.HasPrefix(k, "measured "):
			if num(g, "under") > num(w, "under") {
				worse = append(worse, fmt.Sprintf("measured under %d -> %d", num(w, "under"), num(g, "under")))
			}
		}
		switch {
		case len(worse) > 0 && asserted:
			t.Errorf("%s worsened: %s\n  was: %s", k, strings.Join(worse, "; "), lineWords(w))
		case len(worse) > 0:
			t.Logf("%s worsened (not asserted: the anchor does not validate the forward model): %s", k, strings.Join(worse, "; "))
		case lineWords(w) != lineWords(g):
			improved++
			t.Logf("%s moved within the ratchet: %s -> %s", k, lineWords(w), lineWords(g))
		}
	}
	for k := range want {
		if _, ok := have[k]; !ok {
			t.Errorf("%s: in %s but not produced", k, sizingGoldenFile)
		}
	}
	if improved > 0 {
		t.Logf("%d lines moved within the ratchet: -update records them", improved)
	}
}

// lineWords is l's fields in a fixed order, for a message.
func lineWords(l roundTripLine) string {
	out := make([]string, 0, len(l.fields))
	for _, k := range slices.Sorted(maps.Keys(l.fields)) {
		out = append(out, k+"="+l.fields[k])
	}
	return strings.Join(out, " ")
}

// fallbackPricedAt reports whether the plan's bucket that starts at was
// priced on the planner's decode fallback line (whatif.DecodeFallbackLine)
// or on the decode class prior (whatif.DecodeClassPrior).
func fallbackPricedAt(plan *whatifapi.DayPlanResponse, at time.Time) bool {
	return slices.ContainsFunc(plan.Buckets, func(b whatifapi.DayBucket) bool {
		return b.Start.Equal(at) && (slices.Contains(b.Flags, string(whatif.DecodeFallbackLine)) ||
			slices.Contains(b.Flags, string(whatif.DecodeClassPrior)))
	})
}

// provisionalAt is why role's count at the plan's bucket that starts at is
// sized on the safe side of a provisional figure, "" where it is not: decode
// on the fallback line or the class prior (fallbackPricedAt), and either role
// on the TTFT fallback (whatif.TTFTFallback), sized at its band's upper side:
// the decode pods' KV pull is in the TTFT, so decode is sized there too.
func provisionalAt(plan *whatifapi.DayPlanResponse, at time.Time, role string) string {
	if role == roleDecodeRT && fallbackPricedAt(plan, at) {
		return "provisional decode line"
	}
	if slices.ContainsFunc(plan.Buckets, func(b whatifapi.DayBucket) bool {
		return b.Start.Equal(at) && slices.Contains(b.Flags, string(whatif.TTFTFallback))
	}) {
		return "TTFT fallback, sized at its band's upper side"
	}
	return ""
}

// assumedB says a bucket of plan is priced on the planner's decode line with
// its B read from the floor below its band (whatifapi.FlagAssumedITLBFromFloor).
func assumedB(plan *whatifapi.DayPlanResponse) bool {
	return slices.ContainsFunc(plan.Buckets, func(b whatifapi.DayBucket) bool {
		return slices.Contains(b.Flags, whatifapi.FlagAssumedITLBFromFloor)
	})
}
