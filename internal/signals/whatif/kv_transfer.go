package whatif

import (
	"fmt"
	"math"
	"slices"
)

// The KV transfer bandwidth as a resource of the shared knee
// (docs/proposals/shared-knee.md, "4. KV transfer bandwidth"). A P/D decode
// pod pulls each prompt's KV from prefill over its connector (NIXL), so the
// link limits the requests a second a decode pod can take: the bytes a
// second the link carries before its time per byte rises, over the bytes a
// request moves.
//
// No vLLM series states a link's bandwidth, so the capacity is learned from
// the fleet's own readings, never a lab figure (the lab's network and a
// client's differ):
//
//   - measured: the loads in flight
//     (vllm:num_requests_kv_fetch_by_stage{stage="in_progress"}) standing while
//     the bytes a second stop rising: the plateau (TransferPlateau). Where
//     --max-num-inflight-kv-loads is set and the loads stand at it, the
//     plateau is that stated cap, not the link;
//   - the onset: where the time per byte rises with the bytes a second
//     (OnsetOf, Use = bytes/s, Cost = seconds per byte), or, where the node's
//     port counters are read, the port's transmit wait per byte;
//   - a lower bound otherwise: the most bytes a second a pod carried, held by
//     the caller's window (KVTransferInputs.Held), and never the knee.
//
// NIXL's transfer seconds a second are not a utilization: transfer handles
// overlap, so they exceed one a second on a busy pod. Over the bytes they
// are the time per byte, which is what the onset reads.

// UnitBytesPerSecond is the unit of the KV transfer row.
const UnitBytesPerSecond = "bytes/s"

// The sources of a KV bytes-per-token figure (BytesPerToken.Source).
const (
	// BytesPerTokenCounters is the bytes moved over the tokens moved, read
	// from the engine's own counters.
	BytesPerTokenCounters = "counters"
	// BytesPerTokenEngine is the engine's stated figure (KVBytesPrior).
	BytesPerTokenEngine = "engine"
	// BytesPerTokenModelConfig is the model configuration's formula
	// (capacity.ModelConfig.KVBytesPerToken), the fallback: it misses a
	// sparse-attention indexer cache, fp8 scales and draft-model layers.
	BytesPerTokenModelConfig = "model config"
)

// KVBytesPrior is the engine's own figure for the bytes one KV token takes:
// the CPU tier's bytes over its tokens (vllm:kv_offload_config_info,
// cpu_kv_cache_size_bytes / cpu_kv_cache_size_tokens), or the GPU pool's
// bytes over kv_cache_size_tokens.
type KVBytesPrior struct {
	Bytes, Tokens float64
}

// perToken is the prior's bytes a token, NaN where p is nil or either
// figure is not a finite positive number.
func (p *KVBytesPrior) perToken() float64 {
	if p == nil || !(p.Bytes > 0) || !(p.Tokens > 0) || !Finite(p.Bytes) || !Finite(p.Tokens) {
		return math.NaN()
	}
	return p.Bytes / p.Tokens
}

// BytesPerToken is a KV bytes-per-token figure and where it came from:
// Value NaN and Source "" where none was found.
type BytesPerToken struct {
	Value  float64
	Source string
}

// KVBytesPerToken is the bytes one moved KV token takes: the counters'
// figure (bytes moved over tokens moved) where it was read on at least
// OnsetMinPoints samples, else the engine's own figure (prior), else the
// model configuration's formula (fallback). A nil prior, or one that is not
// finite and positive, falls back; so does a fallback of zero or NaN, to
// none.
func KVBytesPerToken(counters float64, samples int, prior *KVBytesPrior, fallback float64) BytesPerToken {
	switch {
	case samples >= OnsetMinPoints && counters > 0 && Finite(counters):
		return BytesPerToken{Value: counters, Source: BytesPerTokenCounters}
	case Finite(prior.perToken()):
		return BytesPerToken{Value: prior.perToken(), Source: BytesPerTokenEngine}
	case fallback > 0 && Finite(fallback):
		return BytesPerToken{Value: fallback, Source: BytesPerTokenModelConfig}
	}
	return BytesPerToken{Value: math.NaN()}
}

