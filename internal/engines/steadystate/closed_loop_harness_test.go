package steadystate

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/scalingpolicy"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The closed-loop harness (sweep1127 E4): the controller's own decisions fed
// back into a decode plant. Open-loop replay scores a new decision against
// readings the old decision produced, so it never sees the fill a decision
// lands the fleet at. Here every cycle runs
//
//	plant -> rows -> collectV2ModelRequest (settle, the saturation analyzer
//	with its learned state, the capacity build, the composite) -> the
//	cost-aware optimizer -> the sticky hold -> KEDA -> plant
//
// and the replica count the controller orders is the one the plant serves
// the next arrivals on.
//
// The plant is one aggregated decode variant. Its line ITL(k) = A k + B is
// the truth. Arrivals split over the Ready replicas (by a seeded per-replica
// weight), and each replica runs at the fill the shared forward model gives
// its own rate (whatif.FillAtRate on one replica: the decode fixed point
// k = cB/(1-cA)). At or past a replica's knee it runs at the knee's fill and
// the excess queues on it. KEDA scales up at once and down to the highest
// target published in its window; a new replica is Ready after the start.
//
// KEDA starts warm: its window holds the starting count, as an HPA that ran
// before the controller holds the running count (coldStart starts it empty).
//
// Not in the loop, besides the slo and throughput analyzers, the enforcer,
// the limiter and the share: optimizeV2's notePresentVariants,
// evictStaleLearnedState, pruneLastDecided, observeModelInputs and
// publishLearnerReports, and the no-decision CarryPublished. One variant is
// always present and decided every cycle, so the first three have nothing to
// evict or prune, and the last two only publish.
//
// Determinism: every draw comes from one source seeded per run, the
// analyzer reads the engine's fake clock set to the cycle instant, and the
// hold is passed the cycle instant.

// Harness constants: the plant's replica, and KEDA.
const (
	clModel         = "acme/loop"
	clNS            = "loop-ns"
	clVariant       = "loop-v"
	clCycle         = 15 * time.Second
	clCapacity      = 100_000.0 // KV tokens per replica
	clKVPerRequest  = 2000.0
	clInputTokens   = 1900.0
	clOutputTokens  = 200.0
	clB             = 0.010 // s per token at no load
	clReplicaCap    = 256
	clScaleUp       = 0.85
	clScaleDown     = 0.70
	clKVThreshold   = 0.80
	clHPAWindow     = 20 // KEDA's 300 s scale-down window, in cycles
	clStartCycles   = 5  // 75 s from an order to Ready
	clChatterWindow = 40 // a re-order within 10 min of a release is a pair
	// clPricingFill is the fill a replica is priced at: the KV threshold at
	// the scale-up target. A plant is placed by its gain there.
	clPricingFill = clKVThreshold * clScaleUp
)

// clPlant is the plant's truth: its decode line.
type clPlant struct{ line itl.Model }

// decode is one replica of the plant, as the shared forward model prices it.
func (p clPlant) decode() whatif.Decode {
	return whatif.Decode{
		Line:           p.line,
		Band:           whatif.FillBand{Lo: 0.15, Hi: 0.80},
		CapacityTokens: clCapacity,
		KVPerRequest:   clKVPerRequest,
		OutputTokens:   clOutputTokens,
		ReplicaCap:     clReplicaCap,
		Replicas:       1,
	}
}

// fill is the fill one replica runs at carrying rate, false at or past its
// knee.
func (p clPlant) fill(rate float64) (float64, bool) {
	a, ok := whatif.FillAtRate(p.decode(), rate).(whatif.Answer)
	if !ok {
		return 0, false
	}
	return a.Value, true
}

// knee is one replica's knee rate and the fill it runs at there.
func (p clPlant) knee() (rate, fill float64) {
	a, ok := whatif.KneeRate(p.decode()).(whatif.Answer)
	if !ok {
		return 0, 0
	}
	return a.Value, a.Basis.Fill
}

// gain is the loop gain A k / ITL(k) at fill k.
func (p clPlant) gain(k float64) float64 {
	fk := p.line.A * k
	return fk / (fk + p.line.B)
}

// clPlantFor is the plant whose loop gain is g at utilization u (fill
// u x clPricingFill), and the fleet rate that puts n replicas there.
func clPlantFor(g, u float64, n int) (clPlant, float64) {
	k := u * clPricingFill
	p := clPlant{line: itl.Model{A: g * clB / ((1 - g) * k), B: clB}}
	// Little's law at fill k: k C / KVreq sequences, each a token every ITL(k).
	perReplica := k * clCapacity / clKVPerRequest / (clOutputTokens * p.line.ITLAt(k))
	return p, perReplica * float64(n)
}

// clScenario is one closed-loop run.
type clScenario struct {
	plant clPlant
	// rate is the fleet's arrival rate at cycle c, before noise.
	rate   func(c int) float64
	n0     int // replicas at the start, all Ready
	cycles int
	// rateSigma is the lognormal sigma of the rate per cycle, podSigma of
	// each replica's share of it (drawn once per replica), itlSigma of each
	// reported ITL. seed seeds all three.
	rateSigma, podSigma, itlSigma float64
	seed                          int64
	// switches are set on the saturation analyzer of every process.
	switches map[string]bool
	// restartAt, when positive, restarts the controller before that cycle:
	// a new engine, which restores the learned-state snapshot the old one
	// wrote when snapshot is set, and starts from nothing when it is not.
	restartAt int
	snapshot  bool
	// linearAt, when positive, is the negative control's plant: the fleet's
	// resident KV is held at what linearAt replicas hold at the rate,
	// whatever the count, so a release raises each replica's fill by the
	// count ratio r alone -- the world the linear release arithmetic
	// prices. What it cannot fit under the knee's fill queues.
	linearAt int
	// frozen leaves the controller's targets unapplied: the fleet stays at
	// n0 whatever it orders. The counter's control: no release, no pair.
	frozen bool
	// The damping probes, each a mutation of the real path: noHold skips the
	// sticky hold, window replaces KEDA's clHPAWindow when positive (1 is no
	// window), and noITL withholds every ITL reading, so the analyzer learns
	// no line.
	noHold bool
	window int
	noITL  bool
	// capAt, when positive, lowers the scale target's maximum to capTo from
	// that cycle on: a quota cut, which KEDA applies at once, past its
	// window, releasing Ready replicas whatever their queues.
	capAt, capTo int
	// coldStart starts KEDA's window empty, so the first published target
	// can release at once. Off, the window holds n0 for its whole length.
	coldStart bool
	// tpot is the objective a cycle is scored against: the Ready replicas'
	// mean ITL over it is a miss. Zero scores the plant's ITL at the KV
	// threshold.
	tpot float64
}

