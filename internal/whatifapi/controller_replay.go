package whatifapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The replayed controller (replay mode): the controller's decision chain run
// over the recording the server plays back, a cycle at a time as the
// cursor advances, once per switch set and SLO a day plan asks for, and
// kept. A day plan of that recording asked for a switch set carries what
// the controller replayed at the plan's SLO ordered beside what the
// recording carried (DayBucket.ControllerReplayed): a plan at another SLO
// is the controller whose SLO analyzer was set to it, replayed again. It
// runs with no limiter, no quota and no node inventory, and the label says
// so.

// Controller switch sets a replay runs with.
const (
	// ControllerAsShipped is the controller's constructor defaults.
	ControllerAsShipped = "shipped"
	// ControllerPlannerRecipe is the planner's switches
	// (learnreplay.PlannerSwitches) set on the controller.
	ControllerPlannerRecipe = "planner"
)

// ControllerSwitchSets is every switch set a replay runs with.
var ControllerSwitchSets = []string{ControllerAsShipped, ControllerPlannerRecipe}

// LabelControllerReplayed labels the replayed controller's figures.
const LabelControllerReplayed = "controller (replayed, no quota/inventory)"

// controllerReplaysKept is the most replays the server keeps, each switch
// set at each SLO a day plan asked for one: the least recently asked goes
// first. A day of 15 s cycles is about a megabyte of them.
const controllerReplaysKept = 8

// controllerSetLabel is a switch set in words.
func controllerSetLabel(set string) string {
	if set == ControllerPlannerRecipe {
		return "controller with the planner's recipe"
	}
	return "controller as shipped"
}

// ControllerSLO is the SLO the controller is replayed at: a day plan's
// targets, as far as a controller's policy can state them (a TTFT target
// at a whole percentile from p50 to p99, a TPOT target as a mean;
// config.SLOPolicy.Validate). Each target it sets is put in place of the
// recording policy's own, as someone setting the SLO analyzer's targets
// would; one it leaves unset keeps the policy's, where it sets one.
type ControllerSLO struct {
	TTFT *PolicyObjective `json:"ttft,omitempty"`
	TPOT *PolicyObjective `json:"tpot,omitempty"`
	// Unstated is each target of the plan a controller's policy cannot
	// state ("TPOT p90"): the replay leaves it out.
	Unstated []string `json:"unstated,omitempty"`
}

// controllerSLOOf is the plan's targets ttft and tpot as the controller is
// replayed at them.
func controllerSLOOf(ttft, tpot *ResolvedObjective) ControllerSLO {
	var s ControllerSLO
	if tpot != nil && tpot.Target > 0 {
		if tpot.Statistic == statisticMean {
			s.TPOT = &PolicyObjective{Statistic: tpot.Statistic, Seconds: tpot.Target}
		} else {
			s.Unstated = append(s.Unstated, "TPOT "+tpot.Statistic)
		}
	}
	if ttft != nil && ttft.Target > 0 {
		p, err := strconv.Atoi(strings.TrimPrefix(ttft.Statistic, "p"))
		if ttft.Statistic == statisticMean || (err == nil && strings.HasPrefix(ttft.Statistic, "p") && p >= 50 && p <= 99) {
			s.TTFT = &PolicyObjective{Statistic: ttft.Statistic, Seconds: ttft.Target}
		} else {
			s.Unstated = append(s.Unstated, "TTFT "+ttft.Statistic)
		}
	}
	return s
}

// key names the SLO a replay runs at: two plans whose targets the
// controller states alike share one replay.
func (s ControllerSLO) key() string {
	of := func(o *PolicyObjective) string {
		if o == nil {
			return "-"
		}
		return o.Statistic + ":" + strconv.FormatFloat(o.Seconds, 'g', -1, 64)
	}
	return of(s.TTFT) + "|" + of(s.TPOT)
}

// ReplayedCycle is what the replayed controller ordered at one cycle of the
// recording: X and Y by role in Controller (SuggestedRead and ProvidedRead
// set where the optimizer decided the model), and whether the cycle is a
// cold start's warm-up.
type ReplayedCycle struct {
	Cycle      int
	At         time.Time
	Controller SeriesController
	WarmUp     bool
	// Unbounded says a variant of the model had no ScaledObject floor or
	// ceiling in the recording at the cycle (no HPA a capture saw), so the
	// controller was replayed with none there.
	Unbounded bool
	// Failed says why the controller decided nothing at the cycle, where
	// its analysis of the model failed. As the controller does, the replay
	// goes on at the next cycle.
	Failed string
}

