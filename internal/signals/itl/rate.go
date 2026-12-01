package itl

import "math"

// The decode arithmetic the ITL model exists to support, in one place.
//
// A replica's KV cache holds k·C tokens at utilization k, and one in-flight
// request occupies KVreq of them, so k·C/KVreq sequences are resident. Each
// advances one token every ITL(k) seconds. The replica's token rate is
// therefore Sequences(k)/ITL(k) -- the same two lines whether the question is
// what a replica is doing now (k = its current utilization) or what it could
// sustain (k = DefaultKSat).
//
// Both take KVreq rather than a shape, and a token count rather than a replica,
// so this package stays free of domain and shape imports; the callers already
// hold shape.Shape.KVreq and domain.ReplicaMetrics.TotalKvCapacityTokens.
//
// Neither applies a KV threshold. k IS the utilization being asked about, so a
// caller passing a capacity that already has a threshold folded into it (the
// saturation analyzer's k1 is C times its KV threshold) would apply it twice.

// Sequences returns the number of in-flight requests resident on a replica
// whose KV cache is kvMaxTokens in total and is k full, when one request
// occupies kvPerRequest tokens. Returns 0 if any input is non-positive.
//
// kvPerRequest is the TIME-AVERAGED footprint, IL + OL/2 in steady state
// (shape.Shape.KVreq), not the peak: sequence ages are spread over [0, OL], so
// the average resident sequence carries half its generation.
func Sequences(k, kvMaxTokens, kvPerRequest float64) float64 {
	if !(k > 0) || !(kvMaxTokens > 0) || !(kvPerRequest > 0) {
		return 0
	}
	return k * kvMaxTokens / kvPerRequest
}

// CappedSequences is Sequences capped at maxNumSeqs, the most the replica's
// engines admit; a maxNumSeqs of 0 or below caps nothing. It is the one cap
// every capped price reads: the line rule's rate (LineRule.TokenRate) and the
// planner's prices (whatif.CappedSequences).
func CappedSequences(k, kvMaxTokens, kvPerRequest, maxNumSeqs float64) float64 {
	seqs := Sequences(k, kvMaxTokens, kvPerRequest)
	if maxNumSeqs > 0 {
		seqs = min(seqs, maxNumSeqs)
	}
	return seqs
}

// TokenRate returns the generation tokens per second one replica sustains at
// utilization k: the sequences resident there, each advancing a token every
// ITL(k) seconds. Returns 0 when the model has no reading at k or any input is
// non-positive.
func TokenRate(m Model, k, kvMaxTokens, kvPerRequest float64) float64 {
	seqs := Sequences(k, kvMaxTokens, kvPerRequest)
	if seqs <= 0 {
		return 0
	}
	itlSec := m.ITLAt(k)
	// ITLAt can return NaN for a model fitted on degenerate input; NaN fails
	// every comparison, so this rejects it without a separate math.IsNaN.
	if !(itlSec > 0) {
		return 0
	}
	return seqs / itlSec
}

// The GPS check: does the line describe the replica in front of it?
//
// A fitted ITL(k) predicts a generation-token rate at a replica's own
// utilization, and the replica reports that rate directly
// (vllm:generation_tokens_total). Comparing the two tests the line against a
// signal never fitted into it, at whatever shape and load the replica is under.
//
// It is the ONLY check available on a derived mu. A mu priced for a shape no
// replica has been saturated under has no measured throughput to be compared
// with -- that is what "derived" means -- but the line it came from still has
// to predict what the replica is doing right now, and when it does not, the
// price is not evidence of anything.

const (
	// DefaultGPSMismatchThresholdPct is the largest percentage error between
	// the predicted token rate and the observed one that still counts as the
	// line describing the replica.
	DefaultGPSMismatchThresholdPct = 15.0

	// DefaultGPSMinKForVerification is the utilization below which the
	// comparison is not attempted: at a low k only a handful of sequences are
	// resident, and a percentage error on their token rate is mostly
	// quantisation of the sequence count.
	DefaultGPSMinKForVerification = 0.30
)