// clPair is one release -> re-order pair.
type clPair struct {
	release, reorder int     // cycles
	from, to         int     // Ready replicas before and after the release
	gainBefore       float64 // the plant's gain at the fleet's fill before the release
	gainLand         float64 // at the fill the release landed at; 1 past the knee
}

// clRun is what one run did.
type clRun struct {
	ready, target []int     // per cycle
	fill, itl     []float64 // the Ready replicas' mean per cycle
	releases      []clPair  // every release; reorder is -1 for one not re-ordered
	pairs         []clPair
	saturated     int // cycles past the knee: a queue on any replica
	overSLO       int // cycles over the objective
	readyCycles   int // replica-cycles Ready
	restarted     bool
	restoredFrom  bool // the restarted engine found the old one's snapshot
	// dropped is the requests queued on the Ready replicas KEDA released,
	// and moved what the Ready survivors' queues grew by in those cycles.
	dropped, moved float64
	// line is the decode line the controller's own ITL tracker holds at the
	// end, refitted from its steady window (lineN readings), and lineSE its
	// slope's OLS standard error; lineSource is the learner's source.
	line       itl.Model
	lineOK     bool
	lineN      int
	lineSE     float64
	lineSource learn.Source
}

// slopeSE is the OLS standard error of the slope of ITL on K, NaN under
// three readings or with no spread in K.
func slopeSE(obs []itl.Observation) float64 {
	n := float64(len(obs))
	if len(obs) < 3 {
		return math.NaN()
	}
	var mk, my float64
	for _, o := range obs {
		mk += o.K
		my += o.ITLSec
	}
	mk, my = mk/n, my/n
	var sxx, sxy float64
	for _, o := range obs {
		sxx += (o.K - mk) * (o.K - mk)
		sxy += (o.K - mk) * (o.ITLSec - my)
	}
	if !(sxx > 0) {
		return math.NaN()
	}
	a := sxy / sxx
	b := my - a*mk
	var rss float64
	for _, o := range obs {
		r := o.ITLSec - (a*o.K + b)
		rss += r * r
	}
	return math.Sqrt(rss / (n - 2) / sxx)
}

// learnedLine reads the decode line e's saturation analyzer prices from.
func (r *clRun) learnedLine(e *Engine) {
	sat, ok := e.saturationAnalyzer().(*saturation.SaturationAnalyzer)
	if !ok {
		return
	}
	for _, rep := range sat.LearnerReports()[clNS+"|"+clModel] {
		if rep.Learner != learn.ITL || rep.PricingKey == "" {
			continue
		}
		obs := sat.ITLReadings(rep.PricingKey).Steady
		r.lineSource, r.lineN, r.lineSE = rep.Source, len(obs), slopeSE(obs)
		r.line, r.lineOK = itl.Fit(obs)
	}
}

// clPolicy is the scaling policy every run uses: saturation alone.
func clPolicy() config.ScalingPolicy {
	return config.ScalingPolicy{
		KvCacheThreshold: clKVThreshold, QueueLengthThreshold: 5,
		ScaleUpThreshold: clScaleUp, ScaleDownBoundary: clScaleDown,
		Analyzers: []config.AnalyzerScoreConfig{{Name: domain.SaturationAnalyzerName}},
	}
}

// clEngine is one controller process over k8s, on clock base.
func clEngine(t *testing.T, k8s client.Client, base *clocktesting.FakePassiveClock, switches map[string]bool) *Engine {
	t.Helper()
	cfg := config.NewTestConfig()
	config.SetLearnedStateSnapshotForTest(cfg, true)
	cfg.UpdateScalingPolicyConfigForNamespace(clNS, map[string]config.ScalingPolicy{config.GlobalDefaultsKey: clPolicy()})
	registry := source.NewSourceRegistry()
	registry.MustRegister("prometheus", replicaSource{modelID: clModel})
	e := newEngine(k8s, k8s, clientgoscheme.Scheme, nil, registry, cfg, allocation.NewNoOpLimiter("test"), base)
	sat, ok := e.saturationAnalyzer().(*saturation.SaturationAnalyzer)
	if !ok {
		t.Fatalf("the engine's saturation analyzer is a %T", e.saturationAnalyzer())
	}
	if err := sat.SetSwitchesForReplay(switches); err != nil {
		t.Fatalf("switches: %v", err)
	}
	return e
}

// clRow is replica pod's reading at fill k with queue waiting, carrying rate.
func clRow(pod string, k, itlSec float64, queue int, rate float64, readySince time.Time) domain.ReplicaMetrics {
	running := k * clCapacity / clKVPerRequest
	return domain.ReplicaMetrics{
		PodName: pod, VariantName: clVariant, Namespace: clNS, ModelID: clModel,
		Ready: true, ReadySince: readySince, StartSeconds: clStartCycles * clCycle.Seconds(), Revision: "r1",
		KvCacheUsage: k, KvCacheUsageKnown: true, KvUsageInstant: k, KvUsageInstantKnown: true,
		MaxRankKvCacheUsage: k, EngineRanks: 1,
		NumGpuBlocks: int64(clCapacity / 16), BlockSize: 16, TotalKvCapacityTokens: int64(clCapacity),
		TokensInUse: int64(k * clCapacity), RunningRequests: int(math.Round(running)), RunningRequestsKnown: true,
		QueueLength: queue, CapacityQueueLength: queue, CapacityQueueKnown: true,
		AvgInputTokens: clInputTokens, AvgOutputTokens: clOutputTokens,
		AvgInputTokensRecent: clInputTokens, AvgOutputTokensRecent: clOutputTokens,
		AvgServiceTime: clOutputTokens * itlSec, AvgTTFT: 0.2,
		AvgITL: itlSec, AvgITLKnown: true,
		GenerationTokenRate: running / itlSec, GenerationTokenRateKnown: true,
		PrefillComputedTokenRate: rate * clInputTokens, PrefillComputedTokenRateKnown: true,
		RequestRate: rate, RequestRateKnown: true,
		PreemptionRateKnown: true,
	}
}

