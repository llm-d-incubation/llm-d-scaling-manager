package slo

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The v2 learners' window as evidence (docs/proposals/
// shared-evidence-per-consumer-estimates.md, a row of section 1). Kept as
// cycles, a window of a large P/D model holds about 13 MiB
// (model_cost_test.go), and a restart loses it: the TTFT learner fits on
// whatif.MinSpreadFitWindow at least, so for about 12 hours after a restart
// the model has no v2 TTFT. With SwitchV2WindowEvidence the window keeps
// each step, once a later one has begun, as the one whatif.FitStep the fits
// read of it, and only its last steps' cycles; the engine keeps it in one
// ConfigMap per model (steadystate's model window store, with
// LEARNED_STATE_SNAPSHOT on) from ExportModelWindows, and a restart restores
// it (RestoreModelWindows), so the first refit after a restart fits the
// window the controller had.
//
// What is kept is readings, not estimates: the fits are refitted from it,
// never restored. A cycle is kept, and a step cut, as its evidence restores
// it (whatif.KeptFitCycle and KeptFitStep: the fields the fits read, times
// in UTC), so the window a restart restores is the window the controller
// held, bit for bit, and refits to the same fit.
//
// It is not the window of cycles, bit for bit: a step is cut from its cycles
// once, so the oldest step leaves the window whole, at the time its last
// cycle would have, where the cycles leave one by one; the window's pooled
// histograms are summed by step, in another order; and the default model's
// R_q is read on one router reading a step, the anchors' (whose windows
// tile the window). Within a window, the v2 fits are the cycles' to the
// last bits (TestModelWindowEvidence_FitsAsTheCyclesFit, and the restart
// sweep on two recordings). Each reading is kept whole: rounded to a
// float32 it moved an ill-conditioned TTFT slope by 7 %.

// SwitchV2WindowEvidence is the replay switch for the v2 learners' window
// kept as steps and across a restart. Off, as before, the window is its
// cycles and a restart empties it. Off from the constructor; it has no
// planner side (the planner fits a recording's whole window, which no
// restart cuts), so learnreplay.PlannerSwitches does not list it.
const SwitchV2WindowEvidence = "slo-v2-window-evidence"

// modelMaxSteps bounds a window's steps: ModelWindow of ModelStep steps,
// and the steps it begins and ends in.
const modelMaxSteps = int(ModelWindow/ModelStep) + 2

// keepModelCycle files the admitted cycle c into the window: as it is,
// or, with SwitchV2WindowEvidence, as kept (whatif.KeptFitCycle), cutting each step before c's
// into its FitStep and dropping the cycles no step left open reads.
func (a *Analyzer) keepModelCycle(w *modelWindow, c whatif.FitCycle) {
	if !a.v2WindowEvidence {
		w.cycles = append(w.cycles, c)
		return
	}
	c = whatif.KeptFitCycle(c)
	open := c.At.UTC().Truncate(ModelStep)
	if n := len(w.cycles); n > 0 && w.cycles[n-1].At.UTC().Truncate(ModelStep).Before(open) {
		for _, s := range whatif.FitStepsOf(w.cycles, ModelStep) {
			if !s.Start.Before(open) {
				continue
			}
			if m := len(w.steps); m > 0 && !s.Start.After(w.steps[m-1].Start) {
				// Cut already: the window holds only its last cycles.
				continue
			}
			w.steps = append(w.steps, whatif.KeptFitStep(s))
		}
	}
	// A step's anchor reads the cycles of its router window before it
	// (whatif.FitStepsOf), which may begin in the step before; the step
	// open now ends at c or later.
	from := c.At.Add(-time.Duration(max(whatif.RouterWindowOf(c.Router), ModelStep.Seconds()) * float64(time.Second)))
	keep := 0
	for keep < len(w.cycles) && !w.cycles[keep].At.After(from) && w.cycles[keep].At.UTC().Truncate(ModelStep).Before(open) {
		keep++
	}
	w.cycles = append(slices.Delete(w.cycles, 0, keep), c)
}

// openSteps is the steps of cycles not yet cut into steps: those after the
// last of steps.
func openSteps(cycles []whatif.FitCycle, steps []whatif.FitStep) []whatif.FitStep {
	all := whatif.FitStepsOf(cycles, ModelStep)
	if len(steps) == 0 {
		return all
	}
	last := steps[len(steps)-1].Start
	return slices.DeleteFunc(all, func(s whatif.FitStep) bool { return !s.Start.After(last) })
}

// cyclesAfter is the cycles of a step after the step starting at start.
func cyclesAfter(cycles []whatif.FitCycle, start time.Time) []whatif.FitCycle {
	i := 0
	for i < len(cycles) && !cycles[i].At.UTC().Truncate(ModelStep).After(start) {
		i++
	}
	return cycles[i:]
}

// ModelWindowSnapshot is one model's v2 window as its ConfigMap stores it:
// the variant pair and engine arguments it reads, as a change of either
// starts it again; when it was last observed; and its evidence
// (whatif.EncodeFitWindow). Through is its last step's start and Steps its
// steps: the window changes for the store's digest when a step is cut.
type ModelWindowSnapshot struct {
	Prefill     string    `json:"prefill,omitempty"`
	Decode      string    `json:"decode,omitempty"`
	PrefillArgs string    `json:"prefillArgs,omitempty"`
	DecodeArgs  string    `json:"decodeArgs,omitempty"`
	Seen        time.Time `json:"seen"`
	Through     time.Time `json:"through,omitzero"`
	Steps       int       `json:"steps"`
	Evidence    string    `json:"evidence"`
}

