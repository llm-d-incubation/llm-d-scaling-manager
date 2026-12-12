package saturation

import (
	"math"
	"slices"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The decode windows C38 and C39 pool (whatif.PriorWindow), and the eps and
// class prior they price (docs/plans/engine/model-port-1208.md §7).
//
// Each decode variant's readings by running sequences are kept over the ITL
// line's window (itl.DefaultObservationMaxAge). Once a window, a variant
// whose readings identify its own eps (itl.SequenceReadings.SingleStepShare)
// or whose line is a fresh full fit leaves a PriorWindow: its hardware, this
// analyzer's run, the line's slope over intercept and its eps. The windows
// go out in the learned state (LearnedState.PriorWindows), bounded
// (maxPriorWindows) and aged as the shared lines are (BucketRetention).
//
// Only windows another run left are priced: those a seed carries
// (LearnedState.Seed). The analyzer's own windows, and those its own snapshot
// restores, are written for a seed made from this run and never price this
// run, as the reference prices each run on the other runs' windows. So with
// no seed eps is 0 and the class prior is the table's: C36, to the bit.

// maxPriorWindows bounds the windows kept, the analyzer's own and a seed's
// each: the oldest goes first.
const maxPriorWindows = 64

// PriorWindowSnapshot is one whatif.PriorWindow as the learned state carries
// it, with when it was recorded.
type PriorWindowSnapshot struct {
	Accelerator string `json:"accelerator"`
	GPUs        int    `json:"gpus"`
	Model       string `json:"model"`
	// RunStart names the run that recorded the window: when it recorded its
	// first (runName). A time, not a name, so a recording's export keeps it
	// and its replay writes it again.
	RunStart time.Time `json:"runStart"`
	// Ratio is the line's slope over intercept, 0 where the window fitted
	// no line.
	Ratio float64 `json:"ratio,omitempty"`
	// StepShare is the window's own eps, read where StepShareIdentified.
	StepShare           float64   `json:"stepShare,omitempty"`
	StepShareIdentified bool      `json:"stepShareIdentified,omitempty"`
	At                  time.Time `json:"at"`
}

func (s PriorWindowSnapshot) window() whatif.PriorWindow {
	return whatif.PriorWindow{Key: whatif.HardwareKey{Accelerator: s.Accelerator, GPUs: s.GPUs, Model: s.Model},
		Run: runName(s.RunStart), Ratio: s.Ratio, StepShare: s.StepShare, StepShareIdentified: s.StepShareIdentified}
}

func priorWindowSnapshot(w whatif.PriorWindow, runStart, at time.Time) PriorWindowSnapshot {
	return PriorWindowSnapshot{Accelerator: w.Key.Accelerator, GPUs: w.Key.GPUs, Model: w.Key.Model, RunStart: runStart,
		Ratio: w.Ratio, StepShare: w.StepShare, StepShareIdentified: w.StepShareIdentified, At: at}
}

// runName is the whatif.PriorWindow.Run of the run that started at start,
// "" for none.
func runName(start time.Time) string {
	if start.IsZero() {
		return ""
	}
	return start.UTC().Format(time.RFC3339Nano)
}

// stepSharePool is the analyzer's windows. Its own lock: the pool is read
// from the slo analyzer and the replay, and written from a cycle.
type stepSharePool struct {
	mu sync.Mutex
	// run names this analyzer's windows: the time of its first, so a replay
	// names them alike every time (runName).
	run time.Time
	// readings is each ITL window key's readings by sequences, and
	// lastWindow when the key last left a window.
	readings   map[string]*itl.SequenceReadings
	lastWindow map[string]time.Time
	// own is what this analyzer recorded and its own snapshot restored;
	// seeded is what a seed carried, the only windows priced.
	own, seeded []PriorWindowSnapshot
	// engines is each decode variant's StepEngines as its last cycle read
	// it (stepEngines), by stepEnginesKey.
	engines map[string]int
}

// stepEnginesKey is the key StepShareEngines reads a variant's engines by.
func stepEnginesKey(namespace, modelID, variant string) string {
	return namespace + "|" + modelID + "|" + variant
}

// stepEngines is whatif.Decode.StepEngines for variant of role, run under
// params, on this cycle's rows: the engines its replica runs where the ITL
// line, and the readings eps is learned from, read its group engine by
// engine (domain.EngineRows); 1 where they read the group as one row
// (itlReadsGroups), whose sequences are the replica's already.
func (c *cycle) stepEngines(variant, role string, params *capacity.EngineParams) int {
	if c.a.itlReadsGroups(role, params) {
		return 1
	}
	return domain.ReplicaEngines(c.input.ReplicaMetrics, variant)
}

// noteStepEngines keeps variant's StepEngines for StepShareEngines.
func (a *SaturationAnalyzer) noteStepEngines(namespace, modelID, variant string, n int) {
	p := &a.stepPool
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.engines == nil {
		p.engines = map[string]int{}
	}
	p.engines[stepEnginesKey(namespace, modelID, variant)] = n
}

// StepShareEngines is the engines a decode variant's eps is read over
// (whatif.Decode.StepEngines), as its last cycle read them: 1 for a
// variant not yet read, or not a decode. The SLO analyzer and the planner
// read it beside StepShare.
func (a *SaturationAnalyzer) StepShareEngines(namespace, modelID, variant, role string) int {
	if domain.CanonicalRole(role) != domain.RoleDecode {
		return 1
	}
	p := &a.stepPool
	p.mu.Lock()
	defer p.mu.Unlock()
	return max(p.engines[stepEnginesKey(namespace, modelID, variant)], 1)
}

// stepShareLine is variant's line priced at the single-sequence share eps:
// fitted again at eps where it is a full fit of this cycle
// (itl.StepMoments.LineAt), so its intercept is the batched one the price
// cuts at one sequence; the line as it stands otherwise, and at eps 0.
func (c *cycle) stepShareLine(variant string, eps float64) itl.Model {
	return c.itlStepMoments[variant].LineAt(c.itlModels[variant], eps)
}

// sequenceReadingOf is rm's reading on the sequence axis, as the planner's
// line by sequences reads it (learnreplay noteSequences): the running
// sequences the ITL line's admission reads (itl.Admission.RowSequences), and
// the ITL per accepted token. ok is false for a row with no finite ITL, or a
// draft count no step makes.
//
// The rows are the ITL line's (itlRows): under SwitchITLPerToken, or on an
// engine whose ITL is per token already, a speculating row's ITL is per
// accepted token already (adm.PerTokenRows), and neither its sequences nor
// its ITL is divided by the tokens a step emits again. A row read per step
// is divided once, as the planner reads it.
func sequenceReadingOf(rm domain.ReplicaMetrics, adm itl.Admission, at time.Time) (itl.SequenceReading, bool) {
	if rm.ITLState() != domain.ITLFinite || !(rm.AvgITL > 0) || math.IsInf(rm.AvgITL, 0) {
		return itl.SequenceReading{}, false
	}
	accepted, spec := rm.AcceptedPerStep(0)
	if adm.PerTokenRows {
		spec = false
	}
	if spec && domain.AcceptedOverMax(accepted, adm.Drafts) {
		return itl.SequenceReading{}, false
	}
	n := adm.RowSequences(rm)
	if !(n > 0) || math.IsInf(n, 0) {
		return itl.SequenceReading{}, false
	}
	t := rm.AvgITL
	if spec {
		t /= 1 + accepted
	}
	return itl.SequenceReading{Sequences: n, Fill: min(max(rm.KvCacheUsage, 0), 1), ITLSec: t, At: at}, true
}

// noteStepShareWindow keeps variant's rows of this cycle on key's sequence
// axis and, once a window (itl.DefaultObservationMaxAge), records the window
// on hw: its eps where its readings identify one, and line's slope over
// intercept where fresh says line is a full fit of this cycle. Nothing is
// recorded where neither holds. adm is the admission the ITL line read rows
// by (its drafts and PerTokenRows), so the window counts a row's sequences
// as the line does.
func (a *SaturationAnalyzer) noteStepShareWindow(key string, hw whatif.HardwareKey, rows []domain.ReplicaMetrics,
	variant string, adm itl.Admission, line itl.Model, fresh bool, now time.Time) {
	p := &a.stepPool
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.readings == nil {
		p.readings, p.lastWindow = map[string]*itl.SequenceReadings{}, map[string]time.Time{}
	}
	s := p.readings[key]
	if s == nil {
		s = &itl.SequenceReadings{}
		p.readings[key] = s
	}
	for _, rm := range rows {
		if rm.VariantName != variant {
			continue
		}
		if r, ok := sequenceReadingOf(rm, adm, now); ok {
			s.Note(r)
		}
	}
	s.Prune(now, itl.DefaultObservationMaxAge)
	if last, ok := p.lastWindow[key]; ok && now.Sub(last) < itl.DefaultObservationMaxAge {
		return
	}
	w := whatif.PriorWindow{Key: hw}
	w.StepShare, w.StepShareIdentified = s.SingleStepShare()
	if fresh && itl.ValidModel(line.A, line.B) && line.B > 0 {
		w.Ratio = line.A / line.B
	}
	if !w.StepShareIdentified && !(w.Ratio > 0) {
		return
	}
	if p.run.IsZero() {
		p.run = now
	}
	w.Run = runName(p.run)
	p.lastWindow[key] = now
	p.own = boundWindows(append(p.own, priorWindowSnapshot(w, p.run, now)))
}

// boundWindows keeps the newest maxPriorWindows of ws, in order.
func boundWindows(ws []PriorWindowSnapshot) []PriorWindowSnapshot {
	if len(ws) <= maxPriorWindows {
		return ws
	}
	return slices.Clone(ws[len(ws)-maxPriorWindows:])
}

// agedWindows is ws without a window recorded more than horizon before
// now, or one whose clock is past now (notFuture).
func agedWindows(ws []PriorWindowSnapshot, now time.Time, horizon time.Duration) []PriorWindowSnapshot {
	var out []PriorWindowSnapshot
	for _, w := range ws {
		at, ok := notFuture(w.At, now)
		if !ok || at.IsZero() || now.Sub(at) > horizon {
			continue
		}
		w.At = at
		out = append(out, w)
	}
	return out
}

// usableWindow says a restored window carries a figure the pool can read.
func usableWindow(w PriorWindowSnapshot) bool {
	if w.RunStart.IsZero() || w.Accelerator == "" || w.Model == "" {
		return false
	}
	if w.StepShareIdentified && !whatif.Finite(w.StepShare) {
		return false
	}
	return w.StepShareIdentified || (w.Ratio > 0 && whatif.Finite(w.Ratio))
}

// exportPriorWindows is the analyzer's own windows still within horizon.
func (a *SaturationAnalyzer) exportPriorWindows(now time.Time, horizon time.Duration) []PriorWindowSnapshot {
	p := &a.stepPool
	p.mu.Lock()
	defer p.mu.Unlock()
	p.own = agedWindows(p.own, now, horizon)
	return slices.Clone(p.own)
}

// restorePriorWindows installs ws: a seed's as the windows priced, the
// analyzer's own snapshot's as its own. It returns how many it installed.
func (a *SaturationAnalyzer) restorePriorWindows(ws []PriorWindowSnapshot, seed bool, now time.Time, horizon time.Duration) int {
	var in []PriorWindowSnapshot
	for _, w := range agedWindows(ws, now, horizon) {
		if usableWindow(w) {
			in = append(in, w)
		}
	}
	p := &a.stepPool
	p.mu.Lock()
	defer p.mu.Unlock()
	if seed {
		p.seeded = boundWindows(append(p.seeded, in...))
	} else {
		p.own = boundWindows(append(in, p.own...))
	}
	return len(in)
}

// HardwareKey is variant's whatif.HardwareKey, read from its capacity
// record; ok is false with no record or no accelerator.
func (a *SaturationAnalyzer) HardwareKey(namespace, modelID, variant string) (whatif.HardwareKey, bool) {
	rec := a.capacityStore.Get(namespace, modelID, variant)
	if rec == nil || rec.AcceleratorName == "" {
		return whatif.HardwareKey{}, false
	}
	return whatif.HardwareKey{Accelerator: rec.AcceleratorName, GPUs: rec.GpuCount, Model: modelID}, true
}

// SeededWindows is the windows priced, those a seed carried, and the run
// they are priced for: the planner pools them as the controller does.
func (a *SaturationAnalyzer) SeededWindows() ([]whatif.PriorWindow, string) {
	p := &a.stepPool
	p.mu.Lock()
	defer p.mu.Unlock()
	ws := make([]whatif.PriorWindow, 0, len(p.seeded))
	for _, w := range p.seeded {
		ws = append(ws, w.window())
	}
	return ws, runName(p.run)
}

// StepShare is the eps a decode variant of role is priced at
// (whatif.Decode.SingleStepShare): the median over the windows a seed
// carried on its hardware (whatif.PooledStepShare), 0 with fewer than two,
// with no seed, or for a variant that is not decode. The controller's
// analyzers and the capacity planner read it alike.
func (a *SaturationAnalyzer) StepShare(namespace, modelID, variant, role string) float64 {
	if domain.CanonicalRole(role) != domain.RoleDecode {
		return 0
	}
	key, ok := a.HardwareKey(namespace, modelID, variant)
	if !ok {
		return 0
	}
	ws, run := a.SeededWindows()
	eps, _ := whatif.PooledStepShare(ws, key, run)
	return eps
}

// PooledClassPrior is the class prior p a decode variant is priced on, its
// Ratio pooled over the windows a seed carried (whatif.PooledDecodePrior):
// within the variant's hardware, else over all hardware, else p's own.
func (a *SaturationAnalyzer) PooledClassPrior(p whatif.DecodePrior, namespace, modelID, variant string) whatif.DecodePrior {
	key, ok := a.HardwareKey(namespace, modelID, variant)
	if !ok {
		return p
	}
	ws, run := a.SeededWindows()
	pooled, _ := whatif.PooledDecodePrior(p, ws, key, run)
	return pooled
}