// clReplica is one replica of the plant.
type clReplica struct {
	name       string
	readyAt    int // the cycle it is Ready from
	readySince time.Time
	weight     float64
	queue      float64 // requests waiting on it
}

// clCarry hands the queues of the removed replicas to the survivors, by
// weight, as the router re-sends them, and returns how many requests it
// handed. With no survivor weight the queue is lost and it returns 0.
func clCarry(survivors, removed []*clReplica) float64 {
	carried, w := 0.0, 0.0
	for _, p := range removed {
		carried += p.queue
	}
	for _, p := range survivors {
		w += p.weight
	}
	if !(carried > 0) || !(w > 0) {
		return 0
	}
	for _, p := range survivors {
		p.queue += carried * p.weight / w
	}
	return carried
}

// runClosedLoop drives sc to its last cycle.
func runClosedLoop(t *testing.T, sc clScenario) clRun {
	t.Helper()
	ctx := context.Background()
	rng := rand.New(rand.NewSource(sc.seed))
	lognormal := func(sigma float64) float64 {
		if sigma <= 0 {
			return 1
		}
		return math.Exp(sigma*rng.NormFloat64() - sigma*sigma/2)
	}
	start := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	base := clocktesting.NewFakePassiveClock(start)
	k8s := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).Build()
	e := clEngine(t, k8s, base, sc.switches)
	optimizer := allocation.NewCostAwareOptimizer()
	tpot := sc.tpot
	if tpot <= 0 {
		tpot = sc.plant.line.ITLAt(clKVThreshold)
	}
	kneeRate, kneeFill := sc.plant.knee()
	if !(kneeRate > 0) {
		t.Fatalf("the plant has no knee: %+v", sc.plant)
	}

	var pods []*clReplica
	added := 0
	addPod := func(readyAt int) {
		pods = append(pods, &clReplica{name: fmt.Sprintf("%s-%03d", clVariant, added), readyAt: readyAt,
			weight: lognormal(sc.podSigma)})
		added++
	}
	for range sc.n0 {
		addPod(-1)
	}
	for _, p := range pods {
		p.readySince = start.Add(-time.Hour)
	}

	window := clHPAWindow
	if sc.window > 0 {
		window = sc.window
	}
	var res clRun
	published := make([]int, 0, window+sc.cycles)
	if !sc.coldStart {
		for range window {
			published = append(published, sc.n0)
		}
	}
	havePublished, lastPub, pubAt := false, 0, start
	prevReady, prevFill := sc.n0, 0.0
	open := -1 // index into res.releases of the release a re-order would pair with

	for c := range sc.cycles {
		now := start.Add(time.Duration(c) * clCycle)
		base.SetTime(now)
		if sc.restartAt > 0 && c == sc.restartAt {
			// The process dies: its in-memory state goes with it. The
			// published value survives (it is on the scale target), the
			// sticky hold's mark of having decided does not.
			if !sc.snapshot {
				k8s = fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).Build()
			}
			e = clEngine(t, k8s, base, sc.switches)
			havePublished = false
			res.restarted = true
		}

		var ready []*clReplica
		for _, p := range pods {
			if p.readyAt <= c {
				if p.readySince.IsZero() {
					p.readySince = now
				}
				ready = append(ready, p)
			}
		}
		pending := len(pods) - len(ready)

		lam := sc.rate(c) * lognormal(sc.rateSigma)
		sumW := 0.0
		for _, p := range ready {
			sumW += p.weight
		}
		rows := make([]domain.ReplicaMetrics, 0, len(ready))
		fillSum, itlSum, truthSum, queued := 0.0, 0.0, 0.0, false
		for _, p := range ready {
			share := lam * p.weight / sumW
			var k float64
			if sc.linearAt > 0 {
				// The fleet holds a fixed KV; this replica its weight's part.
				// Past linearAt's knee, they run at the knee's fill.
				k0, ok := sc.plant.fill(lam / float64(sc.linearAt))
				if !ok {
					k0 = kneeFill
				}
				k = k0 * float64(sc.linearAt) * p.weight / sumW
				p.queue = 0
				if k > kneeFill {
					p.queue = (k - kneeFill) * clCapacity / clKVPerRequest
					k = kneeFill
					queued = true
				}
			} else {
				var ok bool
				k, ok = sc.plant.fill(share)
				// The queue grows at the excess over the knee and drains at
				// the spare under it; while one is held the replica runs full.
				p.queue = max(0, p.queue+(share-kneeRate)*clCycle.Seconds())
				if !ok || p.queue > 0 {
					k = kneeFill
					queued = true
				}
			}
			truth := sc.plant.line.ITLAt(k)
			lat := truth * lognormal(sc.itlSigma)
			// A replica draining a backlog serves at its knee rate.
			served := min(share, kneeRate)
			if p.queue > 0 {
				served = kneeRate
			}
			row := clRow(p.name, k, lat, int(math.Round(p.queue)), served, p.readySince)
			if sc.noITL {
				row.AvgITL, row.AvgITLKnown = 0, false
			}
			rows = append(rows, row)
			fillSum += k
			itlSum += lat
			truthSum += truth
		}
		meanFill, meanITL, meanTruth := 0.0, 0.0, 0.0
		if len(ready) > 0 {
			n := float64(len(ready))
			meanFill, meanITL, meanTruth = fillSum/n, itlSum/n, truthSum/n
		}
		if queued {
			res.saturated++
		}
		// Scored on the plant's truth, not on the noisy reading.
		if meanTruth > tpot {
			res.overSLO++
		}
		res.readyCycles += len(ready)
		res.ready = append(res.ready, len(ready))
		res.fill = append(res.fill, meanFill)
		res.itl = append(res.itl, meanITL)

		if len(ready) < prevReady {
			landing := 1.0
			if k, ok := sc.plant.fill(lam / float64(max(len(ready), 1))); ok {
				landing = sc.plant.gain(k)
			}
			res.releases = append(res.releases, clPair{release: c, reorder: -1, from: prevReady, to: len(ready),
				gainBefore: sc.plant.gain(prevFill), gainLand: landing})
			open = len(res.releases) - 1
		}
		prevReady, prevFill = len(ready), meanFill

		states := []domain.VariantReplicaState{{
			VariantName: clVariant, Role: domain.RoleBoth, CurrentReplicas: len(pods), DesiredReplicas: len(pods),
			PendingReplicas: pending, GPUsPerReplica: 1, AcceleratorName: "NVIDIA-H100-80GB-HBM3",
		}}
		meta := []domain.VariantMetadata{{VariantName: clVariant, Role: domain.RoleBoth, Cost: 1,
			ModelID: clModel, Namespace: clNS, AcceleratorName: "NVIDIA-H100-80GB-HBM3", GPUsPerReplica: 1}}

		release := e.clock.Pin()
		e.restoreLearnedState(ctx, now)
		if res.restarted && c == sc.restartAt {
			// Read before this cycle writes: a write marks the store seen too.
			res.restoredFrom = e.learnedState.seen
		}
		req, err := e.collectV2ModelRequest(ctx, clModel, clNS, rows, clPolicy(), states, meta, nil, nil, nil, lam)
		if err != nil {
			release()
			t.Fatalf("cycle %d: %v", c, err)
		}
		target, decided := len(pods), false
		if req != nil {
			decisions := optimizer.Optimize(ctx, []allocation.ModelScalingRequest{*req}, nil)
			if len(decisions) == 1 {
				d := decisions[0]
				if !sc.noHold {
					// As engine.go: the published value, the time of the last
					// cycle that decided it, and the engine's own age.
					d, _ = scalingpolicy.HoldPublishedScaleDown(d, lastPub, pubAt, havePublished,
						e.stickyAge(), now)
				}
				target, decided = max(d.TargetReplicas, 1), true
			}
		}
		e.writeLearnedState(ctx, now)
		release()

		if open >= 0 && target > len(ready) && c-res.releases[open].release <= clChatterWindow {
			res.releases[open].reorder = c
			res.pairs = append(res.pairs, res.releases[open])
			open = -1
		}
		if decided {
			lastPub, pubAt, havePublished = target, now, true
		}
		published = append(published, target)
		res.target = append(res.target, target)

		// KEDA: up at once; down to the highest value published in its
		// window, starting replicas first.
		windowMax := 0
		for i := max(0, len(published)-window); i < len(published); i++ {
			windowMax = max(windowMax, published[i])
		}
		scaleTo := target
		if sc.capAt > 0 && c >= sc.capAt {
			scaleTo, windowMax = min(scaleTo, sc.capTo), min(windowMax, sc.capTo)
		}
		switch {
		case sc.frozen:
		case scaleTo > len(pods):
			for range target - len(pods) {
				addPod(c + 1 + clStartCycles)
			}
		case windowMax < len(pods):
			drop := len(pods) - windowMax
			for i := len(pods) - 1; i >= 0 && drop > 0; i-- {
				if pods[i].readyAt > c {
					pods = append(pods[:i], pods[i+1:]...)
					drop--
				}
			}
			// Then the newest Ready ones. Their queue goes back to the
			// router, which hands it to the Ready survivors.
			removed := pods[len(pods)-drop:]
			pods = pods[:len(pods)-drop]
			var survivors []*clReplica
			gained := 0.0
			for _, p := range pods {
				if p.readyAt <= c {
					survivors = append(survivors, p)
					gained -= p.queue
				}
			}
			for _, p := range removed {
				res.dropped += p.queue
			}
			clCarry(survivors, removed)
			for _, p := range survivors {
				gained += p.queue
			}
			res.moved += gained
		}
	}
	res.learnedLine(e)
	return res
}