// TransferPoint is one pod's KV transfer in one cycle. A figure that was not
// read is NaN.
type TransferPoint struct {
	// BytesPerSecond is the bytes the pod moved a second (on P/D, NIXL on
	// decode, which pulls) and SecondsPerSecond the transfer seconds a second
	// they took (vllm:nixl_xfer_time_seconds); their ratio is the time per
	// byte.
	BytesPerSecond, SecondsPerSecond float64
	// TokensPerSecond is the prompt tokens a second the pod took over the
	// transfer (vllm:prompt_tokens_by_source{source="external_kv_transfer"}).
	TokensPerSecond float64
	// Rate is the requests the pod completed a second.
	Rate float64
	// InFlight is the mean loads in flight over the minute
	// (vllm:num_requests_kv_fetch_by_stage{stage="in_progress"}).
	InFlight float64
	// PortWaitPerSecond and PortBytesPerSecond are the pod's node port's
	// transmit wait and bytes a second (node_infiniband_port_transmit_wait_total,
	// node_infiniband_port_data_transmitted_bytes_total); their ratio is the
	// congestion cost per byte.
	PortWaitPerSecond, PortBytesPerSecond float64
}

// NotReadTransferPoint is a point with nothing read, for a caller to fill.
func NotReadTransferPoint() TransferPoint {
	nan := math.NaN()
	return TransferPoint{BytesPerSecond: nan, SecondsPerSecond: nan, TokensPerSecond: nan, Rate: nan,
		InFlight: nan, PortWaitPerSecond: nan, PortBytesPerSecond: nan}
}

// KVTransferInputs is what the transfer row is read from.
type KVTransferInputs struct {
	// Points are the pods' readings, one per pod a cycle.
	Points []TransferPoint
	// Held is the transfer-capacity window's figure, bytes a second a pod:
	// the most a pod carried, a lower bound; 0 or NaN for none.
	Held float64
	// InflightCap is the engine's --max-num-inflight-kv-loads, 0 unset.
	InflightCap int
	// PortRate is the pod's node port's stated rate in bytes a second
	// (node_infiniband_rate_bytes_per_second), NaN or 0 where not read.
	PortRate float64
	// Prior is the engine's own bytes a token, nil where not read; Fallback
	// the model configuration's, 0 or NaN for none (KVBytesPerToken).
	Prior    *KVBytesPrior
	Fallback float64
}

// The costs the onset is read on (KVTransfer.OnsetCost).
const (
	OnsetCostSecondsPerByte  = "transfer seconds per byte"
	OnsetCostPortWaitPerByte = "port transmit wait per byte"
)

// KVTransfer is the transfer resource as read from KVTransferInputs.
type KVTransfer struct {
	// BytesPerToken is the bytes a moved token takes, and TokensPerRequest
	// the tokens a request moved (NaN where the tokens were not read).
	BytesPerToken    BytesPerToken
	TokensPerRequest float64
	// BytesPerRequest is the bytes a request moved as read, the counters'
	// bytes over the requests, NaN with none.
	BytesPerRequest float64
	// Onset is where the cost per byte (OnsetCost) starts rising with the
	// bytes a second.
	Onset     Onset
	OnsetCost string
	// Plateau is the bytes a second at which the loads in flight stood while
	// the bytes stopped rising: measured, stated where it stood at the
	// engine's cap, not seen otherwise (TransferPlateau).
	Plateau Limit
	// Full is the capacity: the port's stated rate, else the measured
	// plateau, else the lower bound.
	Full Limit
	// Limit is the bandwidth the knee is taken at: the onset where reached,
	// held to a lower plateau; else the plateau; else the lower bound, the
	// most a pod carried.
	Limit Limit
	// Points is how many points were read.
	Points int
}

