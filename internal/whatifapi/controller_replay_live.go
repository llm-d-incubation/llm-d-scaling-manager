package whatifapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// The replayed controller on a live source: a Prometheus window that
// carries none of the controller's own series (a cluster the controller
// does not run on). The controller's decision chain is run over the
// window the inputs read, once per inputs, switch set and SLO a day plan
// asks for, in the background, and kept: a day plan asked again reads how
// far it has got, and only a new window (new inputs), a new switch set or
// a new SLO replays it again. It is the replay mode's replayed controller
// (controllerReplay), with no cursor: the window's end is where it stops.

// liveReplay is one replay over a live window: the cycles replayed so
// far, and how it ended. Its goroutine appends under mu; cancel stops it.
type liveReplay struct {
	set    string
	slo    ControllerSLO
	cancel context.CancelFunc

	mu     sync.Mutex
	cycles []ReplayedCycle
	done   bool
	failed string
}

// liveReplayKey is the key of set's replay at slo over the window of the
// inputs id.
func liveReplayKey(id, set string, slo ControllerSLO) string {
	return id + "#" + controllerKey(set, slo)
}

// liveReplayRequest is the inputs request of e's window: its model, its
// variants, its namespace and the window it read, so that the replay reads
// the same window, not a later "last hour".
func liveReplayRequest(e *inputsEntry) InputsRequest {
	src := &SourceRequest{Kind: SourcePrometheus, Namespace: e.doc.Namespace}
	if e.doc.Source.From != nil && e.doc.Source.To != nil {
		src.From, src.To = e.doc.Source.From.UTC().Format(time.RFC3339Nano), e.doc.Source.To.UTC().Format(time.RFC3339Nano)
	}
	req := InputsRequest{Model: e.doc.Model, Source: src, DecodeVariant: e.doc.Fleet.Decode.Variant}
	if e.doc.Fleet.Prefill != nil {
		req.PrefillVariant = e.doc.Fleet.Prefill.Variant
	}
	return req
}

// liveControllerCycles is the replay mode's controllerCycles for a live
// source: what set's replay at slo has
// replayed of e's window, and its state. A replay not kept is started in
// the background. The state is unavailable where the source carries the
// controller's own figures (never mixed with a replay) or the server's
// sources cannot replay the controller.
func (s *Server) liveControllerCycles(ctx context.Context, e *inputsEntry, set string, slo ControllerSLO) ([]ReplayedCycle, DayControllerReplay) {
	st := DayControllerReplay{Label: LabelControllerReplayed, Set: set, SetLabel: controllerSetLabel(set), Status: ControllerUnavailable}
	replayer, ok := s.resolver.(ControllerReplayer)
	switch {
	case controllerOf(e.series) != nil:
		st.Detail = "the source carries the controller's own figures"
		return nil, st
	case !ok:
		st.Detail = "this server's sources cannot replay the controller"
		return nil, st
	}
	st.SLO, st.Policy = &slo, s.controllerPolicy
	fresh := &liveReplay{set: set, slo: slo}
	lr := s.liveCtl.add(liveReplayKey(e.id, set, slo), fresh)
	if lr == fresh {
		// The request's values (its user, for the namespace check) go with
		// the replay, its cancel does not: the replay outlives the request
		// that started it, bounded by the plan budget.
		rctx, cancel := context.WithTimeoutCause(context.WithoutCancel(ctx), s.planBudget, errPlanBudget)
		lr.mu.Lock()
		lr.cancel = cancel
		lr.mu.Unlock()
		go s.runLiveReplay(rctx, replayer, liveReplayRequest(e), lr)
	}
	lr.mu.Lock()
	cycles := slices.Clone(lr.cycles)
	done, failed := lr.done, lr.failed
	lr.mu.Unlock()
	st.Status, st.CaughtUp = ControllerReplaying, done
	switch {
	case failed != "":
		st.Status, st.Detail = ControllerFailed, failed
	case done:
		st.Status = ControllerDone
	}
	st.Cycles = len(cycles)
	for _, c := range cycles {
		if c.WarmUp {
			st.WarmUpCycles++
			at := c.At
			st.WarmUpThrough = &at
		}
	}
	if n := len(cycles); n > 0 {
		at := cycles[n-1].At
		st.Through = &at
	}
	if failed != "" {
		// Nothing of a failed replay is drawn: the panel falls back to the
		// planner's figure and says why.
		return nil, st
	}
	return cycles, st
}

// runLiveReplay replays the controller over req's window into lr, a chunk
// of cycles at a time so that a day plan asked meanwhile reads how far it
// has got, and ends it: done, or failed with why. A replay that decided
// nothing over the window fails too, so that the panel says why it draws
// the planner's figure.
func (s *Server) runLiveReplay(ctx context.Context, replayer ControllerReplayer, req InputsRequest, lr *liveReplay) {
	defer lr.cancel()
	end := func(err error) {
		lr.mu.Lock()
		defer lr.mu.Unlock()
		lr.done = true
		if err != nil {
			if context.Cause(ctx) == errPlanBudget {
				err = fmt.Errorf("it ran past the plan budget of %s", s.planBudget)
			}
			lr.failed = err.Error()
			return
		}
		lr.failed = liveReplayVerdict(lr.cycles)
	}
	st, err := replayer.ReplayController(ctx, req, lr.set, lr.slo)
	if err != nil {
		end(err)
		return
	}
	defer func() { _ = st.Close() }()
	var got []ReplayedCycle
	for {
		c, ok, err := st.Next(ctx)
		if err != nil || !ok {
			lr.mu.Lock()
			lr.cycles = append(lr.cycles, got...)
			lr.mu.Unlock()
			if errors.Is(err, context.Canceled) && context.Cause(ctx) != errPlanBudget {
				// Let go of (liveCtl): no one reads it again.
				err = nil
			}
			end(err)
			return
		}
		got = append(got, c)
		if len(got) >= controllerChunk {
			lr.mu.Lock()
			lr.cycles = append(lr.cycles, got...)
			lr.mu.Unlock()
			got = nil
		}
	}
}

// liveReplayVerdict is why a replay that ran to the window's end has
// nothing to draw, "" where it has: no cycle, or no cycle at which the
// controller decided the model (each one's analysis failed, or it had too
// little to go on).
func liveReplayVerdict(cycles []ReplayedCycle) string {
	if len(cycles) == 0 {
		return "the window holds no cycle of the model to replay"
	}
	failed := ""
	for _, c := range cycles {
		if c.Controller.SuggestedRead || c.Controller.ProvidedRead {
			return ""
		}
		if failed == "" && c.Failed != "" {
			failed = c.Failed
		}
	}
	why := fmt.Sprintf("the controller decided nothing at any of the window's %d cycles", len(cycles))
	if failed != "" {
		why += " (the first failure: " + failed + ")"
	}
	return why
}

// newLiveReplays is the live replays the server keeps: the last
// controllerReplaysKept asked, each one let go of stopped.
func newLiveReplays() *lru[*liveReplay] {
	c := newLRU[*liveReplay](controllerReplaysKept)
	c.evicted = func(lr *liveReplay) {
		lr.mu.Lock()
		cancel := lr.cancel
		lr.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
	return c
}