// lateReady is the mean Ready count over the run's second half.
func (r clRun) lateReady() float64 {
	h := len(r.ready) / 2
	sum := 0
	for _, n := range r.ready[h:] {
		sum += n
	}
	return float64(sum) / float64(len(r.ready)-h)
}

// fixedRate is a rate that does not move.
func fixedRate(rate float64) func(int) float64 { return func(int) float64 { return rate } }

// The harness is deterministic: the same scenario and seed run twice give
// the same trace, noise included.
func TestClosedLoopHarness_IsDeterministic(t *testing.T) {
	p, rate := clPlantFor(0.5, 0.80, 4)
	sc := clScenario{plant: p, rate: fixedRate(rate), n0: 9, cycles: 120,
		rateSigma: 0.10, podSigma: 0.05, itlSigma: 0.03, seed: 7}
	a, b := runClosedLoop(t, sc), runClosedLoop(t, sc)
	if fmt.Sprint(a.target) != fmt.Sprint(b.target) || fmt.Sprint(a.ready) != fmt.Sprint(b.ready) {
		t.Fatalf("two runs of one seed differ:\n%v\n%v", a.target, b.target)
	}
	if fmt.Sprint(a.itl) != fmt.Sprint(b.itl) {
		t.Fatal("two runs of one seed read different ITLs")
	}
}

// A known-stable case: loop gain 0.1, settling on 4 replicas from 9. The
// shipped controller releases once, to 4, when KEDA's window has passed,
// and holds it for the two hours: no pair, no cycle past the knee
// (measured: trace 9x20 4x460).
func TestClosedLoopHarness_ALowGainFleetSettles(t *testing.T) {
	p, rate := clPlantFor(0.1, 0.80, 4)
	r := runClosedLoop(t, clScenario{plant: p, rate: fixedRate(rate), n0: 9, cycles: clSweepCycles,
		podSigma: clPodSigma, itlSigma: clITLSigma, seed: clReadingSeed})
	t.Logf("trace %s, pairs %d, past the knee %d", clTrace(r), len(r.pairs), r.saturated)
	if len(r.pairs) != 0 || r.saturated != 0 {
		t.Errorf("%d pairs and %d cycles past the knee, want none", len(r.pairs), r.saturated)
	}
	// KEDA starts warm: its window holds the 9 it starts on, so nothing is
	// released inside it. From a cold window the release comes at cycle 1.
	if len(r.releases) == 0 || r.releases[0].release < clHPAWindow {
		t.Errorf("releases %+v: want the first at cycle %d or later, once KEDA's window has passed", r.releases, clHPAWindow)
	}
	for c, n := range r.ready[clSweepCycles/2:] {
		if n != r.ready[clSweepCycles/2] {
			t.Fatalf("hour 2 moves: %d at cycle %d, %d at its start", n, c+clSweepCycles/2, r.ready[clSweepCycles/2])
		}
	}
}

