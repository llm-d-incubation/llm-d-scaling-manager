package learnreplay

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// ControllerInput is one cycle of a model as the controller saw it: the
// saturation analyzer's recorded input (its Config the cycle's
// *config.ScalingPolicy) at its time, and the learned state the controller
// restored since the model's previous cycle, oldest first.
type ControllerInput struct {
	// Cycle counts the model's saturation Analyze calls from 1, as
	// StateQuery.Cycle does.
	Cycle    int
	At       time.Time
	Input    domain.AnalyzerInput
	Restored []RestoredState
	// Filed is the model's scale targets the controller filed in its
	// capacity store since the model's previous cycle, oldest first: the
	// engine parameters (batch cap, step budget, ranks) its analyzers price
	// with. A replay that does not file them prices every variant as one
	// whose scale target it could not read.
	Filed []capacity.FileScaleTargetEvent
}

// RestoredState is learned state the controller restored, and when: the
// analyzer reads a figure learned after its clock as one from the future and
// drops it, so a replay restores it at the time the controller did.
type RestoredState struct {
	At    time.Time
	State saturation.LearnedState
}

// ControllerInputs reads a recording's cycles of one model in order, one at
// a time, from a pass it holds open: a reader that steps a replayed
// controller as a cursor advances reads no cycle twice and holds none it
// has passed.
type ControllerInputs struct {
	rc        io.ReadCloser
	s         *learnrec.Scanner
	ns, model string
	start     learnrec.Start
	cycle     int
	done      bool
}

// OpenControllerInputs resolves the model q names (q.Cycle is ignored) and
// opens a pass over the recording src opens at its start line. A
// *QueryError is a model the recording does not hold or names ambiguously.
func OpenControllerInputs(src Source, q StateQuery) (*ControllerInputs, error) {
	ns, model, _, err := resolveModel(src, q)
	if err != nil {
		return nil, err
	}
	rc, err := src()
	if err != nil {
		return nil, err
	}
	s := learnrec.NewScanner(rc)
	if !s.Scan() || s.Event().Kind != learnrec.KindStart {
		err := s.Err()
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("learnreplay: the recording has no start line")
	}
	c := &ControllerInputs{rc: rc, s: s, ns: ns, model: model}
	if err := decodeData(s.Event(), &c.start); err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("learnreplay: start: %w", err)
	}
	return c, nil
}

// Start is the recording's start line: the controller's horizons and its
// optimization interval (Saturation.BorrowTickGap is three intervals).
func (c *ControllerInputs) Start() learnrec.Start { return c.start }

// Model is the namespace and the model read.
func (c *ControllerInputs) Model() (namespace, modelID string) { return c.ns, c.model }

// Next is the model's next cycle; false past its last.
func (c *ControllerInputs) Next() (ControllerInput, bool, error) {
	var restored []RestoredState
	var filed []capacity.FileScaleTargetEvent
	for !c.done && c.s.Scan() {
		ev := c.s.Event()
		switch ev.Kind {
		case capacity.KindFileScaleTarget:
			var d capacity.FileScaleTargetEvent
			if err := decodeData(ev, &d); err != nil {
				return ControllerInput{}, false, fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err)
			}
			if d.Namespace == c.ns && d.ModelID == c.model {
				filed = append(filed, d)
			}
		case saturation.KindRestoreLearnedState:
			var d saturation.RestoreEvent
			if err := decodeData(ev, &d); err != nil {
				return ControllerInput{}, false, fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err)
			}
			var st saturation.LearnedState
			if err := decodeRaw(d.State, &st); err != nil {
				return ControllerInput{}, false, fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err)
			}
			restored = append(restored, RestoredState{At: ev.Now, State: st})
		case saturation.KindAnalyze:
			id, err := analyzedModel(ev.Data)
			if err != nil {
				return ControllerInput{}, false, fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err)
			}
			if id.Namespace != c.ns || id.ModelID != c.model {
				continue
			}
			var d saturation.AnalyzeEvent
			if err := decodeData(ev, &d); err != nil {
				return ControllerInput{}, false, fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err)
			}
			in, err := decodeInput(d.Input)
			if err != nil {
				return ControllerInput{}, false, fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err)
			}
			c.cycle++
			return ControllerInput{Cycle: c.cycle, At: ev.Now, Input: in, Restored: restored, Filed: filed}, true, nil
		}
	}
	c.done = true
	return ControllerInput{}, false, c.s.Err()
}

// Close closes the pass.
func (c *ControllerInputs) Close() error { return c.rc.Close() }