// KVTransferOf reads the transfer resource from in.
func KVTransferOf(in KVTransferInputs) KVTransfer {
	out := KVTransfer{TokensPerRequest: math.NaN(), BytesPerRequest: math.NaN()}
	var bytes, tokens, tokenBytes, rate, rateBytes float64
	tokenSamples := 0
	most := math.NaN()
	var seconds, waits []UsePoint
	for _, p := range in.Points {
		if !(p.BytesPerSecond >= 0) || !Finite(p.BytesPerSecond) {
			continue
		}
		out.Points++
		if !(most >= p.BytesPerSecond) {
			most = p.BytesPerSecond
		}
		bytes += p.BytesPerSecond
		if p.TokensPerSecond > 0 && Finite(p.TokensPerSecond) {
			tokens += p.TokensPerSecond
			tokenBytes += p.BytesPerSecond
			tokenSamples++
		}
		if p.Rate > 0 && Finite(p.Rate) {
			rate += p.Rate
			rateBytes += p.BytesPerSecond
		}
		if p.BytesPerSecond > 0 && p.SecondsPerSecond >= 0 && Finite(p.SecondsPerSecond) {
			seconds = append(seconds, UsePoint{Use: p.BytesPerSecond, Rate: p.Rate, Cost: p.SecondsPerSecond / p.BytesPerSecond})
		}
		if p.PortBytesPerSecond > 0 && Finite(p.PortBytesPerSecond) && p.PortWaitPerSecond >= 0 && Finite(p.PortWaitPerSecond) {
			waits = append(waits, UsePoint{Use: p.BytesPerSecond, Rate: p.Rate, Cost: p.PortWaitPerSecond / p.PortBytesPerSecond})
		}
	}
	counters := math.NaN()
	if tokens > 0 {
		counters = tokenBytes / tokens
	}
	out.BytesPerToken = KVBytesPerToken(counters, tokenSamples, in.Prior, in.Fallback)
	if tokens > 0 && rate > 0 {
		// Over the points that read both, so a pod that read one and not
		// the other does not tilt the ratio.
		var tk, rq float64
		for _, p := range in.Points {
			if p.TokensPerSecond > 0 && Finite(p.TokensPerSecond) && p.Rate > 0 && Finite(p.Rate) && p.BytesPerSecond >= 0 {
				tk += p.TokensPerSecond
				rq += p.Rate
			}
		}
		if rq > 0 && tk > 0 {
			out.TokensPerRequest = tk / rq
		}
	}
	if rate > 0 {
		out.BytesPerRequest = rateBytes / rate
	}
	// The port's wait is the congestion cost where enough of it was read:
	// it counts the link's own stalls, the transfer time a pod's handles.
	out.Onset, out.OnsetCost = OnsetOf(seconds), OnsetCostSecondsPerByte
	if len(waits) >= 2*OnsetMinPoints {
		out.Onset, out.OnsetCost = OnsetOf(waits), OnsetCostPortWaitPerByte
	}
	out.Plateau = TransferPlateau(in.Points, in.InflightCap)

	lower := NotSeen(BoundKVTransfer)
	if held := max(nanToZero(in.Held), nanToZero(most)); held > 0 {
		lower = Limit{By: BoundKVTransfer, Value: held, Source: LimitLowerBound}
	}
	switch {
	case in.PortRate > 0 && Finite(in.PortRate):
		out.Full = Limit{By: BoundKVTransfer, Value: in.PortRate, Source: LimitStated}
	case out.Plateau.seen():
		out.Full = out.Plateau
	default:
		out.Full = lower
	}
	switch {
	case out.Onset.Reached:
		out.Limit = Limit{By: BoundKVTransfer, Value: out.Onset.Value, Source: LimitMeasured}
		if out.Plateau.seen() && out.Plateau.Value < out.Limit.Value {
			out.Limit = out.Plateau
		}
	case out.Plateau.seen():
		out.Limit = out.Plateau
	default:
		out.Limit = lower
	}
	return out
}

