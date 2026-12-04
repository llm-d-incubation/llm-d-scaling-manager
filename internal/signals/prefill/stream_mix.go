package prefill

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The non-streamed mix (DecodeTermEstimate.StreamMix). A request sent with
// no stream gets its first byte only when its generation ends, so its TTFT is
// its end-to-end time, and the TTFT SLO, judged on the streamed requests,
// is not its objective. What the TTFT model needs of that population is two
// mix inputs, the client's choices and not the fleet's: the share s of the
// requests sent with no stream, and their output length O, which their
// end-to-end time is the streamed TTFT plus O tokens at the decode line's
// TPOT of. Both are read each router window and carried at the rest's
// forgetting weights (DefaultRestHalfLife), one sample a SampleSpacing.
//
// Where they are read:
//
//   - The EPPs' TTFT histogram carries a streaming label. The collector reads
//     its streaming="true" series as the TTFT, and the streaming="false" one
//     apart (domain.RouterLatency.NonStreamedTTFTSumRate): there s is the
//     false count over both of the same EPPs', and O is the false mean less
//     the true mean, over the router's mean TPOT (the decode rows' ITL where
//     the router's TPOT is not read). Source StreamMixFromLabel. Behind a
//     coordinator that combines its phases the decode-phase EPPs' own
//     streamed series is the true one (DecodePhaseTTFTSumRate).
//   - Behind a coordinator's client TTFT (end to end, no stream label), s is
//     1 - TPOT count / TTFT count, the TTFT observations with no
//     streaming-TPOT one, and O the decode rows' mean output tokens: the
//     reading the rest took (rest_level.go). Source StreamMixFromCoordinator.
//     The label is not read there: an EPP that serves both of the
//     coordinator's phases counts every prefill-phase call, which is not
//     streamed, in its streaming="false" series, and the client TTFT
//     cannot tell that EPP from a decode-phase one.
//   - On the router's own streamed TTFT with no streaming="false" series,
//     nothing is read: 1 - TPOT/TTFT there counts streamed requests that
//     never emitted a second token, not non-streamed ones.
//
// The two are inputs, never fitted to a latency: the model's parameters
// stay the same whatever the mix, and the non-streamed figure moves with s
// and O as they are read.

// Where a stream mix was read (StreamMixFit.Source).
const (
	// StreamMixFromLabel is the EPPs' streaming="false" TTFT series.
	StreamMixFromLabel = "streaming-label"
	// StreamMixFromCoordinator is a coordinator's client TTFT against the
	// router's streaming TPOT count.
	StreamMixFromCoordinator = "coordinator"
)

// StreamMixFit is the non-streamed mix as learned (the file's comment).
type StreamMixFit struct {
	// Share is s, the share of requests sent with no stream, and
	// OutputTokens O, their mean output tokens, at the forgetting weights.
	Share, OutputTokens float64
	// MeasuredSeconds is their mean end-to-end time as the streaming="false"
	// series read it, at the same weights; 0 off the label.
	MeasuredSeconds float64
	// Source is the last window's (StreamMixFromLabel,
	// StreamMixFromCoordinator).
	Source string
	// Windows is the windows read; HalfLife the forgetting's.
	Windows  int
	HalfLife time.Duration
}

// Set says m holds a share and an output length read over MinRestWindows
// windows or more.
func (m StreamMixFit) Set() bool {
	return m.Windows >= MinRestWindows && m.Share > 0 && m.OutputTokens > 0 && isFinite(m.Share) && isFinite(m.OutputTokens)
}

// mixSample is one router window's mix: share s, output out (0 where not
// read) and the measured non-streamed mean (0 where not read).
type mixSample struct {
	at                   time.Time
	share, out, measured float64
	source               string
}

// mixOf is the window's mix (the file's comment); false with none read.
func mixOf(now time.Time, r *domain.RouterLatency, decode []domain.ReplicaMetrics) (mixSample, bool) {
	itl, out := decodeGeneration(decode)
	tpot := itl
	if r.TPOTCountRate > 0 && finitePositive(r.TPOTSumRate) {
		tpot = r.TPOTSumRate / r.TPOTCountRate
	}
	if r.TTFTSource == domain.TTFTSourceCoordinator {
		if r.TPOTCountRate > 0 && r.TTFTCountRate > 0 {
			return mixSample{at: now, source: StreamMixFromCoordinator, share: min(max(1-r.TPOTCountRate/r.TTFTCountRate, 0), 1),
				out: out}, true
		}
		return mixSample{}, false
	}
	if ns := r.NonStreamedTTFTCountRate; ns > 0 && finitePositive(r.NonStreamedTTFTSumRate) {
		s := mixSample{at: now, source: StreamMixFromLabel, measured: r.NonStreamedTTFTSumRate / ns}
		count, sum := r.TTFTCountRate, r.TTFTSumRate
		if r.TTFTSource == domain.TTFTSourceCombinedPhases {
			// The decode-phase EPPs' own streamed series, as the
			// non-streamed one is read.
			count, sum = r.DecodePhaseTTFTCountRate, r.DecodePhaseTTFTSumRate
		}
		if !(count > 0) || !finitePositive(sum) {
			return mixSample{}, false
		}
		s.share = ns / (ns + count)
		if gen := s.measured - sum/count; gen > 0 && tpot > 0 && isFinite(gen/tpot) {
			s.out = gen / tpot
		}
		return s, true
	}
	return mixSample{}, false
}

// observeMix takes the router window's mix once a SampleSpacing.
func (w *DecodeTermWindow) observeMix(c DecodeTermCycle, r *domain.RouterLatency) {
	if !w.lastMix.IsZero() && c.Now.Sub(w.lastMix) < SampleSpacing {
		return
	}
	s, ok := mixOf(c.Now, r, c.Decode)
	if !ok {
		return
	}
	// The rest's half-life: the planner's is its fit window, the
	// controller's minutes.
	w.restHalfLife = c.RestHalfLife
	w.lastMix = c.Now
	w.mixes = append(w.mixes, s)
	if len(w.mixes) > maxHopSamples {
		w.mixes = slices.Clone(w.mixes[len(w.mixes)-maxHopSamples:])
	}
}

// fitStreamMix is the mix of the samples as of now: each figure the
// forgetting mean of the samples that read it.
func fitStreamMix(samples []mixSample, now time.Time, halfLife time.Duration) StreamMixFit {
	if halfLife <= 0 {
		halfLife = DefaultRestHalfLife
	}
	out := StreamMixFit{Windows: len(samples), HalfLife: halfLife}
	if len(samples) == 0 {
		return out
	}
	out.Source = samples[len(samples)-1].source
	var sw, share, ow, output, mw, measured float64
	for _, s := range samples {
		wt := math.Exp2(-float64(now.Sub(s.at)) / float64(halfLife))
		sw += wt
		share += wt * s.share
		if s.out > 0 {
			ow += wt
			output += wt * s.out
		}
		if s.measured > 0 {
			mw += wt
			measured += wt * s.measured
		}
	}
	if sw > 0 {
		out.Share = share / sw
	}
	if ow > 0 {
		out.OutputTokens = output / ow
	}
	if mw > 0 {
		out.MeasuredSeconds = measured / mw
	}
	return out
}