// clNoisyHighGain is the known-oscillating case: loop gain 0.6 at u 0.84 on
// six, from 13, under rate noise (sigma 0.10, seed 1).
func clNoisyHighGain() clScenario {
	p, rate := clPlantFor(0.6, 0.84, 6)
	return clScenario{plant: p, rate: fixedRate(rate), n0: 13, cycles: clSweepCycles,
		podSigma: clPodSigma, itlSigma: clITLSigma, rateSigma: clRateSigma, seed: 1}
}

// The negative control: the pair counter detects chatter when the real
// path is mutated to chatter. KEDA's scale-down window is the damper;
// without it (a window of one cycle) the known-oscillating case chatters
// about every ten minutes (measured: 32 pairs, 63 cycles past the knee).
// The shipped run is logged, and bounded only from above: a fix that
// removes its pairs must not read as a regression (measured: 1 pair, the first descent from 13
// once the window has passed, 0 in hour 2, 8 cycles past the knee).
//
// Frozen, the controller still runs but nothing it orders is applied, and
// the counter counts no release. That is true by construction (the Ready
// count falls only through KEDA), so it guards the counter against a
// refactor; it is not evidence about the loop.
func TestClosedLoopHarness_NegativeControls(t *testing.T) {
	shipped := runClosedLoop(t, clNoisyHighGain())
	noWindow := clNoisyHighGain()
	noWindow.window = 1
	mutated := runClosedLoop(t, noWindow)
	t.Logf("shipped: %d pairs (%d in hour 2), %d past the knee, trace %s",
		len(shipped.pairs), shipped.latePairs(), shipped.saturated, clTrace(shipped))
	t.Logf("no window: %d pairs, %d past the knee, trace %s",
		len(mutated.pairs), mutated.saturated, clTrace(mutated))
	if len(shipped.pairs) > clShippedPairBound {
		t.Errorf("shipped: %d pairs, more than the bound %d", len(shipped.pairs), clShippedPairBound)
	}
	if len(mutated.pairs) < 10 || len(mutated.pairs) < 5*len(shipped.pairs) {
		t.Errorf("without the window %d pairs, want at least 10 and five times the shipped %d",
			len(mutated.pairs), len(shipped.pairs))
	}
	frozen := clNoisyHighGain()
	frozen.frozen = true
	f := runClosedLoop(t, frozen)
	if len(f.releases) != 0 || len(f.pairs) != 0 {
		t.Errorf("frozen: %d releases and %d pairs, want none", len(f.releases), len(f.pairs))
	}
}

// A released replica's queue reaches the survivors by weight: 6 over
// weights 1 and 2 is 2 and 4. With no survivor, or nothing queued, nothing
// moves. The loop's own release is tested by
// TestClosedLoopHarness_AQuotaCutCarriesTheQueue.
func TestClosedLoopHarness_ARemovedQueueReachesTheSurvivors(t *testing.T) {
	a, b := &clReplica{weight: 1}, &clReplica{weight: 2}
	if got := clCarry([]*clReplica{a, b}, []*clReplica{{weight: 1, queue: 6}}); got != 6 {
		t.Errorf("carried %v, want 6", got)
	}
	if math.Abs(a.queue-2) > 1e-9 || math.Abs(b.queue-4) > 1e-9 {
		t.Errorf("survivors hold %v and %v, want 2 and 4", a.queue, b.queue)
	}
	// The negative cases: an empty queue moves nothing, and with no
	// survivor nothing is carried.
	c := &clReplica{weight: 1, queue: 1}
	if got := clCarry([]*clReplica{c}, []*clReplica{{weight: 1}}); got != 0 || c.queue != 1 {
		t.Errorf("an empty queue carried %v and left %v, want 0 and 1", got, c.queue)
	}
	if got := clCarry(nil, []*clReplica{{weight: 1, queue: 6}}); got != 0 {
		t.Errorf("with no survivor carried %v, want 0", got)
	}
}

// A quota cut under load releases queued Ready replicas, and the loop
// hands their queues to the survivors: what the survivors gain in the
// release cycle is what the released replicas held. Without the window the
// noisy case releases only on empty queues, so this is the run that shows
// the carry. The fleet runs at twice the rate four replicas carry at
// u 0.8, past the knee, so every replica queues from the first cycle; at
// cycle 10 the maximum drops to 2.
func TestClosedLoopHarness_AQuotaCutCarriesTheQueue(t *testing.T) {
	p, rate := clPlantFor(0.5, 0.80, 4)
	sc := clScenario{plant: p, rate: fixedRate(2 * rate), n0: 4, cycles: 20, seed: 7, capAt: 10, capTo: 2}
	r := runClosedLoop(t, sc)
	t.Logf("releases %+v, dropped %.2f, moved %.2f, trace %s", r.releases, r.dropped, r.moved, clTrace(r))
	if len(r.releases) == 0 || r.releases[0].release != sc.capAt+1 || r.ready[sc.capAt+1] != sc.capTo {
		t.Fatalf("releases %+v, Ready %v: want the cut to %d Ready at cycle %d", r.releases, r.ready, sc.capTo, sc.capAt+1)
	}
	if !(r.dropped > 1) {
		t.Fatalf("the released replicas held %.2f requests, want a standing queue", r.dropped)
	}
	if math.Abs(r.moved-r.dropped) > 1e-9*r.dropped {
		t.Errorf("the survivors gained %.2f requests, want the %.2f the released replicas held", r.moved, r.dropped)
	}
}

// clShippedPairBound bounds the shipped controller's pairs in the
// known-oscillating case from above only.
const clShippedPairBound = 5