// nanToZero is v, or 0 where v is NaN or negative.
func nanToZero(v float64) float64 {
	if !(v > 0) || math.IsInf(v, 1) {
		return 0
	}
	return v
}

// TransferPlateau is the bytes a second at which a pod's loads in flight
// stood while its bytes a second stopped rising. The loads' residence per
// byte, InFlight / BytesPerSecond, is flat while the link keeps up (Little's
// law: the loads in flight grow with the bytes) and rises once the bytes
// stop; its onset (OnsetOf) is where the loads start standing. Past it, the
// upper half of the points by loads in flight must hold more loads than the
// lower half (by OnsetRise) while carrying no more bytes (within OnsetRise):
// a rise of the time per byte alone, the bytes still rising, is the onset's,
// not a plateau. The plateau is then the median bytes a second past the
// onset, measured; stated, the engine's cap, where inflightCap is set and
// the upper half stands within OnsetRise of it (the cap holds the loads, so
// they need not rise there). Not seen otherwise.
func TransferPlateau(points []TransferPoint, inflightCap int) Limit {
	var ps []TransferPoint
	var use []UsePoint
	for _, p := range points {
		if p.BytesPerSecond > 0 && Finite(p.BytesPerSecond) && p.InFlight >= 0 && Finite(p.InFlight) {
			ps = append(ps, p)
			use = append(use, UsePoint{Use: p.InFlight, Rate: p.Rate, Cost: p.InFlight / p.BytesPerSecond})
		}
	}
	o := OnsetOf(use)
	if !o.Reached {
		return NotSeen(BoundKVTransfer)
	}
	var past []TransferPoint
	for _, p := range ps {
		if p.InFlight >= o.Value {
			past = append(past, p)
		}
	}
	if len(past) < OnsetMinPoints {
		return NotSeen(BoundKVTransfer)
	}
	slices.SortStableFunc(past, func(a, b TransferPoint) int {
		switch {
		case a.InFlight < b.InFlight:
			return -1
		case a.InFlight > b.InFlight:
			return 1
		}
		return 0
	})
	half := len(past) / 2
	field := func(ps []TransferPoint, f func(TransferPoint) float64) float64 {
		v := make([]float64, len(ps))
		for i, p := range ps {
			v[i] = f(p)
		}
		return median(v)
	}
	inFlight := func(p TransferPoint) float64 { return p.InFlight }
	bytesOf := func(p TransferPoint) float64 { return p.BytesPerSecond }
	loLoads, hiLoads := field(past[:half], inFlight), field(past[half:], inFlight)
	loBytes, hiBytes := field(past[:half], bytesOf), field(past[half:], bytesOf)
	// At the engine's cap the loads stand without rising further: the
	// cap holds them, so the rise is not asked of them there.
	atCap := inflightCap > 0 && hiLoads >= float64(inflightCap)*(1-OnsetRise)
	if !(hiBytes <= loBytes*(1+OnsetRise)) || !(atCap || hiLoads > loLoads*(1+OnsetRise)) {
		return NotSeen(BoundKVTransfer)
	}
	out := Limit{By: BoundKVTransfer, Value: field(past, bytesOf), Source: LimitMeasured}
	if atCap {
		out.Source = LimitStated
	}
	return out
}

// PerRequest is the bytes a request moves at tokensPerRequest tokens moved
// a request: BytesPerToken x tokensPerRequest, where both are known; with
// tokensPerRequest NaN, the measured mix's; else the bytes a request moved
// as read. NaN where none is known.
func (t KVTransfer) PerRequest(tokensPerRequest float64) float64 {
	if !Finite(tokensPerRequest) {
		tokensPerRequest = t.TokensPerRequest
	}
	if Finite(t.BytesPerToken.Value) && tokensPerRequest > 0 && Finite(tokensPerRequest) {
		return t.BytesPerToken.Value * tokensPerRequest
	}
	if t.BytesPerRequest > 0 && Finite(t.BytesPerRequest) {
		return t.BytesPerRequest
	}
	return math.NaN()
}