// ControllerStepper replays the controller over one recording, a cycle at a
// time, in order.
type ControllerStepper interface {
	// Next is the next cycle replayed; false past the last.
	Next(ctx context.Context) (ReplayedCycle, bool, error)
	Close() error
}

// ControllerReplayer is a Resolver that replays the controller over the
// recording an inputs request names, with a switch set
// (ControllerSwitchSets), at an SLO.
type ControllerReplayer interface {
	ReplayController(ctx context.Context, req InputsRequest, set string, slo ControllerSLO) (ControllerStepper, error)
}

// controllerReplay is one switch set's replay at one SLO: its stepper, the
// cycles replayed, and how it ended. Only the playback's work goroutine
// steps it; cycles, done and failed are read under the playback's lock.
type controllerReplay struct {
	set     string
	slo     ControllerSLO
	stepper ControllerStepper
	cycles  []ReplayedCycle
	done    bool
	failed  string
	// failedCycles counts the cycles whose analysis failed (ReplayedCycle.Failed).
	failedCycles int
}

// controllerKey is the playback's key of set's replay at slo.
func controllerKey(set string, slo ControllerSLO) string { return set + "#" + slo.key() }

// controllerChunk is the most cycles one piece of the playback's work
// replays: the cursor's snapshot fits interleave with it.
const controllerChunk = 64

// stepController replays, for the most recently asked replay behind the
// cursor, up to controllerChunk cycles toward it. It reports whether it
// did any. It first lets go of the replays the playback no longer keeps.
func (p *playback) stepController(ctx context.Context) bool {
	if p.replayer == nil {
		return false
	}
	p.mu.Lock()
	gone := p.ctlGone
	p.ctlGone = nil
	if p.status != PlaybackReady {
		p.mu.Unlock()
		closeReplays(gone)
		return false
	}
	target := p.controllerTarget()
	var cr *controllerReplay
	for _, c := range p.ctl.values() {
		if !c.done && len(c.cycles) < target {
			cr = c
			break
		}
	}
	have := 0
	if cr != nil {
		have = len(cr.cycles)
	}
	p.mu.Unlock()
	closeReplays(gone)
	if cr == nil {
		return false
	}
	if cr.stepper == nil {
		st, err := p.replayer.ReplayController(ctx, p.request(0), cr.set, cr.slo)
		if err != nil {
			p.endController(cr, err)
			return true
		}
		cr.stepper = st
	}
	var got []ReplayedCycle
	for n := have; n < target && len(got) < controllerChunk; n++ {
		c, ok, err := cr.stepper.Next(ctx)
		if err != nil || !ok {
			p.appendController(cr, got)
			p.endController(cr, err)
			return true
		}
		got = append(got, c)
	}
	p.appendController(cr, got)
	return true
}

// controllerTarget is how many cycles a replay must hold to reach the
// cursor: one past the last at the last, to see the replay end. The caller
// holds the lock.
func (p *playback) controllerTarget() int {
	target := cycleAt(p.times, p.cur.at(p.now()))
	if target == len(p.times) {
		target++
	}
	return target
}

// closeReplays closes the stepper of each replay in rs.
func closeReplays(rs []*controllerReplay) {
	for _, c := range rs {
		if c.stepper != nil {
			_ = c.stepper.Close()
			c.stepper = nil
		}
	}
}

// replayLabel is a replay in words, for the log.
func replayLabel(cr *controllerReplay) string {
	return controllerSetLabel(cr.set) + " at " + controllerSLOWords(cr.slo)
}

// controllerSLOWords is slo in words: "TTFT p90 1s, TPOT mean 0.05s".
func controllerSLOWords(slo ControllerSLO) string {
	var parts []string
	for _, t := range []struct {
		name string
		o    *PolicyObjective
	}{{"TTFT", slo.TTFT}, {"TPOT", slo.TPOT}} {
		if t.o != nil {
			parts = append(parts, fmt.Sprintf("%s %s %gs", t.name, t.o.Statistic, t.o.Seconds))
		}
	}
	if len(parts) == 0 {
		return "the recording's own SLO"
	}
	return strings.Join(parts, ", ")
}

// appendController keeps cycles replayed.
func (p *playback) appendController(cr *controllerReplay, got []ReplayedCycle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range got {
		if c.Failed == "" {
			continue
		}
		if cr.failedCycles == 0 {
			p.logf("--replay: the %s replay decided nothing at cycle %d, and goes on: %s (later such cycles are counted, not logged)",
				replayLabel(cr), c.Cycle, c.Failed)
		}
		cr.failedCycles++
	}
	cr.cycles = append(cr.cycles, got...)
}