// latePairs is the pairs re-ordered in the run's second half, past the
// first descent from 2n+1.
func (r clRun) latePairs() int {
	n := 0
	for _, p := range r.pairs {
		if p.reorder >= len(r.ready)/2 {
			n++
		}
	}
	return n
}

// replicaHours is the Ready replica-hours over the run.
func (r clRun) replicaHours() float64 {
	return float64(r.readyCycles) * clCycle.Hours()
}

// stepRate is rate until cycle at, then rate times by.
func stepRate(rate, by float64, at int) func(int) float64 {
	return func(c int) float64 {
		if c < at {
			return rate
		}
		return rate * by
	}
}

// (c) A restart at a chosen cycle. The restarted engine finds the snapshot
// the old one wrote when the scenario keeps it, and nothing when it does
// not; up to the restart the run is the run without one, cycle for cycle.
func TestClosedLoopHarness_RestartsAtAChosenCycle(t *testing.T) {
	p, rate := clPlantFor(0.5, 0.80, 6)
	base := clScenario{plant: p, rate: fixedRate(rate), n0: 13, cycles: 240,
		podSigma: clPodSigma, itlSigma: clITLSigma, rateSigma: clRateSigma, seed: 3}
	const at = 160
	plain := runClosedLoop(t, base)
	kept, lost := base, base
	kept.restartAt, kept.snapshot = at, true
	lost.restartAt = at
	withSnap, without := runClosedLoop(t, kept), runClosedLoop(t, lost)
	if plain.restarted || !withSnap.restarted || !without.restarted {
		t.Fatalf("restarted: plain %v, kept %v, lost %v", plain.restarted, withSnap.restarted, without.restarted)
	}
	if !withSnap.restoredFrom {
		t.Error("the restarted engine found no snapshot, though the scenario kept it")
	}
	if without.restoredFrom {
		t.Error("the restarted engine found a snapshot on a fresh store")
	}
	for _, r := range []clRun{withSnap, without} {
		if fmt.Sprint(r.target[:at]) != fmt.Sprint(plain.target[:at]) {
			t.Fatalf("before the restart the run differs from the run without one:\n%v\n%v", r.target[:at], plain.target[:at])
		}
	}
	t.Logf("targets from the restart: none %v; snapshot %v; nothing restored %v",
		plain.target[at:at+12], withSnap.target[at:at+12], without.target[at:at+12])

	// Known gap (#520's restart demand drop, sweep1127 E3): even with the
	// snapshot restored, the restarted controller orders below the run
	// without a restart for its first cycles (measured: [5 5 5 6] against
	// [8 7 7 8]), then recovers. dip counts the cycles of the first
	// clRestartSpan where it orders more than one below. A bumpless restart
	// makes dip 0 and fails this check: then flip it to want 0.
	dip := 0
	for c := at; c < at+clRestartSpan; c++ {
		if withSnap.target[c] < plain.target[c]-1 {
			dip++
		}
	}
	if dip == 0 {
		t.Errorf("known gap closed: the restart with the snapshot orders within one of no restart for its first %d cycles; flip this check to want 0", clRestartSpan)
	}
	// Past the dip the snapshot is what the run stands on: it is back
	// within one of the run without a restart, where the run that restored
	// nothing orders below it (measured: 7-8 against 4-5).
	var snapSum, lostSum int
	for c := at + clRestartSpan; c < at+clRestartSpan+clRestartTail; c++ {
		if d := withSnap.target[c] - plain.target[c]; d < -1 || d > 1 {
			t.Errorf("cycle %d after the restart: the snapshot run orders %d, the run without a restart %d",
				c-at, withSnap.target[c], plain.target[c])
		}
		snapSum += withSnap.target[c]
		lostSum += without.target[c]
	}
	if snapSum <= lostSum {
		t.Errorf("past the dip the snapshot run orders %d replica-cycles, the run that restored nothing %d: the snapshot changed nothing",
			snapSum, lostSum)
	}
}

// clRestartSpan is the cycles after a restart the known gap is read over,
// and clRestartTail the cycles after it the recovery is read over.
const (
	clRestartSpan = 5
	clRestartTail = 7
)

// (b) A switch flip scored against the switch off: the off run is the run
// with no switch set, cycle for cycle, and the on run is reported in replica
// hours, pairs, cycles past the knee and cycles over the objective. A load
// step that queues gives the drain price something to price.
//
// The flip must reach the controller, or the score says nothing. Two
// switches whose effect at the step is known prove it:
//   - SwitchQueuePricedAsDrain, on from the constructor: set off, the queue
//     is priced by occupancy's residency charge, not by its drain time, and
//     the step orders more (measured: a peak of 45 against 32, 9.93
//     replica-hours against 8.81);
//   - the scored flip, SwitchQueueDrainFluidAfterStart, planner-only: on, it
//     credits the replicas already starting, and the step's last cycles at
//     the peak order one fewer (measured: 3 cycles differ, 30 against 31).
//
// A switch that is never applied leaves both runs equal to the run with no
// switch set, and fails here.
func TestClosedLoopHarness_ASwitchFlipIsScoredAgainstOff(t *testing.T) {
	p, rate := clPlantFor(0.5, 0.80, 4)
	sc := clScenario{plant: p, rate: stepRate(rate, 2, 120), n0: 4, cycles: 240,
		podSigma: clPodSigma, itlSigma: clITLSigma, seed: clReadingSeed}
	none := runClosedLoop(t, sc)
	sc.switches = map[string]bool{saturation.SwitchQueueDrainFluidAfterStart: false}
	off := runClosedLoop(t, sc)
	sc.switches = map[string]bool{saturation.SwitchQueueDrainFluidAfterStart: true}
	on := runClosedLoop(t, sc)
	sc.switches = map[string]bool{saturation.SwitchQueuePricedAsDrain: false}
	occupancy := runClosedLoop(t, sc)
	if fmt.Sprint(off.target) != fmt.Sprint(none.target) {
		t.Fatalf("the switch set off is not the run with no switch set:\n%v\n%v", off.target, none.target)
	}
	if none.saturated == 0 {
		t.Fatal("premise: the step queued nothing")
	}
	for _, r := range []struct {
		name string
		run  clRun
	}{{"off", off}, {"on", on}, {"queue priced by occupancy", occupancy}} {
		t.Logf("%s: replica-hours %.2f, pairs %d, past the knee %d, over the objective %d, peak target %d, trace %s",
			r.name, r.run.replicaHours(), len(r.run.pairs), r.run.saturated, r.run.overSLO, slices.Max(r.run.target),
			clTrace(r.run))
	}
	if slices.Max(occupancy.target) <= slices.Max(none.target) {
		t.Errorf("%s off did not reach the controller: peak target %d, %d with no switch set",
			saturation.SwitchQueuePricedAsDrain, slices.Max(occupancy.target), slices.Max(none.target))
	}
	if fmt.Sprint(on.target) == fmt.Sprint(off.target) {
		t.Errorf("%s on did not reach the controller: the run is the run with it off",
			saturation.SwitchQueueDrainFluidAfterStart)
	}
}

