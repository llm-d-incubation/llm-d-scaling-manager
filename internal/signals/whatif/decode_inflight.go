package whatif

import (
	"math"
	"sort"
)

// The decode tail from the measured in-flight state (C29;
// docs/plans/engine/model-port-1208.md, component 4): the next control
// cycle's decode forecast starts from the requests already running, not from
// an empty pod at the asked mix.
//
// A tagged request decoding over [s0, s0 + L) shares each step with
//
//   - survivors: Running sequences a pod (the num_requests_running gauge),
//     each holding Context KV tokens (KV tokens in use over running), whose
//     remaining output follows the survivor law (SurvivorLaw, from the
//     generation-tokens histogram, residence weighted, age uniform);
//   - arrivals: Poisson at the admitted rate from now, at the asked mix.
//
// Its lifetime-mean step time is Normal with mean a + w_i + the two loads'
// means and variance their variances (each load is a Poisson sum of
// overlaps); R_q is the q-quantile of the mixture over the asked requests,
// over its mean. As s0 grows past the survivors' lifetimes, or with no
// survivors, it is the steady C26 tail, so a sizing question at a new steady
// load gets the steady answer; only a forecast from a measured state moves.

// DecodeStepLaw is the decode step's time, T = Fixed + sum over running
// sequences of (PerSeq + PerToken x context), seconds.
type DecodeStepLaw struct {
	Fixed, PerSeq, PerToken float64
}

// InflightRequest is one request of the asked mix: its prompt and output
// tokens and its decode start, seconds from now.
type InflightRequest struct {
	Prompt, Output, DecodeStart float64
}

// InflightState is a pod's measured in-flight population.
type InflightState struct {
	// Running is the mean running sequences a pod over the window.
	Running float64
	// Context is the mean KV tokens of a running sequence.
	Context float64
	// Remaining and Weights are the survivor law (SurvivorLaw): a
	// survivor's remaining output in units of steps, and its probability.
	Remaining, Weights []float64
}

// The sizes the reference integrates the tail at: tagged requests read at
// most, arrivals read at most, and the time grid over a lifetime.
const (
	inflightTagged   = 120
	inflightArrivals = 200
	inflightGrid     = 200
)

