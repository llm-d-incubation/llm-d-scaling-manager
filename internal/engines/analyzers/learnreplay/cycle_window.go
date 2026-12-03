package learnreplay

import (
	"bytes"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// CycleWindow is a recording's trailing cycles, kept in memory as they are
// written: what a fit on the controller's own recent cycles reads (the
// controller sizing on the planner's fit, slo.SwitchSizesOnPlannerFit).
//
// It cuts the events into cycles as CyclesOf does: a cycle is the events
// from one slo BeginCycle to the next, timed by its saturation Analyze
// events, and the events before the first BeginCycle (the start line among
// them) are the head, always kept. Recording writes the head and the cycles
// since a time as one recording, renumbered from 1. The zero value is empty.
// Not safe for concurrent use.
type CycleWindow struct {
	head   []learnrec.RawEvent
	opened bool
	blocks []windowBlock
	// open is the cycle being written, not yet closed by the next
	// BeginCycle.
	open windowBlock
}

// windowBlock is one cycle's events and the times of its Analyze events.
type windowBlock struct {
	events []learnrec.RawEvent
	at     []time.Time
}

// last is the block's last Analyze time, zero with none.
func (b windowBlock) last() time.Time {
	if len(b.at) == 0 {
		return time.Time{}
	}
	return b.at[len(b.at)-1]
}

// Add appends one event, in the order the recording holds them.
func (w *CycleWindow) Add(ev learnrec.RawEvent) {
	switch {
	case ev.Kind == slo.KindBeginCycle && len(w.open.at) > 0:
		w.blocks = append(w.blocks, w.open)
		w.open = windowBlock{}
	case ev.Kind == slo.KindBeginCycle:
		w.opened = true
	case !w.opened:
		w.head = append(w.head, ev)
		return
	}
	w.open.events = append(w.open.events, ev)
	if ev.Kind == saturation.KindAnalyze {
		w.open.at = append(w.open.at, ev.Now)
	}
}

// Snapshot is a copy of the window that Add and Trim on w do not change, to
// be read on another goroutine: the closed cycles' events are shared, as
// nothing writes them once closed. It costs one slice of the cycles.
func (w *CycleWindow) Snapshot() *CycleWindow {
	return &CycleWindow{head: slices.Clip(w.head), opened: w.opened, blocks: slices.Clone(w.blocks),
		open: windowBlock{events: slices.Clone(w.open.events), at: slices.Clone(w.open.at)}}
}

// Trim drops every closed cycle whose last Analyze is before from: the
// window's memory stays bounded by its length.
func (w *CycleWindow) Trim(from time.Time) {
	i := 0
	for i < len(w.blocks) && w.blocks[i].last().Before(from) {
		i++
	}
	if i > 0 {
		w.blocks = append(w.blocks[:0:0], w.blocks[i:]...)
	}
}

// Cycles is how many cycles the window holds, the open one included where
// it has an Analyze.
func (w *CycleWindow) Cycles() int {
	n := len(w.blocks)
	if len(w.open.at) > 0 {
		n++
	}
	return n
}

// First is the first Analyze time the window holds, false with none.
func (w *CycleWindow) First() (time.Time, bool) {
	for _, b := range w.blocks {
		if len(b.at) > 0 {
			return b.at[0], true
		}
	}
	if len(w.open.at) > 0 {
		return w.open.at[0], true
	}
	return time.Time{}, false
}

// Recording is the head and every cycle whose last Analyze is at or after
// from, the open one included, as one recording renumbered from 1, as
// CyclesOf writes it; nil with no such cycle.
func (w *CycleWindow) Recording(from time.Time) ([]byte, error) {
	var buf bytes.Buffer
	var seq uint64
	write := func(ev learnrec.RawEvent) error {
		seq++
		line, err := renumbered(ev, seq)
		if err != nil {
			return err
		}
		buf.Write(line)
		return nil
	}
	for _, ev := range w.head {
		if err := write(ev); err != nil {
			return nil, err
		}
	}
	n, kept := 0, false
	for _, b := range append(w.blocks[:len(w.blocks):len(w.blocks)], w.open) {
		// A cycle with no Analyze is the last one, still open: kept as the
		// one before it was, as CyclesOf keeps it.
		if len(b.at) > 0 {
			kept = !b.last().Before(from)
		}
		if !kept || len(b.events) == 0 {
			continue
		}
		if len(b.at) > 0 {
			n++
		}
		for _, ev := range b.events {
			if err := write(ev); err != nil {
				return nil, err
			}
		}
	}
	if n == 0 {
		return nil, nil
	}
	return buf.Bytes(), nil
}