// clTrace is a run's Ready counts, run-length coded: "9x6 5x40 ...".
func clTrace(r clRun) string {
	var b strings.Builder
	for i := 0; i < len(r.ready); {
		j := i
		for j < len(r.ready) && r.ready[j] == r.ready[i] {
			j++
		}
		fmt.Fprintf(&b, "%dx%d ", r.ready[i], j-i)
		i = j
	}
	return strings.TrimSpace(b.String())
}

// The release sweep: E1's grid (sweep1127/e1, release_plant_test.go on its
// branch), run through the real analyzer. Gains x utilizations x settle
// counts, each from 2n+1 replicas, two hours of 15 s cycles: once with the
// rate fixed, then with lognormal rate noise on each seed.
var (
	clGains   = []float64{0.01, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9}
	clUtils   = []float64{0.72, 0.76, 0.80, 0.84}
	clSettles = []int{2, 3, 4, 6, 9}
	clSeeds   = []int64{1, 2, 3, 4, 5}
)

// The sweep's noise, stated before any arm was scored on it. The rate's is
// E1's. The readings' (a replica's share of the arrivals, and its reported
// ITL) is what makes the controller's tracker learn the line with a
// standard error, rather than read it exactly; the deterministic runs carry
// it too, from clReadingSeed, and only their rate is fixed.
const (
	clSweepCycles = 480
	clRateSigma   = 0.10
	clPodSigma    = 0.05
	clITLSigma    = 0.05
	clReadingSeed = 0
)

// clGainStats is the sweep at one plant gain.
type clGainStats struct {
	g                                float64
	runs, chat, pairs                int
	late                             int // deterministic pairs re-ordered in hour 2
	noisyRuns, noisyChat, noisyPairs int
	noisyLate                        int     // noisy pairs in hour 2
	lateReady                        float64 // deterministic, mean Ready in hour 2
	saturated, noisySaturated        int     // cycles past the knee
	// slope is the learned slope over the true one, and slopeSE its
	// standard error over the true slope, means over the deterministic runs
	// that hold a line; lines is how many did.
	slope, slopeSE float64
	lines          int
}

// clGainBins are the bins of the gain at a release: E1's DEV-count bins.
var clGainBins = []float64{0, 0.3, 0.5, 0.7, 1.0001}

// clBinned is releases and pairs per bin of the gain before the release.
type clBinned struct{ releases, pairs []int }

func newCLBinned() clBinned {
	return clBinned{releases: make([]int, len(clGainBins)-1), pairs: make([]int, len(clGainBins)-1)}
}

func (b clBinned) add(r clRun) {
	bin := func(g float64) int {
		for i := 1; i < len(clGainBins); i++ {
			if g < clGainBins[i] {
				return i - 1
			}
		}
		return len(clGainBins) - 2
	}
	for _, rel := range r.releases {
		i := bin(rel.gainBefore)
		b.releases[i]++
		if rel.reorder >= 0 {
			b.pairs[i]++
		}
	}
}

// clSweepResult is a whole sweep.
type clSweepResult struct {
	gains         []clGainStats
	det, noisy    clBinned
	cycles, cells int
}

// clSweep runs the grid with switches on the saturation analyzer, from an
// empty KEDA window when cold.
func clSweep(t *testing.T, switches map[string]bool, cold bool) clSweepResult {
	t.Helper()
	out := clSweepResult{det: newCLBinned(), noisy: newCLBinned()}
	for _, g := range clGains {
		st := clGainStats{g: g}
		for _, u := range clUtils {
			for _, n := range clSettles {
				p, rate := clPlantFor(g, u, n)
				sc := clScenario{plant: p, rate: fixedRate(rate), n0: 2*n + 1, cycles: clSweepCycles,
					podSigma: clPodSigma, itlSigma: clITLSigma, seed: clReadingSeed, switches: switches, coldStart: cold}
				r := runClosedLoop(t, sc)
				out.cycles += sc.cycles
				out.cells++
				st.runs++
				st.pairs += len(r.pairs)
				st.late += r.latePairs()
				if len(r.pairs) > 0 {
					st.chat++
				}
				st.lateReady += r.lateReady()
				st.saturated += r.saturated
				if r.lineOK {
					st.lines++
					st.slope += r.line.A / p.line.A
					st.slopeSE += r.lineSE / p.line.A
				}
				out.det.add(r)
				t.Logf("g=%.2f u=%.2f n*=%d: releases=%d pairs=%d ready2h=%.2f sat=%d line A/A0=%.3f SE/A0=%.3f n=%d src=%s trace=%s",
					g, u, n, len(r.releases), len(r.pairs), r.lateReady(), r.saturated,
					r.line.A/p.line.A, r.lineSE/p.line.A, r.lineN, r.lineSource, clTrace(r))
				for _, seed := range clSeeds {
					sc.rateSigma, sc.seed = clRateSigma, seed
					r := runClosedLoop(t, sc)
					out.cycles += sc.cycles
					st.noisyRuns++
					st.noisyPairs += len(r.pairs)
					for _, pr := range r.pairs {
						if pr.reorder >= clSweepCycles/2 {
							st.noisyLate++
						}
					}
					if len(r.pairs) > 0 {
						st.noisyChat++
					}
					st.noisySaturated += r.saturated
					out.noisy.add(r)
				}
			}
		}
		st.lateReady /= float64(st.runs)
		if st.lines > 0 {
			st.slope /= float64(st.lines)
			st.slopeSE /= float64(st.lines)
		}
		out.gains = append(out.gains, st)
	}
	return out
}

