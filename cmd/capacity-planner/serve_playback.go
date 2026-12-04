package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The flags that pick the fleet a recording of several is played back with:
// the request's model, prefillVariant and decodeVariant.
const (
	replayModelFlag          = "replay-model"
	replayPrefillVariantFlag = "replay-prefill-variant"
	replayDecodeVariantFlag  = "replay-decode-variant"
)

// replayModelRefusal is the refusal of a recording that holds more than
// one of models (namespace/model), for serve --replay: model is the
// --replay-model given, "" for none.
func replayModelRefusal(models []string, model string) string {
	list := strings.Join(models, ", ")
	if model != "" {
		return fmt.Sprintf("the recording holds model %s in more than one namespace (%s); replay mode cannot pick one: "+
			"record one namespace", model, list)
	}
	return fmt.Sprintf("the recording holds %s; name one with --%s, the model as it follows the namespace", list, replayModelFlag)
}

// serve --replay plays one recording back as if it were live
// (whatifapi.PlaybackConfig): the page then shows a cursor, its speed and a
// seek, and every figure at the cursor is the recording read at a snapshot
// cycle, as source.cycle reads it. The snapshots are read in one replay
// (servedSources.ResolveCycles).

// playbackFlags is serve's replay mode flags.
type playbackFlags struct {
	// source is --replay, a recording's file name in --recordings; empty
	// serves no replay.
	source string
	// snapshots, window and start are --replay-snapshots, --replay-window
	// and --replay-start.
	snapshots     int
	window, start time.Duration
	// model, prefillVariant and decodeVariant are --replay-model,
	// --replay-prefill-variant and --replay-decode-variant: the fleet, where
	// the recording holds more than one.
	model, prefillVariant, decodeVariant string
	// run plays the recording back until its context ends, once the server
	// is built; nil without --replay.
	run func(context.Context)
}

// register registers replay mode's flags on serve.
func (p *playbackFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&p.source, "replay", "", "play this recording (a file name in --recordings) back as if it were live: the page shows a cursor, "+
		"its speed and a seek, and the figures at the cursor are the recording read at the snapshot at or before it")
	fs.IntVar(&p.snapshots, "replay-snapshots", whatifapi.DefaultPlaybackSnapshots, "with --replay, how many snapshots the recording is read at, "+
		"evenly spaced, in one replay when the server starts; each is a state held in memory (--inputs-cache-size)")
	fs.DurationVar(&p.window, "replay-window", whatifapi.DefaultPlaybackWindow, "with --replay, the window the Live graphs draw, ending at the cursor")
	fs.DurationVar(&p.start, "replay-start", 0, "with --replay, where the cursor starts, past the recording's first cycle; default --replay-window")
	fs.StringVar(&p.model, replayModelFlag, "", "with --replay, the model to play back, as the recording names it after its namespace; "+
		"empty takes the recording's only model")
	fs.StringVar(&p.decodeVariant, replayDecodeVariantFlag, "", "with --replay, the decode variant to play back; empty takes the model's only one")
	fs.StringVar(&p.prefillVariant, replayPrefillVariantFlag, "", "with --replay, the prefill variant to play back; empty takes the model's only one")
}

// check refuses replay mode's flags without --replay, and --replay without
// a recording src reads.
func (p *playbackFlags) check(fs *flag.FlagSet, src *servedSources) error {
	if p.source == "" {
		var err error
		fs.Visit(func(fl *flag.Flag) {
			switch fl.Name {
			case "replay-snapshots", "replay-window", "replay-start", replayModelFlag, replayPrefillVariantFlag, replayDecodeVariantFlag:
				err = usagef("--%s needs --replay", fl.Name)
			}
		})
		return err
	}
	switch {
	case p.snapshots < 1 || p.snapshots > whatifapi.MaxPlaybackSnapshots:
		return usagef("--replay-snapshots %d: want 1 to %d", p.snapshots, whatifapi.MaxPlaybackSnapshots)
	case p.window <= 0:
		return usagef("--replay-window %s: want a positive duration", p.window)
	case p.start < 0:
		return usagef("--replay-start %s: want 0 or more", p.start)
	}
	if _, _, err := src.recordingPath(whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: p.source}); err != nil {
		return usagef("--replay %s: %v", p.source, err)
	}
	return nil
}

// config is the server's replay mode configuration, which logs how long
// the replay and each snapshot's fit took to warn; nil without --replay.
func (p *playbackFlags) config(warn io.Writer) *whatifapi.PlaybackConfig {
	if p.source == "" {
		return nil
	}
	return &whatifapi.PlaybackConfig{Source: p.source, Model: p.model, PrefillVariant: p.prefillVariant, DecodeVariant: p.decodeVariant,
		Snapshots: p.snapshots, Window: p.window, Start: p.start,
		Log: func(line string) { _, _ = fmt.Fprintln(warn, "capacity-planner: "+line) }}
}
