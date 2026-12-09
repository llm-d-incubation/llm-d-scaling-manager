package learnreplay

import (
	"context"
	"errors"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// LearnedStateFrom replays the recording src opens (in Normal mode, whatever
// opts.Mode says) and returns what the saturation analyzer had learned at its
// end -- its ExportLearnedState, the document the controller's snapshot
// holds -- and the clock of the last event applied. It is a seed's content
// (LEARNED_STATE_SEED, `capacity-planner seed`).
//
// opts.Switches as given: nil leaves every switch at its constructor's
// default, which is the controller's, so the state is what the controller
// would have learned from the run. The planner's own switches
// (PlannerSwitches) are not added, as StateAt adds them: a seed is read by
// the controller, and a figure learned under a switch it runs off is not one
// it would have learned.
func LearnedStateFrom(ctx context.Context, src Source, opts Options) (saturation.LearnedState, time.Time, error) {
	if err := check(src); err != nil {
		return saturation.LearnedState{}, time.Time{}, err
	}
	opts.Mode = Normal
	opts.discardRecording = true
	var last *replayer
	var at time.Time
	opts.stop = func(r *replayer, ev learnrec.RawEvent) bool {
		last, at = r, ev.Now
		return false
	}
	if _, err := replayFrom(ctx, src, opts); err != nil {
		return saturation.LearnedState{}, time.Time{}, err
	}
	if last == nil {
		return saturation.LearnedState{}, time.Time{}, errors.New("learnreplay: the recording has no event past its start; nothing was learned")
	}
	return last.sat.ExportLearnedState(), at, nil
}