// table is the sweep per gain in E1's columns, then the learned line, then
// the releases binned by the gain before them.
func (s clSweepResult) table() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-5s | %-4s %-4s %-5s %-4s | %-5s %-5s %-6s %-5s | %-7s %-5s %-6s | %-5s %-6s %-6s\n",
		"g", "runs", "chat", "pairs", "late", "nruns", "nchat", "npairs", "nlate", "ready2h", "sat", "nsat", "lines", "A/A0", "SE/A0")
	for _, r := range s.gains {
		fmt.Fprintf(&b, "%-5.2f | %-4d %-4d %-5d %-4d | %-5d %-5d %-6d %-5d | %-7.3f %-5d %-6d | %-5d %-6.3f %-6.3f\n",
			r.g, r.runs, r.chat, r.pairs, r.late, r.noisyRuns, r.noisyChat, r.noisyPairs, r.noisyLate,
			r.lateReady, r.saturated, r.noisySaturated, r.lines, r.slope, r.slopeSE)
	}
	fmt.Fprintf(&b, "\nby the plant gain at the fill before the release (the E1 DEV bins):\n")
	fmt.Fprintf(&b, "%-11s | %-8s %-6s | %-8s %-6s\n", "bin", "releases", "pairs", "nrelease", "npairs")
	for i := 0; i+1 < len(clGainBins); i++ {
		fmt.Fprintf(&b, "[%.1f, %.1f) | %-8d %-6d | %-8d %-6d\n", clGainBins[i], min(clGainBins[i+1], 1),
			s.det.releases[i], s.det.pairs[i], s.noisy.releases[i], s.noisy.pairs[i])
	}
	return b.String()
}

// clSwitchesFromEnv parses E4_SWEEP_SWITCHES, "name=true,name=false".
func clSwitchesFromEnv(t *testing.T) map[string]bool {
	t.Helper()
	raw := os.Getenv("E4_SWEEP_SWITCHES")
	if raw == "" {
		return nil
	}
	out := map[string]bool{}
	for _, kv := range strings.Split(raw, ",") {
		name, val, ok := strings.Cut(strings.TrimSpace(kv), "=")
		on, err := strconv.ParseBool(val)
		if !ok || err != nil {
			t.Fatalf("E4_SWEEP_SWITCHES: %q is not name=bool", kv)
		}
		out[name] = on
	}
	return out
}

// TestClosedLoopHarness_ReleaseSweep is the scoring run of E1's grid in the
// closed loop: 200 deterministic and 1000 noisy runs of two hours. It runs
// only with E4_SWEEP=1 (it takes minutes, not seconds), with the saturation
// switches of E4_SWEEP_SWITCHES (from an empty KEDA window with
// E4_SWEEP_COLD=1), and asserts only that the whole grid ran;
// its table is the score.
func TestClosedLoopHarness_ReleaseSweep(t *testing.T) {
	if os.Getenv("E4_SWEEP") != "1" {
		t.Skip("the scoring sweep runs with E4_SWEEP=1")
	}
	sw := clSwitchesFromEnv(t)
	cold := os.Getenv("E4_SWEEP_COLD") == "1"
	res := clSweep(t, sw, cold)
	want := len(clGains) * len(clUtils) * len(clSettles)
	if res.cells != want || res.cycles != want*(1+len(clSeeds))*clSweepCycles {
		t.Fatalf("the sweep ran %d cells and %d cycles, want %d and %d", res.cells, res.cycles,
			want, want*(1+len(clSeeds))*clSweepCycles)
	}
	t.Logf("switches %v, cold start %v%s", sw, cold, res.table())
}

// TestClosedLoopHarness_Probe logs single runs, closed and open loop, for
// exploring: E4_PROBE is "g,u,n[,seed[,sigma]]".
func TestClosedLoopHarness_Probe(t *testing.T) {
	raw := os.Getenv("E4_PROBE")
	if raw == "" {
		t.Skip("set E4_PROBE=g,u,n[,seed[,sigma]]")
	}
	f := strings.Split(raw, ",")
	num := func(i int, def float64) float64 {
		if i >= len(f) {
			return def
		}
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			t.Fatalf("E4_PROBE field %d: %v", i, err)
		}
		return v
	}
	g, u, n := num(0, 0.5), num(1, 0.8), int(num(2, 4))
	p, rate := clPlantFor(g, u, n)
	for _, v := range []struct {
		name string
		mut  func(*clScenario)
	}{
		{"shipped", func(*clScenario) {}},
		{"no-hold", func(s *clScenario) { s.noHold = true }},
		{"no-window", func(s *clScenario) { s.window = 1 }},
		{"no-line", func(s *clScenario) { s.noITL = true }},
		{"none-of-them", func(s *clScenario) { s.noHold, s.window, s.noITL = true, 1, true }},
		{"linear-plant", func(s *clScenario) { s.linearAt = n }},
	} {
		sc := clScenario{plant: p, rate: fixedRate(rate), n0: 2*n + 1, cycles: clSweepCycles,
			podSigma: clPodSigma, itlSigma: clITLSigma, seed: int64(num(3, 0)), rateSigma: num(4, 0),
			switches: clSwitchesFromEnv(t)}
		v.mut(&sc)
		started := time.Now()
		r := runClosedLoop(t, sc)
		t.Logf("%s g=%.2f u=%.2f n*=%d (%s): releases=%d pairs=%d ready2h=%.2f sat=%d over=%d line=%+v ok=%v n=%d SE=%.4g src=%s (true %+v)\ntrace %s",
			v.name, g, u, n, time.Since(started), len(r.releases), len(r.pairs), r.lateReady(), r.saturated, r.overSLO,
			r.line, r.lineOK, r.lineN, r.lineSE, r.lineSource, p.line, clTrace(r))
		for _, pr := range r.pairs {
			t.Logf("  pair %+v", pr)
		}
	}
}