// endController ends a replay: at its last cycle (err nil) or failed.
func (p *playback) endController(cr *controllerReplay, err error) {
	closeReplays([]*controllerReplay{cr})
	p.mu.Lock()
	defer p.mu.Unlock()
	cr.done = true
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		cr.failed = err.Error()
		p.logf("--replay: the %s replay stopped at cycle %d: %v", replayLabel(cr), len(cr.cycles), err)
	}
}

// closeController closes every replay's stepper, those kept and those let
// go of.
func (p *playback) closeController() {
	p.mu.Lock()
	rs := append(p.ctl.values(), p.ctlGone...)
	p.ctlGone = nil
	p.mu.Unlock()
	closeReplays(rs)
}

// DayControllerReplay is what a day plan asked for a switch set says of the
// replayed controller: which, at which SLO, how far it has replayed, and
// why not further.
type DayControllerReplay struct {
	// Label is LabelControllerReplayed, and Set the switch set with its
	// words (SetLabel).
	Label    string `json:"label"`
	Set      string `json:"set"`
	SetLabel string `json:"setLabel"`
	// SLO is the SLO the controller is replayed at: the plan's, as a
	// controller's policy states it (ControllerSLO); absent where no
	// replay runs.
	SLO *ControllerSLO `json:"slo,omitempty"`
	// SLOSource is the request's ControllerReplaySLOSource: where the page
	// took the SLO from. Empty where the request said nothing.
	SLOSource string `json:"sloSource,omitempty"`
	// Status is "replaying" (it follows the cursor), "done", "failed"
	// (Detail says why) or "unavailable" (Detail says why: no replay of
	// this source). Where cycles replayed ran with no ScaledObject floor or
	// ceiling (ReplayedCycle.Unbounded), Detail says so too, at any status
	// but unavailable.
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	// CaughtUp says the replay has reached the cursor: while it is
	// replaying and false, the cycles between Through and the cursor are
	// still to come (a replay at an SLO just asked for starts at the
	// recording's first cycle).
	CaughtUp bool `json:"caughtUp"`
	// Cycles is the cycles replayed, Through the last one's time,
	// WarmUpCycles how many of them are a cold start's warm-up, and
	// WarmUpThrough the last warm-up cycle's time: a window that starts
	// after it holds none of the warm-up, and the panel says where it was.
	Cycles        int        `json:"cycles"`
	Through       *time.Time `json:"through,omitempty"`
	WarmUpCycles  int        `json:"warmUpCycles"`
	WarmUpThrough *time.Time `json:"warmUpThrough,omitempty"`
	// Policy is the scaling policy a live source's replay runs at
	// (Config.ControllerPolicy); absent for a recording, which carries
	// its own.
	Policy *ControllerPolicy `json:"policy,omitempty"`
}

// ControllerPolicy is the scaling policy the replayed controller runs at:
// the band saturation sizes both roles against (there are no per-role
// thresholds), where it came from, and whether the slo analyzer the
// panel's SLO enables is listed disabled, which keeps it off.
type ControllerPolicy struct {
	// ScaleUpThreshold and ScaleDownBoundary are the saturation
	// analyzer's band (config.ScalingPolicy.AnalyzerThresholds).
	ScaleUpThreshold  float64 `json:"scaleUpThreshold"`
	ScaleDownBoundary float64 `json:"scaleDownBoundary"`
	// Source is "file" (serve --policy) or "defaults" (none given: the
	// deployed policy is not read).
	Source string `json:"source"`
	// SLODisabled says the policy lists the slo analyzer disabled: the
	// SLO the replay runs at enables it only where it is not.
	SLODisabled bool `json:"sloDisabled,omitempty"`
	// Words is the policy in a sentence for the page.
	Words string `json:"words"`
}

// ControllerPolicy sources.
const (
	ControllerPolicyFile     = "file"
	ControllerPolicyDefaults = "defaults"
)

// Replayed controller statuses.
const (
	ControllerReplaying   = "replaying"
	ControllerDone        = "done"
	ControllerFailed      = "failed"
	ControllerUnavailable = "unavailable"
)

// ControllerSLOSources is where a page's SLO can come from: the measured
// window, the policy, the server's flags, the page's default (also while
// the source loads), or edited on the page.
var ControllerSLOSources = []string{"measured", "policy", "server", "page", "loading", "edited"}

// checkControllerSLOSource refuses an SLO source not in ControllerSLOSources.
func checkControllerSLOSource(source string) error {
	if source == "" || slices.Contains(ControllerSLOSources, source) {
		return nil
	}
	return InputErrorf("controllerReplaySLOSource %q, want one of %v", source, ControllerSLOSources)
}

// checkControllerSet refuses a switch set no replay runs.
func checkControllerSet(set string) error {
	if set == "" || slices.Contains(ControllerSwitchSets, set) {
		return nil
	}
	return InputErrorf("controllerReplay %q, want one of %v", set, ControllerSwitchSets)
}