// KeepsModelWindows says whether the v2 windows are kept as steps and
// across a restart (SwitchV2WindowEvidence). Off, the engine's model window
// store makes no API call at all.
func (a *Analyzer) KeepsModelWindows() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v2WindowEvidence
}

// ExportModelWindows is every model's v2 window, keyed namespace|model, as
// its ConfigMap stores it; nil with SwitchV2WindowEvidence off (the window
// is the controller's alone, and a restart empties it). A window that holds
// nothing is left out.
//
// Only the windows due says are due carry their Evidence: due is handed
// each window without it, under the analyzer's lock, and must not call the
// analyzer. A nil due encodes every window. The windows due are copied under
// the lock and encoded after it is released, so a refit does not wait on the
// encoding. A window that does not encode is in the map without its
// Evidence, and its error in the second map: it is still kept, so the store
// keeps its stored copy.
func (a *Analyzer) ExportModelWindows(due func(key string, s ModelWindowSnapshot) bool) (map[string]ModelWindowSnapshot, map[string]error) {
	type held struct {
		key    string
		s      ModelWindowSnapshot
		steps  []whatif.FitStep
		cycles []whatif.FitCycle
	}
	var todo []held
	a.mu.Lock()
	if !a.v2WindowEvidence {
		a.mu.Unlock()
		return nil, nil
	}
	var out map[string]ModelWindowSnapshot
	for _, key := range slices.Sorted(maps.Keys(a.models)) {
		w := a.models[key]
		if len(w.steps) == 0 && len(w.cycles) == 0 {
			continue
		}
		s := ModelWindowSnapshot{Prefill: w.prefill, Decode: w.decode, PrefillArgs: w.prefillArgs, DecodeArgs: w.decodeArgs,
			Seen: w.seen, Steps: len(w.steps)}
		if n := len(w.steps); n > 0 {
			s.Through = w.steps[n-1].Start
		}
		if out == nil {
			out = map[string]ModelWindowSnapshot{}
		}
		out[key] = s
		if due == nil || due(key, s) {
			// Cloned: the window's slices shift in place as it trims.
			todo = append(todo, held{key: key, s: s, steps: slices.Clone(w.steps), cycles: slices.Clone(w.cycles)})
		}
	}
	a.mu.Unlock()
	var errs map[string]error
	for _, h := range todo {
		ev, err := whatif.EncodeFitWindow(h.steps, h.cycles)
		if err != nil {
			if errs == nil {
				errs = map[string]error{}
			}
			errs[h.key] = err
			continue
		}
		h.s.Evidence = ev
		out[h.key] = h.s
	}
	return out, errs
}

// ModelWindowsRestore is what RestoreModelWindows made of the stored
// windows: those restored, and those left out because they did not decode,
// had aged past ModelWindow or the state timeout, the model holds a window
// already, or ModelMaxWindows is reached. Reasons says, for each window left
// out, why, keyed as the windows are.
type ModelWindowsRestore struct {
	Restored, Unreadable, Aged, Present, OverLimit int
	Reasons                                        map[string]string
}

// Why a stored window is not restored (ModelWindowsRestore.Reasons).
const (
	ModelWindowPresent    = "the model holds a window already"
	ModelWindowAged       = "last used longer ago than the window or the state timeout"
	ModelWindowOverLimit  = "the most windows kept at once is reached"
	ModelWindowUnreadable = "the evidence does not decode"
	ModelWindowEmptied    = "nothing of the window is younger than ModelWindow"
)

// RestoreModelWindows restores stored v2 windows, the most recently
// observed first, before the controller's first cycle observes them. With
// SwitchV2WindowEvidence off it restores nothing: the windows were kept by a
// controller with it on, as steps this controller's fits do not read. A
// window ages on its last use (Seen), as the learned state does: one not
// observed for longer than ModelWindow or the state timeout is left out.
// Each window's steps and cycles from before now less ModelWindow are
// dropped. No fit is restored: the first observation refits the window, as
// the fits are readings' estimates.
func (a *Analyzer) RestoreModelWindows(snap map[string]ModelWindowSnapshot) ModelWindowsRestore {
	a.mu.Lock()
	defer a.mu.Unlock()
	var r ModelWindowsRestore
	if !a.v2WindowEvidence || len(snap) == 0 {
		return r
	}
	left := func(key, why string, n *int) {
		*n++
		if r.Reasons == nil {
			r.Reasons = map[string]string{}
		}
		r.Reasons[key] = why
	}
	now := a.now()
	keys := slices.SortedFunc(maps.Keys(snap), func(x, y string) int {
		if c := snap[y].Seen.Compare(snap[x].Seen); c != 0 {
			return c
		}
		return cmp.Compare(x, y)
	})
	for _, key := range keys {
		s := snap[key]
		switch {
		case a.models[key] != nil:
			left(key, ModelWindowPresent, &r.Present)
			continue
		case now.Sub(s.Seen) > a.stateTimeout || now.Sub(s.Seen) > ModelWindow:
			left(key, ModelWindowAged, &r.Aged)
			continue
		case len(a.models) >= a.modelMaxWindows:
			left(key, ModelWindowOverLimit, &r.OverLimit)
			continue
		}
		steps, cycles, err := whatif.DecodeFitWindow(s.Evidence)
		if err != nil {
			left(key, ModelWindowUnreadable, &r.Unreadable)
			continue
		}
		w := &modelWindow{prefill: s.Prefill, decode: s.Decode, prefillArgs: s.PrefillArgs, decodeArgs: s.DecodeArgs,
			steps: steps, cycles: cycles, seen: s.Seen}
		w.trim(now)
		if len(w.steps) == 0 && len(w.cycles) == 0 {
			left(key, ModelWindowEmptied, &r.Aged)
			continue
		}
		a.models[key] = w
		r.Restored++
	}
	return r
}
