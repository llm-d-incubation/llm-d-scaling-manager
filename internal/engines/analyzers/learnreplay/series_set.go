package learnreplay

import (
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SeriesWant is what a replay collects beside its state, in its own pass
// (StatesRead): the series of the model (SeriesFrom), and with Latency each
// cycle's latency (SeriesWithLatencyFrom), with Mixture the rank mixture's
// cycles (MixtureSeriesFrom), with Decode the TPOT distribution's
// (DecodeSeriesFrom).
type SeriesWant struct {
	Latency, Mixture, Decode bool
}

// maxSeriesPairs bounds the pairs of variants a SeriesSet collects: past
// it, a recording of that many variants is read again by each reader, as
// before.
const maxSeriesPairs = 16

// SeriesSet is the series a plan of one model may read from a recording,
// collected in the replay's pass: one per pair of a prefill and a decode
// variant, since which pair a plan prices is known only from the state at
// the replay's end. Each cycle is read as SeriesFrom, MixtureSeriesFrom and
// DecodeSeriesFrom read it, from the input the replay decoded, so that a
// pair's series is theirs.
//
// The pairs are those of the names the model's first cycle gives: every
// prefill variant ("") or one that cycle names on the prefill side, by a
// variant it names on the decode side. A name first seen later is not held,
// and a plan of it reads its series in a pass of its own: those readers
// compare a name only with the rows of the cycle, so a pair's series does
// not depend on names it does not hold. Each pair costs what its own
// series cost (pairSeries), linear in the model's cycles: a P/D fleet of
// one variant a side holds two.
type SeriesSet struct {
	ns, model string
	want      SeriesWant
	// started says the model's first cycle was read: the pairs are fixed.
	started bool
	pairs   map[SeriesVariants]*pairSeries
	// decodes is the TPOT distribution's cycles of each decode name; they
	// read no prefill name.
	decodes map[string][]whatif.DecodeCycle
	// atMostK says the decode cycles read a row's accepted drafts against
	// its variant's filed k (slo.SwitchSpecAcceptedAtMostK), with the
	// planner's switches as DecodeSeriesFrom's caller passes them; drafts is
	// each k as filed so far, in the recording's order.
	atMostK bool
	drafts  filedDrafts
	// over says the first cycle names more pairs than maxSeriesPairs: none
	// is kept.
	over bool
	err  error
}

// pairSeries is one pair's series.
type pairSeries struct {
	samples []CycleSample
	latency []CycleLatency
	mixture []whatif.MixtureCycle
	// fills is each decode pod's latest scrapes, for the cycles' fill
	// spreads (observeFillSpreads), as seriesScan reads them.
	fills whatif.FillTraces
}

// newSeriesSet is an empty set of the series of ns/model.
func newSeriesSet(ns, model string, want SeriesWant) *SeriesSet {
	return &SeriesSet{ns: ns, model: model, want: want, pairs: map[SeriesVariants]*pairSeries{},
		decodes: map[string][]whatif.DecodeCycle{}, drafts: filedDrafts{},
		atMostK: withPlannerSwitches(nil)[PackageSLO][slo.SwitchSpecAcceptedAtMostK]}
}

// file notes one filed scale target's k, of any model, as DecodeSeriesFrom
// reads it.
func (s *SeriesSet) file(d capacity.FileScaleTargetEvent) {
	if s.atMostK && s.want.Decode {
		s.drafts.file(d)
	}
}

// observe reads one saturation Analyze input, of any model, read at at.
func (s *SeriesSet) observe(in domain.AnalyzerInput, at time.Time) {
	if s.over || in.Namespace != s.ns || in.ModelID != s.model {
		return
	}
	if !s.started {
		s.start(in)
		if s.over {
			return
		}
	}
	for v, p := range s.pairs {
		c := sampleOf(in, at, v)
		if p.fills == nil {
			p.fills = whatif.FillTraces{}
		}
		c.DecodeFillSpread = observeFillSpreads(p.fills, in, at, v)
		p.samples = append(p.samples, c)
		if s.want.Latency {
			p.latency = append(p.latency, latencyOf(in, at, v))
		}
		if s.want.Mixture {
			p.mixture = append(p.mixture, mixtureCycleOf(in, at, v))
		}
	}
	if s.want.Decode {
		var k whatif.MaxAccepted
		if s.atMostK {
			k = s.drafts.of(in)
		}
		for d, cycles := range s.decodes {
			s.decodes[d] = append(cycles, decodeCycleOf(in, at, SeriesVariants{Decode: d}, k))
		}
	}
}

// start fixes the pairs from the model's first cycle, in: "" and each name
// it gives on the prefill side, by each name it gives on the decode side.
func (s *SeriesSet) start(in domain.AnalyzerInput) {
	s.started = true
	prefill, decode := []string{""}, []string(nil)
	see := func(name, role string) {
		side := &decode
		if domain.CanonicalRole(role) == domain.RolePrefill {
			side = &prefill
		}
		if !slices.Contains(*side, name) {
			*side = append(*side, name)
		}
	}
	roles := rolesOf(in)
	for _, vs := range in.VariantStates {
		see(vs.VariantName, vs.Role)
	}
	for _, rm := range in.ReplicaMetrics {
		see(rm.VariantName, roles[rm.VariantName])
	}
	if len(prefill)*len(decode) > maxSeriesPairs {
		s.over, s.pairs, s.decodes = true, nil, nil
		return
	}
	for _, p := range prefill {
		for _, d := range decode {
			s.pairs[SeriesVariants{Prefill: p, Decode: d}] = &pairSeries{}
		}
	}
	if s.want.Decode {
		for _, d := range decode {
			s.decodes[d] = nil
		}
	}
}

// fail records the error a reader of the series met past the replay's end,
// the first one; nothing is read after it.
func (s *SeriesSet) fail(err error) {
	if s.err == nil {
		s.err = err
	}
}

// pair is v's series, false where the set does not hold them: more pairs
// than it keeps, or a name the model's first cycle did not give on its side.
func (s *SeriesSet) pair(v SeriesVariants) (*pairSeries, bool) {
	if s == nil || s.over {
		return nil, false
	}
	p, ok := s.pairs[v]
	return p, ok
}

// Series is SeriesWithLatencyFrom's samples and latency of v, the latency
// nil unless asked for (SeriesWant.Latency), and the error the series' read
// met; ok is false where the set does not hold v (pair), and v is then read
// on its own pass.
func (s *SeriesSet) Series(v SeriesVariants) (samples []CycleSample, latency []CycleLatency, ok bool, err error) {
	p, ok := s.pair(v)
	if !ok {
		return nil, nil, false, nil
	}
	if s.err != nil {
		return nil, nil, true, s.err
	}
	return p.samples, p.latency, true, nil
}

// Mixture is MixtureSeriesFrom's cycles of v, as Series is.
func (s *SeriesSet) Mixture(v SeriesVariants) ([]whatif.MixtureCycle, bool, error) {
	p, ok := s.pair(v)
	if !ok || !s.want.Mixture {
		return nil, false, nil
	}
	if s.err != nil {
		return nil, true, s.err
	}
	return p.mixture, true, nil
}

// Decode is DecodeSeriesFrom's cycles of v, as Series is.
func (s *SeriesSet) Decode(v SeriesVariants) ([]whatif.DecodeCycle, bool, error) {
	if _, ok := s.pair(v); !ok || !s.want.Decode {
		return nil, false, nil
	}
	if s.err != nil {
		return nil, true, s.err
	}
	return s.decodes[v.Decode], true, nil
}