// RowAt is the transfer's resource row for a pod at fleetRate requests a
// second over replicas pods, each moving tokensPerRequest tokens a request
// (NaN: the mix read). knee_x = Limit / (bytes per token x tokens moved per
// request): measured where the onset or the plateau was read, a lower bound
// otherwise, so a fleet that never saturated reports "at least" and never
// sets the knee (KneeOfResources). A fleetRate that is NaN, or replicas
// under one, prices no use. The row's Onset is Limit, the bandwidth the knee
// is taken at.
func (t KVTransfer) RowAt(fleetRate float64, replicas int, tokensPerRequest float64) ResourceRow {
	fit := UseFit{Points: t.Points}
	if per := t.PerRequest(tokensPerRequest); per > 0 && Finite(per) {
		fit.PerRate, fit.OK = per, true
	}
	use := math.NaN()
	if fit.OK && replicas >= 1 && fleetRate >= 0 && Finite(fleetRate) {
		use = fit.At(fleetRate / float64(replicas))
	}
	return NewResourceRow(ComponentEngine, BoundKVTransfer, UnitBytesPerSecond, use, t.Full, t.Limit, fit, t.basis(fit))
}

// basis is the row's Basis in words.
func (t KVTransfer) basis(fit UseFit) string {
	limit := "not seen"
	switch {
	case !t.Limit.seen():
	case t.Onset.Reached && t.Limit.Source == LimitMeasured:
		limit = fmt.Sprintf("onset of the %s at %.4g bytes/s", t.OnsetCost, t.Limit.Value)
	case t.Limit.Source == LimitStated:
		limit = fmt.Sprintf("loads in flight standing at the engine's cap at %.4g bytes/s", t.Limit.Value)
	case t.Limit.Source == LimitMeasured:
		limit = fmt.Sprintf("loads in flight standing at %.4g bytes/s", t.Limit.Value)
	default:
		limit = fmt.Sprintf("at least %.4g bytes/s, the most a pod carried", t.Limit.Value)
	}
	per := "no bytes per request"
	if fit.OK {
		per = fmt.Sprintf("%.4g bytes a request (%s bytes a token)", fit.PerRate, orNone(t.BytesPerToken.Source))
	}
	return fmt.Sprintf("kv transfer: %s; %s; %d points", limit, per, t.Points)
}

// orNone is s, or "no" for an empty s.
func orNone(s string) string {
	if s == "" {
		return "no"
	}
	return s
}

// KVTransferFloor is the transfer knee a controller may floor its count on:
// FloorOf the row's knee, so a lower bound read while the link never
// saturated (the most a pod carried) never floors it, and a rising rate that
// never saturates never ratchets the fleet up.
func KVTransferFloor(row ResourceRow) Least {
	return FloorOf(row.Knee)
}

// Model is the transfer as a ResourceModel (resource.go), so it joins the
// pod resource rows the shared knee is taken over (RowsAt, FleetKneeOf):
// the use is the bytes a request moved times a pod's request rate (Base 0,
// RowAt's fit), the full capacity and the onset the transfer's own. The
// tokens a request moves are the ones the transfer read; a caller pricing
// another mix calls RowAt.
func (t KVTransfer) Model() ResourceModel {
	fit := UseFit{Points: t.Points}
	if per := t.PerRequest(math.NaN()); per > 0 && Finite(per) {
		fit.PerRate, fit.OK = per, true
	}
	return ResourceModel{Component: ComponentEngine, Resource: BoundKVTransfer, Unit: UnitBytesPerSecond,
		Full: t.Full, Onset: t.Limit, Fit: fit, Now: math.NaN(), NowRate: math.NaN(), Basis: t.basis(fit)}
}