// InflightAdmitted is the rate the pod admits of lamPod and the steady step
// time there: the asked rate where the pod holds it (the step's load share at
// most 0.95, and with seqCap above 0 at most seqCap running), else the
// largest rate that does, by bisection.
func InflightAdmitted(mix []InflightRequest, lamPod float64, law DecodeStepLaw, seqCap float64) (rate, step float64) {
	var ewo, wbar, eo float64
	for _, r := range mix {
		w := law.PerSeq + law.PerToken*(r.Prompt+r.Output/2)
		ewo += w * r.Output
		wbar += w
		eo += r.Output
	}
	n := float64(len(mix))
	ewo, wbar, eo = ewo/n, wbar/n, eo/n
	stepAt := func(lam float64) float64 { return (law.Fixed + wbar) / (1 - lam*ewo) }
	ok := func(lam float64) bool {
		return lam*ewo <= 0.95 && (seqCap <= 0 || lam*eo*stepAt(lam) <= seqCap)
	}
	if ok(lamPod) {
		return lamPod, stepAt(lamPod)
	}
	lo, hi := 0.0, lamPod
	for range 80 {
		mid := 0.5 * (lo + hi)
		if ok(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo, stepAt(lo)
}

// linspaceIndex is numpy's linspace(0, n-1, k).astype(int): k indices
// spread over [0, n).
func linspaceIndex(n, k int) []int {
	out := make([]int, k)
	step := float64(n-1) / float64(k-1)
	for i := range out {
		out[i] = int(float64(i) * step)
	}
	out[k-1] = n - 1
	return out
}

// InflightTail is R_90 and R_95 of the per-request TPOT of mix at lamPod a
// pod, from state. seqCap caps the running sequences (0 for none).
func InflightTail(mix []InflightRequest, lamPod float64, law DecodeStepLaw, seqCap float64, state InflightState) (r90, r95 float64) {
	n := len(mix)
	if n == 0 {
		return math.NaN(), math.NaN()
	}
	lam, step := InflightAdmitted(mix, lamPod, law, seqCap)
	w := make([]float64, n)
	life := make([]float64, n)
	for i, r := range mix {
		w[i] = law.PerSeq + law.PerToken*(r.Prompt+r.Output/2)
		life[i] = r.Output * step
	}
	var js []int
	if n <= inflightArrivals {
		js = make([]int, n)
		for i := range js {
			js[i] = i
		}
	} else {
		js = linspaceIndex(n, inflightArrivals)
	}
	wj, sj := make([]float64, len(js)), make([]float64, len(js))
	sMax := math.Inf(-1)
	for x, j := range js {
		wj[x], sj[x] = w[j], life[j]
		sMax = max(sMax, life[j])
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return mix[order[a]].Output < mix[order[b]].Output })
	tagged := order
	if n > inflightTagged {
		tagged = make([]int, inflightTagged)
		for x, k := range linspaceIndex(n, inflightTagged) {
			tagged[x] = order[k]
		}
	}
	w0 := law.PerSeq + law.PerToken*state.Context
	survivors := state.Running > 0 && len(state.Remaining) > 0
	mu, sd := make([]float64, len(tagged)), make([]float64, len(tagged))
	ovSum, ov2Sum := make([]float64, len(sj)), make([]float64, len(sj))
	sdMax := 0.0
	for x, i := range tagged {
		L, s0 := life[i], max(mix[i].DecodeStart, 0)
		e0 := s0 + L
		u0 := max(0, s0-sMax)
		du := (e0 - u0) / float64(inflightGrid-1)
		gridStep := (u0 + du) - u0
		clear(ovSum)
		clear(ov2Sum)
		for g := range inflightGrid {
			u := float64(g)*du + u0
			if g == inflightGrid-1 {
				u = e0
			}
			for j, s := range sj {
				ov := max(min(u+s, e0)-max(u, s0), 0)
				ovSum[j] += ov * wj[j]
				ov2Sum[j] += ov * ov * wj[j] * wj[j]
			}
		}
		var mArr, vArr float64
		for j := range sj {
			mArr += ovSum[j] * gridStep
			vArr += ov2Sum[j] * gridStep
		}
		mArr = lam * mArr / float64(len(sj)) / L
		vArr = lam * vArr / float64(len(sj)) / (L * L)
		var mS, vS float64
		if survivors {
			var d1, d2 float64
			for k, rem := range state.Remaining {
				ls := min(max(min(rem*step, e0)-s0, 0), L)
				d1 += state.Weights[k] * ls
				d2 += state.Weights[k] * ls * ls
			}
			mS = state.Running * w0 * d1 / L
			vS = state.Running * w0 * w0 * d2 / (L * L)
		}
		mu[x] = law.Fixed + w[i] + mArr + mS
		sd[x] = math.Sqrt(max(vArr+vS, 1e-30))
		sdMax = max(sdMax, sd[x])
	}
	mean, muMin, muMax := 0.0, math.Inf(1), math.Inf(-1)
	for _, m := range mu {
		mean += m
		muMin, muMax = min(muMin, m), max(muMax, m)
	}
	mean /= float64(len(mu))
	quantile := func(q float64) float64 {
		lo, hi := muMin-10*sdMax, muMax+10*sdMax
		for range 80 {
			mid := 0.5 * (lo + hi)
			p := 0.0
			for x := range mu {
				p += normalCDF((mid - mu[x]) / sd[x])
			}
			if p/float64(len(mu)) >= q {
				hi = mid
			} else {
				lo = mid
			}
		}
		return hi
	}
	return quantile(0.9) / mean, quantile(0.95) / mean
}

// SurvivorLaw is the in-flight population's remaining-output law from one
// window of the generation-tokens histogram: edges the buckets' upper edges
// (the last may be +Inf), cumulative the counts at or below each. A request
// in flight is found with probability proportional to its length, and its
// remaining output is uniform over it, so each bucket (read at its geometric
// mid-point, the first and the open last at half their top) is weighted by
// count times length and spread over 20 equal age slices. remaining is in
// output tokens; ok is false where the histogram is empty.
func SurvivorLaw(edges, cumulative []float64) (remaining, weights []float64, ok bool) {
	nb := len(edges)
	if nb == 0 || len(cumulative) != nb {
		return nil, nil, false
	}
	acc := make([]float64, nb)
	run := math.Inf(-1)
	for i, c := range cumulative {
		run = max(run, c)
		acc[i] = run
	}
	if !(acc[nb-1] > 0) {
		return nil, nil, false
	}
	mid := make([]float64, nb)
	wgt := make([]float64, nb)
	total := 0.0
	prev := 0.0
	for i := range edges {
		lo := 0.0
		if i > 0 {
			lo = edges[i-1]
		}
		hi := edges[i]
		if math.IsInf(hi, 1) {
			if nb < 2 {
				return nil, nil, false
			}
			hi = 2 * edges[nb-2]
		}
		if lo > 0 {
			mid[i] = math.Sqrt(max(lo, 1e-9) * hi)
		} else {
			mid[i] = hi / 2
		}
		wgt[i] = (acc[i] - prev) * mid[i]
		prev = acc[i]
		total += wgt[i]
	}
	if !(total > 0) {
		return nil, nil, false
	}
	const slices = 20
	remaining = make([]float64, 0, nb*slices)
	weights = make([]float64, 0, nb*slices)
	for i := range mid {
		for s := range slices {
			remaining = append(remaining, mid[i]*((float64(s)+0.5)/slices))
			weights = append(weights, wgt[i]/total/slices)
		}
	}
	return remaining, weights, true
}
