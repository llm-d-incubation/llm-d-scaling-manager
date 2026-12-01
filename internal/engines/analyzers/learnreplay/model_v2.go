package learnreplay

import (
	"context"
	"fmt"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// ModelV2At replays the recording src opens to the model's cycle q.Cycle
// (counting its saturation Analyze calls from 1; 0 is its last) with a slo
// analyzer observing the model's v2 inputs on each of its cycles, as the
// engine has it observe a passive model: the input the saturation analyzer
// analyzed, and the router's reading it carried. At that cycle the analyzer
// refits its v2 learners, and ModelV2At returns what they fitted: what the
// controller's v2 learners fit on the same cycles, for the parity test
// against the capacity planner's experimental models. switches are the slo
// analyzer's replay switches the learners run with (SetSwitchesForReplay;
// nil runs them as the controller's constructor does), so that a parity
// test fits the planner's recipe on both sides. edit, when set, changes
// each input before the analyzer observes it (a negative control).
//
// The analyzer is a fresh one reading the replay's capacity store, so it
// sees the engine flags the recording filed (the prefill and decode slots),
// and it refits only at the cycle asked, in the foreground: a refit every
// half hour of the recording would cost the fits the answer never reads.
func ModelV2At(ctx context.Context, src Source, q StateQuery, switches map[string]bool,
	edit func(*domain.AnalyzerInput)) (slo.ModelFit, error) {
	o, err := observedAt(ctx, src, q, switches, edit)
	if err != nil {
		return slo.ModelFit{}, err
	}
	fit, _ := o.a.RefitModel(o.namespace, o.model)
	return fit, nil
}

// TPOTBelowBandAt replays the recording src opens to the model's cycle
// q.Cycle with a slo analyzer observing each of its cycles, as ModelV2At
// does, and returns the floor below the band the analyzer's TPOT mean reads
// for each variant of that cycle's input that is not prefill
// (slo.Analyzer.TPOTBelowBand): what the controller's TPOT mean is held up
// by on the same cycles, for the parity test against the capacity
// planner's (VariantState.BelowBandITL, BelowBandLeastSequences,
// BelowBandByCount). switches and edit are ModelV2At's; nil with
// slo.SwitchTPOTBelowBand off, as the controller's constructor has it.
func TPOTBelowBandAt(ctx context.Context, src Source, q StateQuery, switches map[string]bool,
	edit func(*domain.AnalyzerInput)) (map[string]whatif.BelowBand, error) {
	o, err := observedAt(ctx, src, q, switches, edit)
	if err != nil {
		return nil, err
	}
	var variants []string
	for _, vs := range o.last.VariantStates {
		if domain.CanonicalRole(vs.Role) != domain.RolePrefill {
			variants = append(variants, vs.VariantName)
		}
	}
	return o.a.TPOTBelowBand(o.namespace, o.model, variants), nil
}

// observed is a slo analyzer that observed a model's cycles in a replay
// (observedAt), and the last input it observed.
type observed struct {
	a                *slo.Analyzer
	namespace, model string
	last             domain.AnalyzerInput
}

// observedAt replays src to the model's cycle q.Cycle (0 the last) with a
// fresh slo analyzer, run with switches, observing the input of each of the
// model's saturation Analyze calls (slo.Analyzer.ObserveModelInputs), edit
// applied first, as ModelV2At describes.
func observedAt(ctx context.Context, src Source, q StateQuery, switches map[string]bool,
	edit func(*domain.AnalyzerInput)) (observed, error) {
	if q.Cycle < 0 {
		return observed{}, queryErrorf("cycle %d, want 1 or more, or 0 for the last", q.Cycle)
	}
	ns, model, total, err := resolveModel(src, q)
	if err != nil {
		return observed{}, err
	}
	cycle := q.Cycle
	if cycle == 0 {
		cycle = total
	}
	if cycle > total {
		return observed{}, queryErrorf("cycle %d asked for, and the recording holds %d of %s/%s", cycle, total, ns, model)
	}
	var (
		a        *slo.Analyzer
		n        int
		last     domain.AnalyzerInput
		inputErr error
	)
	opts := Options{Mode: Normal, discardRecording: true, sloOptional: true}
	opts.stop = func(r *replayer, ev learnrec.RawEvent) bool {
		if ev.Kind != saturation.KindAnalyze {
			return false
		}
		raw, _ := learnrec.Raw(ev.Data).Member("Input")
		in, err := decodeInput(raw)
		if err != nil {
			inputErr = err
			return true
		}
		if in.Namespace != ns || in.ModelID != model {
			return false
		}
		n++
		if a == nil {
			// Past any recording: the one refit is RefitModel's.
			a = slo.New(nil, r.store).WithClock(r.clock).WithModelRefits(365*24*time.Hour, false)
			if err := a.SetSwitchesForReplay(switches); err != nil {
				inputErr = err
				return true
			}
		}
		if edit != nil {
			edit(&in)
		}
		a.ObserveModelInputs(in, in.RouterLatency)
		last = in
		return n >= cycle
	}
	if _, err := replayFrom(ctx, src, opts); err != nil {
		return observed{}, err
	}
	if inputErr != nil {
		return observed{}, fmt.Errorf("learnreplay: %w", inputErr)
	}
	if n < cycle || a == nil {
		return observed{}, fmt.Errorf("learnreplay: the replay ended after %d of the %d cycles of %s/%s", n, cycle, ns, model)
	}
	return observed{a: a, namespace: ns, model: model, last: last}, nil
}