// GPSErrorPct returns the percentage error between the token rate m predicts at
// k and the observedGPS a replica reports there.
//
// ok is false when the comparison cannot be made at all: no observed rate, a k
// below DefaultGPSMinKForVerification, or a model that prices nothing at k.
// That is NOT a mismatch. It is the absence of evidence in either direction,
// and a caller that folds the two together either treats an unmeasured fleet
// as a wrong one or a wrong line as a right one.
//
// It is the zero LineRule's ErrorPct, the analyzers' rule. Its predicted rate
// is TokenRate's except where that rate overflows to +Inf: the rule reads no
// comparison there, where TokenRate returns +Inf (LineRule.TokenRate).
func GPSErrorPct(m Model, k, kvMaxTokens, kvPerRequest, observedGPS float64) (float64, bool) {
	return LineRule{}.ErrorPct(m, k, kvMaxTokens, kvPerRequest, observedGPS)
}

// LineRule is the line-against-token-rate check one replica's reading is put
// to, for both of its readers: the analyzers' per-replica check (the
// saturation analyzer's noteLineMismatch, and the throughput analyzer's
// through GPSErrorPct) and the planner's window of rows (whatif.CheckLine).
// What the two share is the rule itself: a reading at a fill below
// DefaultGPSMinKForVerification, or with no reported rate, or on which the
// line prices nothing, is no comparison, and a comparison is past the line
// when its error is more than DefaultGPSMismatchThresholdPct.
//
// The zero rule is the analyzers' rule, except that a rate that overflows to
// +Inf is no comparison, where TokenRate returns +Inf. The fields are where
// the planner's rule differs, each kept as an option so that neither side's
// figures move (issue llm-d-incubation/llm-d-scaling-manager#169).
type LineRule struct {
	// MaxNumSeqs caps the sequences the line prices at the replica's batch
	// cap (one engine's max_num_seqs times its data-parallel ranks), as every
	// planner price caps them: a replica at its cap would otherwise read as
	// a mismatch. 0 caps nothing, the analyzers' check.
	MaxNumSeqs float64
	// Signed keeps the error's sign, 100 x (predicted - observed) /
	// observed, above 0 when the line over-promises: the planner's window
	// takes a signed median. Unsigned is |predicted - observed| / observed x
	// 100, the analyzers'. The two orders round differently in the last
	// place, which is why the sign is an option and not a math.Abs taken
	// afterwards.
	Signed bool
}

// TokenRate is the generation tokens per second the line prices one replica
// at k: the sequences resident there, capped at MaxNumSeqs (CappedSequences),
// each advancing a token every ITLAt(k) seconds. 0 where any input is
// unusable or the rate is not finite: an infinite k with no cap gives
// +Inf/+Inf, NaN, and an ITL or KVreq near 0 gives +Inf.
//
// The zero rule's rate is the package's TokenRate wherever that is finite.
// Where TokenRate overflows to +Inf (an ITL near 0, or a KVreq near 0, which
// no collector reading gives), this returns 0, so the line compares nothing
// rather than reporting an infinite error. TokenRate keeps +Inf for its own
// callers (the throughput analyzer's muDecModel, the aggregated-shape fit),
// whose output this rule does not move.
func (r LineRule) TokenRate(m Model, k, kvMaxTokens, kvPerRequest float64) float64 {
	seqs := CappedSequences(k, kvMaxTokens, kvPerRequest, r.MaxNumSeqs)
	if !(seqs > 0) {
		return 0
	}
	itlSec := m.ITLAt(k)
	if !(itlSec > 0) {
		return 0
	}
	rate := seqs / itlSec
	if math.IsNaN(rate) || math.IsInf(rate, 0) {
		return 0
	}
	return rate
}

// ErrorPct is the percentage error between the token rate the line prices at
// k (TokenRate) and the observed rate a replica reported there, and whether
// a comparison was made at all. As GPSErrorPct, false is NOT a mismatch: it
// is no evidence either way.
func (r LineRule) ErrorPct(m Model, k, kvMaxTokens, kvPerRequest, observed float64) (float64, bool) {
	if !(observed > 0) || !(k >= DefaultGPSMinKForVerification) {
		return 0, false
	}
	predicted := r.TokenRate(m, k, kvMaxTokens, kvPerRequest)
	if !(predicted > 0) {
		return 0, false
	}
	if r.Signed {
		return 100 * (predicted - observed) / observed, true
	}
	return math.Abs(predicted-observed) / observed * 100, true
}

// LinePast reports an error (ErrorPct) past DefaultGPSMismatchThresholdPct,
// by its size. A NaN error, which an infinite observed rate gives, is past:
// that is the analyzers' reading, and the planner's window never compares
// such a row.
func LinePast(errPct float64) bool {
	return !(math.Abs(errPct) <= DefaultGPSMismatchThresholdPct)
}
