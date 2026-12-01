package main

import (
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The server reads a recording in two passes: the check, and the replay,
// which collects every series beside the state (answerFlags.readSeries,
// learnreplay.SeriesSet). These read a series from that set, and from a
// pass of its own only where the set does not hold it: a recording of more
// variants than it keeps, or a reader that did not ask for it.

// seriesAndLatency is seriesAndLatencyOf the variants v names: from the
// replay's pass where it collected them (f.seriesSet), else from a pass of
// their own over src.
func (f *answerFlags) seriesAndLatency(src learnreplay.Source, st *learnreplay.State, v learnreplay.SeriesVariants) ([]whatifapi.SeriesSample, []whatifapi.LatencySample, error) {
	cycles, lat, ok, err := f.seriesSet.Series(v)
	if !ok {
		return seriesAndLatencyOf(src, st, v)
	}
	if err != nil {
		return nil, nil, err
	}
	return seriesSamplesOf(cycles), latencySamplesOf(lat), nil
}

// fleetVariants is the variants res's fleet prices, as the series name them.
func fleetVariants(res *whatifapi.Resolved) learnreplay.SeriesVariants {
	v := learnreplay.SeriesVariants{Decode: res.Inputs.Fleet.Decode.Variant}
	if p := res.Inputs.Fleet.Prefill; p != nil {
		v.Prefill = p.Variant
	}
	return v
}

// rankMixtureOf is rankMixtureFrom, its cycles from set where it holds them.
func rankMixtureOf(set *learnreplay.SeriesSet, open learnreplay.Source, res *whatifapi.Resolved) error {
	cycles, ok, err := set.Mixture(fleetVariants(res))
	if !ok {
		return rankMixtureFrom(open, res)
	}
	if err != nil {
		return err
	}
	return setMixture(res, cycles)
}

// setMixture keeps the rank mixture's cycles, one per cycle of the series.
func setMixture(res *whatifapi.Resolved, cycles []whatif.MixtureCycle) error {
	if len(cycles) != len(res.Series) {
		return fmt.Errorf("the rank mixture read %d cycles of the recording and the series %d", len(cycles), len(res.Series))
	}
	res.Mixture = cycles
	return nil
}

// decodeSeriesOf is decodeSeriesFrom, its cycles from set where it holds
// them.
func decodeSeriesOf(set *learnreplay.SeriesSet, open learnreplay.Source, res *whatifapi.Resolved) error {
	cycles, ok, err := set.Decode(fleetVariants(res))
	if !ok {
		return decodeSeriesFrom(open, res)
	}
	if err != nil {
		return err
	}
	return setDecode(res, cycles)
}

// setDecode keeps the decode series, one per cycle of the series.
func setDecode(res *whatifapi.Resolved, cycles []whatif.DecodeCycle) error {
	if len(cycles) != len(res.Series) {
		return fmt.Errorf("the decode series read %d cycles of the recording and the series %d", len(cycles), len(res.Series))
	}
	res.Decode = cycles
	return nil
}