// controllerCycles is the cycles set's replay at slo has replayed of the
// recording the inputs entry e read, up to the cursor, and its state. It
// asks for that replay: one not kept starts from the recording's first
// cycle, and the most recently asked is stepped first. The state is
// unavailable where the server plays no such replay.
func (p *playback) controllerCycles(e *inputsEntry, set string, slo ControllerSLO) ([]ReplayedCycle, DayControllerReplay) {
	st := DayControllerReplay{Label: LabelControllerReplayed, Set: set, SetLabel: controllerSetLabel(set), Status: ControllerUnavailable}
	switch {
	case p == nil:
		st.Detail = "the server replays the controller only in replay mode (--replay)"
		return nil, st
	case p.replayer == nil:
		st.Detail = "this server's sources cannot replay the controller"
		return nil, st
	case e.doc.Source.Kind != SourceRecording || e.doc.Source.Name != p.cfg.Source:
		st.Detail = fmt.Sprintf("the controller is replayed over %s, the recording played back, not this source", p.cfg.Source)
		return nil, st
	}
	st.SLO = &slo
	p.mu.Lock()
	defer p.mu.Unlock()
	cr := p.ctl.add(controllerKey(set, slo), &controllerReplay{set: set, slo: slo})
	st.Status = ControllerReplaying
	cycles := cr.cycles
	if len(p.times) > 0 {
		// A seek back keeps what the replay reached, but the cursor is
		// where the day ends: what it says it has replayed stops there.
		cycles = cycles[:min(len(cycles), cycleAt(p.times, p.cur.at(p.now())))]
		st.CaughtUp = cr.done || len(cr.cycles) >= p.controllerTarget()
	}
	cycles = slices.Clone(cycles)
	switch {
	case cr.failed != "":
		st.Status, st.Detail = ControllerFailed, cr.failed
	case cr.done:
		st.Status = ControllerDone
	}
	st.Cycles = len(cycles)
	unbounded := 0
	for _, c := range cycles {
		if c.WarmUp {
			st.WarmUpCycles++
			at := c.At
			st.WarmUpThrough = &at
		}
		if c.Unbounded {
			unbounded++
		}
	}
	if unbounded > 0 {
		note := fmt.Sprintf("it ran with no ScaledObject floor or ceiling at %d of the %d cycles replayed, "+
			"where the recording carries none (no HPA in the capture)", unbounded, len(cycles))
		if st.Detail != "" {
			note = st.Detail + "; " + note
		}
		st.Detail = note
	}
	if n := len(cycles); n > 0 {
		at := cycles[n-1].At
		st.Through = &at
	}
	return cycles, st
}

// withReplayedController is body, a day plan of e, with what set's
// controller, replayed at the plan's SLO (controllerSLOOf) over the
// recording played back or, on a live source, over its window
// (liveControllerCycles), ordered on each
// bucket it has reached (DayBucket.ControllerReplayed) and its state
// (DayPlanResponse.ControllerReplay), which echoes sloSource, where the
// page took the SLO from. A plan asked for no set is body unchanged.
func (s *Server) withReplayedController(ctx context.Context, body []byte, e *inputsEntry, set, sloSource string) ([]byte, error) {
	if set == "" {
		return body, nil
	}
	var out DayPlanResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	slo := controllerSLOOf(out.TTFT, out.TPOT)
	var cycles []ReplayedCycle
	var st DayControllerReplay
	if e.doc.Source.Kind == SourcePrometheus {
		cycles, st = s.liveControllerCycles(ctx, e, set, slo)
	} else {
		cycles, st = s.playback.controllerCycles(e, set, slo)
	}
	st.SLOSource = sloSource
	out.ControllerReplay = &st
	step := time.Duration(out.Step * float64(time.Second))
	if n := len(out.Buckets); n > 0 {
		out.ControllerCycles = controllerCyclesOf(cycles, e.series, out.Buckets[0].Start, out.Buckets[n-1].Start.Add(step))
	}
	for i := range out.Buckets {
		b := &out.Buckets[i]
		var samples []SeriesSample
		warm := false
		for _, c := range cycles {
			if c.At.Before(b.Start) || !c.At.Before(b.Start.Add(step)) {
				continue
			}
			sc := c.Controller
			samples = append(samples, SeriesSample{At: c.At, Controller: &sc})
			warm = warm || c.WarmUp
		}
		b.ControllerReplayed = controllerOf(samples)
		b.ControllerReplayedWarmUp = warm && b.ControllerReplayed != nil
	}
	return marshal(out)
}
