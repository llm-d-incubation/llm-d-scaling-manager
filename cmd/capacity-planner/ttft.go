package main

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The TTFT half of both questions (docs/proposals/slo-capacity-planner.md,
// "Recording mode, as built"): the fleet is read from the replayed state, by
// the rules the SLO analyzer's shadow pricing follows
// (docs/proposals/slo-tiers.md, "S1 decisions"), and priced by P3
// (internal/signals/whatif, TTFTAt and RateForTTFT). The CLI prices one P/D
// fleet. Aggregated TTFT and per-bucket answers are the planner's M1, and are
// refused.
//
// Every assumed input is named twice: in the flags, and in the words of the
// fleet's assumed list, which the text prints and the JSON carries.

// The words the JSON and the text name a source or a role by.
const (
	sourceLearned    = "learned"
	sideDecodeEngine = "decode engine"
	rolePrefill      = "prefill"
)

// sourceEngineTiming is an a P1 fitted from the engine's prefill timing.
const sourceEngineTiming = "learned from engine prefill timing"

// sourceRouterAtFleet is an R_q the router measured at the fleet that ran
// in a day plan's bucket (whatifapi.Knobs.TPOTRatioAnchor).
const sourceRouterAtFleet = "router, at the fleet that ran"

// The flags S1 raises beside P3's, under S1's names.
const (
	// assumedPoisson is Poisson arrivals: P3 has no flag for them.
	assumedPoisson whatif.Flag = "AssumedPoissonArrivals"
	// promptSpreadAbovePeak is a cv above whatif.PromptCVPeak for the percentile: the
	// prompt's own tail shrinks as cv rises from there, so a larger cv can
	// price a shorter floor and a higher rate.
	promptSpreadAbovePeak whatif.Flag = "PromptSpreadAbovePeak"
	// routingBound is one pod taking at least whatif.RoutingBoundShare of the work,
	// sustained: more pods would mostly sit idle behind the router. Priced at
	// that f.
	routingBound whatif.Flag = "RoutingBound"
	// imbalanceNotSustained is an f at whatif.RoutingBoundShare of the pods that has
	// not held over the whole window: chance alone can read that at two pods.
	// Priced at it, the side that asks for more replicas.
	imbalanceNotSustained whatif.Flag = "ImbalanceNotSustained"
)

// The flags the CLI alone raises.
const (
	// assumedArrivalCV2 is a Ca^2 --arrival-cv2 supplied.
	assumedArrivalCV2 whatif.Flag = "AssumedArrivalCV2"
	// decodeQueueUnread is a decode side priced from the decode engine's
	// measured TTFT whose rows do not say why requests wait (no capacity
	// series): a figure read while decode queued is not caught there, and
	// held at every rate it is the floor (whatif.DecodeTTFTUnderLoad).
	decodeQueueUnread whatif.Flag = "DecodeQueueUnread"
	// flowControlThresholdsAssumed is flow control on with the router's
	// thresholds read from nothing: no gate in the recording and no
	// --router-config, a read that failed, or no utilization detector on the
	// prefill stage. Priced at the router's defaults.
	flowControlThresholdsAssumed whatif.Flag = "FlowControlThresholdsAssumed"
)

// outputSpreadUnreadWords is whatif.OutputSpreadUnread in words, on the assumed
// row and the flags line. The limit is shape.WithOutputDispersion's, at IL = 2 OL.
const outputSpreadUnreadWords = "no output-length histogram: KVreq is ILeff + OL/2, which over-promises by 7-44% on a real spread"

// The closing note's measured halves. The figures are the frozen P2 table's
// (TestTTFTFrozen_TheNotesFigures, learnreplay).
const (
	ttftNoteOpen     = "TTFT is not a bound, and is validated only where its figure says so: "
	ttftNoteAssumed  = "at the assumed prompt cv %s it read 1.2x to 4.1x the router's percentile on the P2 recordings; at the sent spread (cv 0.06) up to 33%% under it."
	ttftNoteMeasured = "at the sent spread (cv 0.06) it read up to 33% under the router's percentile on the P2 recordings."
	// ttftNoteArrivals stands for both: the P2 table was read at Poisson arrivals.
	ttftNoteArrivals = "the P2 recordings never checked it at a stated Ca^2; the measured envelope did only where a figure reads validated."
	// ttftNoteBurst follows it at a stated Ca^2 above 1: the burst rule reads
	// high at light load (whatif's ttft_ps.go; one pod, Ca^2 4, cv 0.058).
	ttftNoteBurst = " Above Ca^2 1 it reads high at light load: on one pod at Ca^2 4 its p95 read +118% at utilization 0.3 and +10% at 0.85 against a simulation."
)

// assumedA is a --assume-a supplied: P3 has no flag for it, as S1 has no
// assumption for a.
const assumedA whatif.Flag = "AssumedA"

// aFromEngineTiming is an a P1 fitted from the engine's own prefill timing,
// a fleet too busy for low-load minutes (prefill.ASourceEngineTiming).
const aFromEngineTiming whatif.Flag = "AFromEngineTiming"

// vpFromEarlierInWindow is a V_P whose peak under a queue was read earlier in
// the recording than the 6 hours of samples the controller keeps
// (prefill.Estimate.VPLearnedAt; saturation.SwitchPrefillVPWindowBest).
const vpFromEarlierInWindow whatif.Flag = "VPFromEarlierInWindow"

// hoursWords is d in hours to one decimal, "0.5 h".
func hoursWords(d time.Duration) string {
	return fmt.Sprintf("%.1f h", d.Hours())
}

// vpAtServedWork is a V_P raised for the TTFT with a knee floored at the
// served work (atServedWork, saturation.SwitchPrefillVPAtServedWork): the
// TTFT is priced from the V_P that knee implies, still a lower bound.
const vpAtServedWork whatif.Flag = "VPAtServedWork"

// psByEngine prices the prefill queue as processor sharing where the prefill
// engine's flags say it shares its steps (slo.SwitchTTFTPSByEngine). The
// discipline is the engine's, so it is read from the engine alone and does
// not move with the prompt a step asks: chunked prefill (vLLM V1's default,
// or the flag) with --max-num-seqs above 1 interleaves a long prompt, chunk by
// chunk, with the short ones. The step budget is a sanity check only:
// --max-num-batched-tokens, where read, at least the mean computed prompt the
// variant's pods were measured at (learnreplay.PrefillState.PromptTokens),
// not the prompt priced. The pod runs max_num_seqs prompts a data-parallel
// rank (whatif.QueueChoice.Slots); past them on the busiest pod whatif falls
// back to the larger of the two queues (PSSlotsExceeded). The choice is a
// named model (whatif.QueueModel) with its reason, which the assumed line
// gives, for issue #387 to choose among by fit. A pod is one
// processor-sharing stage, as before: the planner's own time and utilization
// are the pod's, and the ranks enter as its slots.
func (pf *pricedFleet) psByEngine(st *learnreplay.State, ps *learnreplay.PrefillState) {
	p := &pf.fleet.Prefill
	params := variantParams(st, ps.Variant)
	ranks := 1
	for _, vs := range st.Variants {
		if vs.Variant == ps.Variant {
			ranks = max(vs.Ranks, 1)
		}
	}
	k := params.ExplicitMaxNumSeqs()
	var budget int64
	if params != nil {
		budget = params.MaxNumBatchedTokens
	}
	measured := ps.PromptTokens
	switch {
	case params == nil || k < 2:
		pf.assume("prefill queue model by the spread rule (engine config: --max-num-seqs not read, or 1)")
		return
	case !params.ChunkedPrefillEnabled:
		pf.assume("prefill queue model by the spread rule (engine config: no chunked prefill)")
		return
	case budget > 0 && measured > 0 && float64(budget) < measured:
		pf.assume("prefill queue model by the spread rule (engine config: a step of %d tokens is under the mean computed prompt measured, %s)",
			budget, num(round(measured)))
		return
	}
	reason := fmt.Sprintf("engine config: chunked prefill, max-num-seqs %d on %d ranks", k, ranks)
	if budget > 0 {
		reason += fmt.Sprintf(", step budget %d tokens", budget)
	}
	p.Queue = whatif.QueueChoice{Model: whatif.QueueProcessorSharing, Slots: int(k) * ranks, Reason: reason}
	pf.flags = append(pf.flags, psByEngineFlag)
	pf.assume("prefill queue model %s (%s); first come past %d prompts on the busiest pod", p.Queue.Model, reason, p.Queue.Slots)
}

// psByEngineFlag is a prefill queue priced as processor sharing by the
// engine's arguments (psByEngine).
const psByEngineFlag whatif.Flag = "PSByEngineConfig"

// adaptedBandFloor is a decode line read over an ITL band whose floor the
// replay lowered to the fleet's fill (learnreplay.State.ITLBandFloor).
const adaptedBandFloor whatif.Flag = "AdaptedBandFloor"

// ttftQuestion is the TTFT a command was asked for.
type ttftQuestion struct {
	// q is the percentile in (0, 1), or 0 for the mean.
	q float64
	// seconds is the target, question 1 only.
	seconds float64
}

// label names the figure: "TTFT p90", or "mean TTFT".
func (t ttftQuestion) label() string {
	if t.q == 0 {
		return "mean TTFT"
	}
	// To a millionth of a percent: 0.57 * 100 is 56.99999999999999.
	return "TTFT p" + strconv.FormatFloat(math.Round(1e8*t.q)/1e6, 'f', -1, 64)
}

// routerWaitGivesWay turns *inPrefill off when --price-router-wait is set and
// --router-wait-in-prefill is not: the latter is on by default
// (plannerRouterWaitInPrefill), and asking for router v0.11.0's gate
// stage is asking for the other router's model, not for both. Set together,
// the two stay on and are refused ("set one"). answer and backtest call it
// once their flags are parsed.
func routerWaitGivesWay(set map[string]bool, priceRouterWait bool, inPrefill *bool) {
	if priceRouterWait && !set["router-wait-in-prefill"] {
		*inPrefill = false
	}
}

// checkTTFT validates the TTFT flags both questions share. It changes no
// flag.
func (f *answerFlags) checkTTFT() error {
	switch {
	case f.set["input-bucket"]:
		return usagef("--input-bucket: per-bucket answers are not built (the planner's M1)")
	case f.set["assume-vp"] && !(f.assumeVP > 0 && finite(f.assumeVP)):
		return usagef("--assume-vp %g, want a finite throughput above 0, in prompt tokens per second", f.assumeVP)
	case f.set["assume-prompt-cv"] && !(f.assumePromptCV >= 0 && f.assumePromptCV <= whatif.PromptCVStop):
		return usagef("--assume-prompt-cv %g, want a cv from 0 to %g: past that the rate stops falling as the cv rises", f.assumePromptCV, whatif.PromptCVStop)
	case f.set["arrival-cv2"] && !(f.arrivalCV2 > 0 && finite(f.arrivalCV2)):
		return usagef("--arrival-cv2 %g, want a finite value above 0: P3 reads 0 as Poisson, not as evenly spaced arrivals", f.arrivalCV2)
	case f.set["assume-router-hop"] && f.assumeRouterHop < 0:
		return usagef("--assume-router-hop %s, want a duration of 0 or more", f.assumeRouterHop)
	case f.set["flow-control"] && f.flowControl != flowControlOn && f.flowControl != flowControlOff:
		return usagef("--flow-control %q, want on or off", f.flowControl)
	case f.set["assume-a"] && f.assumeA <= 0:
		return usagef("--assume-a %s, want a duration above 0", f.assumeA)
	case f.set["assume-transfer-base"] && f.assumeTransferBase < 0:
		return usagef("--assume-transfer-base %s, want a duration of 0 or more", f.assumeTransferBase)
	case f.prefill < 0:
		return usagef("--prefill %d, want 0 (the recorded count) or more", f.prefill)
	case f.set["prefill-running-cap"] && (f.prefillRunningCap < 0 || f.prefillRunningCap > whatif.MaxRunningCap):
		return usagef("--prefill-running-cap %d, want 0 (unknown) to %d", f.prefillRunningCap, whatif.MaxRunningCap)
	case f.priceRouterWait && f.routerWaitInPrefill:
		return usagef("--price-router-wait and --router-wait-in-prefill price the same wait two ways (router v0.11.0's gate, v1.0.0's): set one")
	case f.set["prefill-running-cap"] && !f.psOnsets:
		return usagef("--prefill-running-cap is read only with --ps-onsets")
	case f.checkRouterConfig() != nil:
		return f.router.err
	case f.ttftSizesDecode < 0:
		return usagef("--ttft-sizes-decode %s, want 0 (off) or a TTFT target above 0", f.ttftSizesDecode)
	case f.ttftSizesDecode > 0 && f.question != replicasQuestion:
		return usagef("--ttft-sizes-decode is read only by %s: it sizes the roles at its operating rate", replicasQuestion)
	case f.set["charge-decode-gate"] && f.chargeDecodeGate && f.question != rateQuestion:
		return usagef("--charge-decode-gate is read only by %s: %s prices TTFT at a rate, which the charge does not move", rateQuestion, f.question)
	case f.ttftFlagged() && f.set["headroom"] && f.question == replicasQuestion && !(f.headroom > 0 && f.headroom < 1):
		return usagef("--headroom %g, want a fraction of the knee in (0, 1): at the knee no TTFT exists", f.headroom)
	case f.ttftFlagged() && f.set["headroom"] && !(f.headroom > 0 && f.headroom <= 1):
		return usagef("--headroom %g, want a fraction of the knee in (0, 1]", f.headroom)
	}
	if f.e2e != "" {
		t, err := parseE2E(f.e2e)
		if err != nil {
			return err
		}
		f.e2eTarget = t
	}
	return nil
}

// ttftFlagged reports whether any flag asks about TTFT.
func (f *answerFlags) ttftFlagged() bool {
	return slices.ContainsFunc([]string{"ttft", "ttft-percentile", "assume-vp", "assume-a", "assume-prompt-cv", "arrival-cv2", "assume-router-hop",
		"assume-transfer-base", "prefill", "prefill-variant", "ttft-sizes-decode"},
		func(name string) bool { return f.set[name] })
}

// replicasTTFT reads question 2's TTFT flags, before any replay, so that a
// bad flag is refused at once: nil when none asks about TTFT, and q 0 with no
// --ttft-percentile, for policyPercentile to fill.
func (f *answerFlags) replicasTTFT() (*ttftQuestion, error) {
	if !f.ttftFlagged() {
		return nil, nil
	}
	if f.ttft != "" {
		return nil, usagef("--ttft is a target, for slo-to-rate; replicas-to-slo takes --ttft-percentile")
	}
	if f.ttftPercentile == "" {
		return &ttftQuestion{}, nil
	}
	q, err := parseTTFTPercent("--ttft-percentile", f.ttftPercentile)
	if err != nil {
		return nil, err
	}
	return &ttftQuestion{q: q}, nil
}

// policyPercentile sets a percentile not asked for to the policy's, else 90.
func (t *ttftQuestion) policyPercentile(st *learnreplay.State) {
	if t == nil || t.q != 0 {
		return
	}
	pct := config.DefaultTTFTPercentile
	if st.Policy != nil && st.Policy.SLO != nil && st.Policy.SLO.TTFT != nil {
		pct = st.Policy.SLO.TTFTPercentile()
	}
	t.q = float64(pct) / 100
}

// rateTTFT reads question 1's TTFT flags: --ttft, a mean or with @p and a
// percentile, or --ttft-percentile beside a plain target. Nil when none asks
// about TTFT.
func (f *answerFlags) rateTTFT() (*ttftQuestion, error) {
	if f.ttft == "" {
		if f.ttftFlagged() {
			return nil, usagef("--ttft-percentile, --assume-vp, --assume-a, --assume-prompt-cv, --arrival-cv2, --assume-router-hop, --prefill and --prefill-variant need a --ttft target on slo-to-rate")
		}
		return nil, nil
	}
	value, pct, hasPct := strings.Cut(f.ttft, "@")
	d, err := time.ParseDuration(value)
	if err != nil {
		return nil, usagef("--ttft %q: %v", f.ttft, err)
	}
	if d <= 0 {
		return nil, usagef("--ttft %q: want a target above 0", f.ttft)
	}
	t := &ttftQuestion{seconds: d.Seconds()}
	switch {
	case hasPct && f.ttftPercentile != "":
		return nil, usagef("--ttft %q and --ttft-percentile both name a percentile; give one", f.ttft)
	case hasPct && !strings.HasPrefix(pct, "p"):
		return nil, usagef("--ttft %q: a percentile is written @p90", f.ttft)
	case hasPct:
		t.q, err = parseTTFTPercent("--ttft", pct)
	case f.ttftPercentile != "":
		t.q, err = parseTTFTPercent("--ttft-percentile", f.ttftPercentile)
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// parseE2E reads --e2e as --ttft is read: a duration, and optionally "@p"
// and a percentile in percent; no percentile is the mean.
func parseE2E(s string) (whatif.E2ETarget, error) {
	value, pct, hasPct := strings.Cut(s, "@")
	d, err := time.ParseDuration(value)
	if err != nil {
		return whatif.E2ETarget{}, usagef("--e2e %q: %v", s, err)
	}
	if d <= 0 {
		return whatif.E2ETarget{}, usagef("--e2e %q: want a target above 0", s)
	}
	t := whatif.E2ETarget{Seconds: d.Seconds()}
	switch {
	case hasPct && !strings.HasPrefix(pct, "p"):
		return whatif.E2ETarget{}, usagef("--e2e %q: a percentile is written @p90", s)
	case hasPct:
		if t.Percentile, err = parseTTFTPercent("--e2e", pct); err != nil {
			return whatif.E2ETarget{}, err
		}
	}
	return t, nil
}

// parseTTFTPercent reads a TTFT percentile in percent, refusing one outside
// (0, 100) here: a question asked wrongly outranks what the recording says.
func parseTTFTPercent(flagName, s string) (float64, error) {
	q, err := parsePercent(s)
	if err != nil {
		return 0, usagef("%s %q: %v", flagName, s, err)
	}
	if !(q > 0 && q < 1) {
		return 0, usagef("%s %q: want a percentile above 0 and below 100", flagName, s)
	}
	return q, nil
}

// pricedFleet is one P/D fleet as a TTFT question prices it: the prefill role
// and the decode variant it hands to.
type pricedFleet struct {
	// pv is the decode variant; nil with none in the recording.
	pv *pricedVariant
	// sizes is --ttft-sizes-decode's question, nil without it (roleSizing).
	sizes *roleSizingAsk
	// always is slo.SwitchAlwaysAnswer, as the replay read it: a figure the
	// model refuses is answered at its band's safe edge (always_answer.go).
	always bool
	// refused is why the fleet cannot be priced before the library is asked:
	// an input with no source.
	refused *whatif.Unanswerable
	fleet   whatif.TTFTFleet
	// variant names the prefill variant, and q is the percentile asked.
	variant string
	q       float64
	// hint is the words a calm cycle is named in (calmCycleHint).
	hint hintSource
	// assumedHop is the hop --assume-router-hop supplied, nil with none.
	assumedHop *time.Duration
	// assumedA is an a --assume-a supplied.
	assumedA bool
	// promptAssumed is a prompt --assume-input-tokens supplied: no reading of
	// the decode rows' prompt says what its prefix hits are.
	promptAssumed bool
	// assumedVP is a V_P --assume-vp supplied.
	assumedVP bool
	// statedCV is a cv --assume-prompt-cv supplied, in in.PromptCV.
	statedCV bool
	// contextTokens is the prefill engines' context window (contextOf),
	// which holds the prompt spread's mass past the histogram's last bound;
	// 0 where the recorded arguments do not say it.
	contextTokens float64
	// prefixAttention is slo.SwitchTTFTPrefixAttention, as the replay read
	// it (PrefillState.PrefixAttention), and prefillServed the prefill
	// variant's measured shape: its hit rate is what the prefill pods skip.
	prefixAttention bool
	prefillServed   learnreplay.MeasuredShape
	// stepComputed says the prompt priced is the one a backtest step's
	// prefill pods computed (stepComputedPrompt), the whole prompt less it
	// their cached context.
	stepComputed bool
	// computedHit is slo.SwitchTTFTComputedHit, as the replay read it
	// (PrefillState.ComputedHit), and promptWindow the prefill variant's
	// window its hit is read from (whatif.PromptWindow.ComputedHit).
	computedHit  bool
	promptWindow *whatif.PromptWindow
	// tierLoadOn is slo.SwitchTTFTTierLoad, as the replay read it
	// (PrefillState.TierLoad): the load of a cached token from outside the
	// GPU, and the attention span's cached context (tierLoad).
	tierLoadOn bool
	// vpAtServedOn is saturation.SwitchPrefillVPAtServedWork, as the replay
	// read it (PrefillState.VPAtServedWork): V_P raised with a knee floored at
	// the served work, for the TTFT too (atServedWork).
	vpAtServedOn bool
	// hitAtCountOn is saturation.SwitchPrefillHitAtCount, as the replay
	// read it (PrefillState.HitAtCount), and hitAtCount the hit it priced at
	// the fleet's prefill count (priceHitAtCount); nil where it priced none.
	hitAtCountOn bool
	hitAtCount   *prefill.HitAtCount
	// hitModel is the reuse-gap law fitted on the prompt window with the
	// switch on (whatif.PromptWindow.HitModel); nil where the recording
	// holds no KV residency histograms.
	hitModel *prefill.HitModel
	// servedWork is the prefill pods' sustained computed-token work by pod
	// count over the whole window (learnreplay.PrefillState
	// .ServedComputedWindow) whatever the prompt
	// priced, for atServedWork alone: V_P and the work are both computed
	// tokens a second, so the ratio between the knee and the floor does not
	// depend on the prompt, stated or measured. servedComputed keeps the
	// knee floor to the measured prompt, as before.
	servedWork map[int]float64
	// tierKVWaitOn is slo.SwitchTTFTTierKVWait, as the replay read it
	// (PrefillState.TierKVWait): the tier load priced at the engine's
	// measured wait for the KV (tierLoad).
	tierKVWaitOn bool
	// servedComputed is, by pod count, the computed-token work the prefill
	// pods sustained (learnreplay.PrefillState.ServedComputed), kept only
	// where the prompt priced is the one those pods computed, read off the
	// same counter (the measured prompt, or the load's netted by their
	// computed-token hit): the floor under a lower-bound knee
	// (servedKneeFloor).
	servedComputed map[int]float64
	// servedUnsteady is, by pod count, served work that was not sustained
	// (learnreplay.PrefillState.ServedUnsteady), read with servedComputed:
	// the knee is flagged whatif.ServedWorkUnsteady instead of floored.
	servedUnsteady map[int]bool
	// cachedTokenCost is slo.SwitchTTFTCachedTokenCost, as the replay read
	// it (PrefillState.CachedTokenCost): priceCachedLoad.
	cachedTokenCost bool
	// flags are the fleet's own, beside P3's.
	flags []whatif.Flag
	// inputsText is where the fleet's inputs came from, for the human
	// output; in the same for the JSON. in.Assumed names each assumed input.
	inputsText string
	// model is the model served, stated the pricing flags set that put every
	// figure outside the envelope, and prefillTP the prefill variant's tensor
	// parallelism.
	model     string
	stated    []string
	prefillTP int
	in        wireTTFT
	// timing is the request the corners are charged to
	// (whatifapi.StageCorners), nil outside one.
	timing *whatifapi.Timing
}

// label names a fleet's rows, when more than one decode variant is priced.
func (pf *pricedFleet) label(role string, fleets int) string {
	if fleets > 1 && pf.pv != nil {
		return role + "/" + pf.pv.state.Variant
	}
	return role
}

// prefillState is the prefill variant the question prices: the recording's
// only one, or the one --prefill-variant names. Nil with none. Several, with
// none named, is a usage error: the CLI prices one fleet, and the whole rate
// on one of several would read wrong.
func (f *answerFlags) prefillState(st *learnreplay.State) (*learnreplay.PrefillState, error) {
	if f.prefillVariant != "" {
		for i := range st.Prefill {
			if st.Prefill[i].Variant == f.prefillVariant {
				return &st.Prefill[i], nil
			}
		}
		return nil, usagef("--prefill-variant %q: no prefill variant of that name at this cycle", f.prefillVariant)
	}
	switch len(st.Prefill) {
	case 0:
		return nil, nil
	case 1:
		return &st.Prefill[0], nil
	}
	names := make([]string, len(st.Prefill))
	for i := range st.Prefill {
		names[i] = st.Prefill[i].Variant
	}
	flag := "--prefill-variant"
	if f.replayFleet {
		flag = "--" + replayPrefillVariantFlag
	}
	return nil, usagef("the model has %d prefill variants (%s); name one with %s", len(names), strings.Join(names, ", "), flag)
}

// ttftFleets is the fleet of each decode variant, in order; with no decode
// variant, one fleet with no decode side.
func (f *answerFlags) ttftFleets(st *learnreplay.State, q ttftQuestion, variants []pricedVariant) ([]*pricedFleet, error) {
	ps, err := f.prefillState(st)
	if err != nil {
		return nil, err
	}
	if len(variants) == 0 {
		return []*pricedFleet{f.fleetFor(st, ps, q, nil)}, nil
	}
	decodes := 0
	for _, vs := range st.Variants {
		if domain.CanonicalRole(vs.Role) != domain.RolePrefill {
			decodes++
		}
	}
	fleets := make([]*pricedFleet, len(variants))
	for i := range variants {
		pf := f.fleetFor(st, ps, q, &variants[i])
		if pf.refused == nil && decodes > 1 {
			// As S1 prices decode: the model's whole rate.
			pf.assume("the whole rate on decode variant %s (the model has %d)", variants[i].state.Variant, decodes)
		}
		fleets[i] = pf
	}
	return fleets, nil
}

// noPrefillRole is the refusal for a fleet with no prefill variant: aggregated
// TTFT is M1, and a role the recording does not hold has no a to price.
func noPrefillRole(st *learnreplay.State) *whatif.Unanswerable {
	for _, vs := range st.Variants {
		if domain.CanonicalRole(vs.Role) == domain.RoleBoth {
			return aggregatedRefusal(vs.Variant)
		}
	}
	return &whatif.Unanswerable{Reason: whatif.NoPrefillReplicas,
		Detail: fmt.Sprintf("no prefill variant at cycle %d of %s/%s", st.Cycle, st.Namespace, st.ModelID)}
}

// aggregatedRefusal refuses TTFT on an aggregated variant.
func aggregatedRefusal(variant string) *whatif.Unanswerable {
	return &whatif.Unanswerable{Reason: whatif.NoPrefillReplicas,
		Detail: fmt.Sprintf("variant %s is aggregated: aggregated TTFT is unsupported (no aggregated TTFT model is validated, issue #636; "+
			"--experimental-ttft=v2agg prices it, unvalidated); the model prices P/D fleets only", variant)}
}

// fleetFor reads one fleet, and every input's source, from the state.
func (f *answerFlags) fleetFor(st *learnreplay.State, ps *learnreplay.PrefillState, q ttftQuestion, pv *pricedVariant) *pricedFleet {
	pf := f.readFleet(st, ps, q, pv)
	if pf.refused != nil {
		f.nameStatedInputs(pf)
	}
	return pf
}

// nameStatedInputs carries what --assume-prompt-cv and --arrival-cv2 asked onto
// a refused fleet: nothing was priced at them, but the output must not read as
// though they were dropped, nor quote a figure at the cv the flag replaced.
func (f *answerFlags) nameStatedInputs(pf *pricedFleet) {
	r := *pf.refused
	r.Flags = slices.Clone(r.Flags)
	if f.set["assume-prompt-cv"] {
		pf.statedCV = true
		pf.in.PromptCV, pf.in.PromptCVSource = f.assumePromptCV, shapeAssumed
		pf.assume("prompt cv %s (--assume-prompt-cv)", num(f.assumePromptCV))
		r.Flags = append(r.Flags, whatif.AssumedPromptSpread)
	}
	if f.set["arrival-cv2"] {
		pf.in.ArrivalCV2, pf.in.ArrivalsSource = f.arrivalCV2, shapeAssumed
		pf.assume("arrivals Ca^2 %s (--arrival-cv2)", num(f.arrivalCV2))
		r.Flags = append(r.Flags, assumedArrivalCV2)
	}
	pf.refused = &r
}

// processorSharing is how the CLI prices the prefill side: as
// slo.SwitchTTFTProcessorSharing on. The CLI has no switch; a test that holds
// the first-come arithmetic turns it off (firstCome).
var processorSharing = true

// readFleet is fleetFor before a refusal names the stated inputs.
func (f *answerFlags) readFleet(st *learnreplay.State, ps *learnreplay.PrefillState, q ttftQuestion, pv *pricedVariant) *pricedFleet {
	pf := &pricedFleet{pv: pv, q: q.q, flags: []whatif.Flag{assumedPoisson}, model: st.ModelID, stated: f.statedOutside(st.RouterGate),
		in: wireTTFT{Percentile: q.q, TargetSeconds: q.seconds, Assumed: []string{}}, always: st.AlwaysAnswer}
	f.router.assumeGate(pf, st.RouterGate)
	if rp := st.RouterPolicy; rp.Cycles > 0 {
		pf.in.RouterPolicy = &rp
	}
	if pv != nil {
		pf.in.DecodeVariant = pv.state.Variant
		// Before any refusal: decode is priced on a stated B whether or not
		// prefill prices.
		if w := pv.itlBWords(); w != "" {
			pf.assume("%s", w)
			pf.stated = append(pf.stated, "--assume-itl-b")
		}
		// Asked and not used: said where the asker reads, not dropped.
		if w := pv.itlBNotUsed(); w != "" {
			pf.assume("%s", w)
		}
		if w := pv.busiestRankAssumed(); w != "" {
			pf.assume("%s", w)
		}
		if w := pv.fallbackWords(); w != "" {
			pf.assume("%s", w)
		}
		if w := pv.edgeBandWords(); w != "" {
			pf.assume("%s", w)
		}
		if domain.CanonicalRole(pv.state.Role) == domain.RoleBoth {
			pf.refused = aggregatedRefusal(pv.state.Variant)
			return pf
		}
	}
	if ps == nil {
		pf.refused = noPrefillRole(st)
		return pf
	}
	pf.variant = ps.Variant
	if f.experimentalTTFT {
		pf.assume("%s", experimentalTTFTNote())
	}
	pf.prefixAttention = ps.PrefixAttention
	pf.computedHit, pf.promptWindow = ps.ComputedHit, ps.PromptWindow
	pf.tierLoadOn = ps.TierLoad
	pf.tierKVWaitOn = ps.TierKVWait
	pf.vpAtServedOn = ps.VPAtServedWork
	pf.hitAtCountOn = ps.HitAtCount
	pf.servedWork = ps.ServedComputedWindow
	pf.cachedTokenCost = ps.CachedTokenCost
	for _, vs := range st.Variants {
		if vs.Variant == ps.Variant {
			pf.prefillTP, pf.prefillServed = vs.TensorParallel, vs.Shape
		}
	}
	pf.in.PrefillEngine = variantEngine(st, ps.Variant)
	p, refused := f.prefillInputs(pf, ps, st.Cycle)
	var fallbackFor *whatif.Unanswerable
	if refused != nil {
		fb, ok := f.fallbackInputs(pf, ps, st.Cycle)
		if !ok {
			pf.refused = refused
			return pf
		}
		p, fallbackFor = fb, refused
	}
	pf.fleet.Prefill = p
	pf.fleet.Prefill.ExperimentalTTFT = f.experimentalTTFT
	pf.priceKVTier(ps)
	pf.fleet.ProcessorSharing = processorSharing
	// A rate past a knee priced from a lower-bound V_P is not priced, not
	// saturated (issue llm-d-incubation/llm-d-scaling-manager#280).
	pf.fleet.LowerBoundKneeUnpriced = true
	// Opt-in, off by default, as in the SLO analyzer
	// (whatif.DefaultPriceRouterWait).
	// whatif gates it on processor sharing itself
	// (whatif.TTFTFleet.PriceRouterWait).
	pf.fleet.PriceRouterWait = f.priceRouterWait
	pf.fleet.RouterWaitInPrefill = f.routerWaitInPrefill
	// Off by default, as in the SLO analyzer (whatif.DefaultPSOnsets,
	// whatif.DefaultChargeDecodeGate).
	pf.fleet.PSOnsets, pf.fleet.ChargeDecodeGate = f.psOnsets, f.chargeDecodeGate
	pf.fleet.E2E, pf.fleet.E2ESizing = f.e2eTarget, f.e2eSizing
	pf.fleet.Prefill.RunningCap = f.prefillRunningCap
	// The prefill engines' context window bounds the prompt spread's top
	// bucket (whatif.ReadPromptSpreadWithin); unknown, it is left open.
	if c := contextOf(st.Variants, ps.Variant); c.Value != nil {
		pf.contextTokens = *c.Value
	}
	f.chunkedTail(pf, st, ps, &pf.fleet.Prefill)
	f.queueTailSizes(pf, st, ps, &pf.fleet.Prefill)
	f.prefillShape(pf, ps)
	if ps.PSByEngine {
		pf.psByEngine(st, ps)
	}
	pf.priceCachedLoad(f)
	if f.set["assume-router-hop"] {
		pf.assumedHop = &f.assumeRouterHop
	}
	pf.promptAssumed = f.set["assume-input-tokens"]
	pf.hint = f.hintSource()
	pf.decodeSide()
	if pf.fleet.Decode != nil && pf.pv.outputDispersion == 0 {
		pf.assume("%s", outputSpreadUnreadWords)
	}
	pf.flowControl(st, f.flowControl, f.router.flowControlRead(st.RouterGate))
	f.router.gateForms(pf, st.RouterGate)
	if f.ttftSizesDecode > 0 {
		pf.sizes = &roleSizingAsk{target: f.ttftSizesDecode.Seconds(), ps: ps,
			gpus: whatif.RoleCosts{Prefill: float64(variantGPUs(st, ps.Variant))}}
		if pv != nil {
			pf.sizes.gpus.Decode = float64(pv.state.GPUsPerReplica)
		}
	}
	f.arrivals(pf)
	f.onsetNotes(pf)
	if f.prefillVariant != "" && len(st.Prefill) > 1 {
		pf.assume("the whole rate on prefill variant %s (--prefill-variant; the model has %d)", ps.Variant, len(st.Prefill))
	}
	pf.noteAtServedWork()
	pf.raiseFlags(ps)
	f.fallback(pf, ps, fallbackFor)
	pf.describe()
	return pf
}

// fallbackOn says the TTFT fallback may price ps's fleet: the replay turned
// slo.SwitchTTFTFallbackBand on, and the caller stated neither V_P nor a
// (--assume-vp, --assume-a), which it would override.
func (f *answerFlags) fallbackOn(ps *learnreplay.PrefillState) bool {
	return ps.TTFTFallback && !f.set["assume-vp"] && !f.set["assume-a"]
}

// fallbackInputs is the prefill the TTFT fallback prices where the model
// refused ps's estimate itself (whatif.FallbackEstimate), and whether there
// is one.
func (f *answerFlags) fallbackInputs(pf *pricedFleet, ps *learnreplay.PrefillState, cycle int) (whatif.Prefill, bool) {
	if !f.fallbackOn(ps) || !ps.EstimateRead {
		return whatif.Prefill{}, false
	}
	est, _, ok := whatif.FallbackEstimate(ps.Estimate)
	if !ok {
		return whatif.Prefill{}, false
	}
	cp := *ps
	cp.Estimate = est
	p, refused := f.prefillInputs(pf, &cp, cycle)
	return p, refused == nil
}

// fallback sets the TTFT fallback on pf's fleet (whatif.TTFTFleet.Fallback)
// where ps's estimate needs one and it may price (fallbackOn), and says so
// beside the assumptions where the model refused the estimate itself
// (refused), so every figure is the fallback's.
func (f *answerFlags) fallback(pf *pricedFleet, ps *learnreplay.PrefillState, refused *whatif.Unanswerable) {
	if !f.fallbackOn(ps) || !ps.EstimateRead {
		return
	}
	fb, ok := whatif.FallbackFromEstimate(ps.Estimate, refused)
	if !ok {
		return
	}
	fb.BelowFloor = ps.TTFTFallbackBelowFloor
	pf.fleet.Fallback = &fb
	if refused == nil {
		// Where the model prices, its figures stand and the fleet's words
		// do not move: a figure the fallback prices says so itself.
		return
	}
	law := ps.Estimate.Law
	pf.assume("TTFT fallback where the model refuses: V_P %s tokens/s and a %.0f ms from the per-rank request-time law "+
		"(s0 %.0f ms + %.1f us a computed token over %d timed minutes), %s",
		num(round(fb.From.VP)), 1000*fb.From.FixedLatency, 1000*law.S0, 1e6*law.Slope, law.Minutes, whatif.TTFTFallbackBand.Words())
}

// onsetNotes says what --ps-onsets and --charge-decode-gate did to the fleet,
// as --price-router-wait shows FlowControlWaitPriced: the placement of the
// prefill onset, and whether the decode gate was charged; and that
// --router-wait-in-prefill took the router's wait as inside the prefill
// price, which leaves the same flag as --price-router-wait. Nothing with
// none of the three; --router-wait-in-prefill, on by default, is named
// unasked only where it takes.
func (f *answerFlags) onsetNotes(pf *pricedFleet) {
	if f.psOnsets {
		switch p, ok := whatif.PrefillOnsetPlacement(pf.fleet); {
		case !ok:
			pf.assume("--ps-onsets not applied: no prefill onset (flow control is not on)")
		case p == whatif.PlacedProcessorSharing:
			pf.assume("prefill onset on processor sharing at a running cap of %d (--ps-onsets)", f.prefillRunningCap)
		case p == whatif.PlacedLowerWideSpread:
			capText := strconv.Itoa(f.prefillRunningCap)
			if f.prefillRunningCap == 0 {
				capText = "1 (not known)"
			}
			pf.assume("prefill onset the lower of processor sharing at a running cap of %s and first come: prompt cv %s is past %s (--ps-onsets)",
				capText, num(pf.fleet.Prefill.PromptCV), num(whatif.MaxPSPromptCV))
		default:
			pf.assume("prefill onset %s (--ps-onsets)", p)
		}
	}
	if f.chargeDecodeGate {
		g, ok := whatif.DecodeGateChargeFor(pf.fleet, whatif.TTFTTarget{Seconds: 1, Percentile: pf.q})
		switch {
		case !ok:
		case g == whatif.GateCappedForMean:
			pf.assume("the mean capped where the decode gate is closed %s%% of the time (--charge-decode-gate)", num(100*whatif.MaxDecodeGateClosedShare))
		default:
			pf.assume("%s (--charge-decode-gate)", g)
		}
	}
	// On by default, so it is named where it takes, and where it does not
	// only when it was asked for: the default output says nothing of a
	// switch that did not apply.
	if f.routerWaitInPrefill {
		switch {
		case !f.set["router-wait-in-prefill"] && (pf.fleet.FlowControl.State != whatif.FlowControlOn || !pf.fleet.ProcessorSharing ||
			pf.fleet.Prefill.BeyondProcessorSharing()):
		case pf.fleet.FlowControl.State != whatif.FlowControlOn:
			pf.assume("--router-wait-in-prefill not applied: flow control is not on")
		case !pf.fleet.ProcessorSharing:
			pf.assume("--router-wait-in-prefill not applied: prefill is priced first come")
		case pf.fleet.Prefill.BeyondProcessorSharing():
			pf.assume("--router-wait-in-prefill not applied: prompt cv %s is past %s, where processor sharing is not validated%s",
				num(pf.fleet.Prefill.PromptCV), num(whatif.MaxPSPromptCV), burstyNote(pf.fleet.Prefill))
		default:
			pf.assume("the router's wait past the prefill onset inside the prefill price, measured on router v1.0.0 (--router-wait-in-prefill)")
		}
	}
}

// burstyNote is the reason a prompt's bound did not clear processor sharing
// when it would have at Poisson arrivals (whatif.Prefill.BeyondProcessorSharing),
// as a clause to append; empty otherwise.
func burstyNote(p whatif.Prefill) string {
	if r := p.PromptMaxRatio; r > 0 && r <= whatif.MaxPSPromptSupport && p.ArrivalCV2 > 1 {
		return ", and the longest prompt's bound clears it only at Ca^2 up to 1, not " + num(p.ArrivalCV2)
	}
	return ""
}

// arrivals is the arrival process. --arrival-cv2 reaches the prefill queue
// alone: decode's admission is a birth-death chain, which has no Ca^2, so on a
// decode line Poisson stands there and stays flagged.
func (f *answerFlags) arrivals(pf *pricedFleet) {
	pf.in.ArrivalsSource = shapeAssumed
	if !f.set["arrival-cv2"] {
		pf.assume("Poisson arrivals")
		return
	}
	pf.fleet.Prefill.ArrivalCV2, pf.in.ArrivalCV2 = f.arrivalCV2, f.arrivalCV2
	pf.flags = append(pf.flags, assumedArrivalCV2)
	pf.assume("arrivals Ca^2 %s (--arrival-cv2)", num(f.arrivalCV2))
	if pf.fleet.Decode != nil {
		pf.assume("Poisson arrivals at decode admission (--arrival-cv2 does not reach it)")
		return
	}
	pf.flags = slices.DeleteFunc(pf.flags, func(fl whatif.Flag) bool { return fl == assumedPoisson })
}

// raiseFlags adds S1's flags on the spread and the imbalance. The routing
// flags read f at the recorded count, where the window was read.
func (pf *pricedFleet) raiseFlags(ps *learnreplay.PrefillState) {
	p := pf.fleet.Prefill
	if pf.q > 0 && p.PromptCV > whatif.PromptCVPeak(pf.q) {
		pf.flags = append(pf.flags, promptSpreadAbovePeak)
	}
	if p.Replicas != ps.Pods {
		return
	}
	pods := float64(p.Replicas)
	switch {
	case p.Replicas < 2 || p.Imbalance/pods < whatif.RoutingBoundShare:
	case !p.ImbalanceAssumed, ps.RawShareFull && ps.RawShareLeast/pods >= whatif.RoutingBoundShare:
		pf.flags = append(pf.flags, routingBound)
	default:
		pf.flags = append(pf.flags, imbalanceNotSustained)
	}
}

// assume names one assumed input.
func (pf *pricedFleet) assume(format string, args ...any) {
	pf.in.Assumed = append(pf.in.Assumed, fmt.Sprintf(format, args...))
}

// prefillInputs is V_P, a, f and N_p. V_P is --assume-vp, as every --assume-*
// flag overrides the recording, with P1's figure printed beside it; else P1's,
// read through the replay; else NoPrefillCapacity: it is never defaulted. a
// is --assume-a in the same way, else P1's, else NoFixedLatency: it has no
// default either, and a fleet of one prompt length never gives P1 a fit.
func (f *answerFlags) prefillInputs(pf *pricedFleet, ps *learnreplay.PrefillState, cycle int) (whatif.Prefill, *whatif.Unanswerable) {
	est := ps.Estimate
	pf.in.FallbackLaw = fallbackLawOf(est.Law)
	learned := ps.EstimateRead && est.VP > 0 && est.VPRefused == ""
	switch {
	case f.set["assume-vp"]:
		if learned {
			vp := est.VP
			pf.in.VPLearned = &vp
		}
		est.VP, est.VPRefused, est.VPLowerBound, est.VPAboveSlopeBound = f.assumeVP, "", false, false
		est.VPPromptTokens, est.VPWholePromptTokens, est.VPPromptHitRate = 0, 0, 0
		est.VPPromptLow, est.VPPromptHigh = 0, 0
		pf.assumedVP = true
		pf.in.VPSource = shapeAssumed
		pf.assume("V_P %s tok/s (--assume-vp)", num(f.assumeVP))
	case learned:
		pf.in.VPSource, pf.in.VPOrigin = sourceLearned, string(est.VPSource)
		if at := est.VPLearnedAt; !at.IsZero() {
			// A peak under a queue read before the 6 hours the controller
			// keeps (saturation.SwitchPrefillVPWindowBest): say when.
			pf.flags = append(pf.flags, vpFromEarlierInWindow)
			pf.assume("V_P learned at +%s of the window, %s before the cycle priced (the peak under a queue, a lower bound)",
				hoursWords(at.Sub(ps.WindowFrom)), hoursWords(ps.At.Sub(at)))
		}
		if est.VPSource == prefill.SourceOccupancyPlateau {
			pf.assume(vpPlateauNote)
		}
	default:
		why := fmt.Sprintf("no P1 estimate of %s at cycle %d", ps.Variant, cycle)
		if ps.EstimateRead {
			why = fmt.Sprintf("P1 refused V_P of %s: %s", ps.Variant, est.VPRefused)
		}
		return whatif.Prefill{}, &whatif.Unanswerable{Reason: whatif.NoPrefillCapacity,
			Detail: why + "; pass --assume-vp for a flagged answer"}
	}
	if f.set["assume-a"] {
		if ps.EstimateRead && est.A > 0 && est.ARefused == "" {
			a := est.A
			pf.in.FixedLatencyLearned = &a
		}
		est.A, est.ARefused = f.assumeA.Seconds(), ""
		pf.assumedA = true
		pf.flags = append(pf.flags, assumedA)
		pf.assume("a %s (--assume-a)", f.assumeA)
	} else if !ps.EstimateRead {
		return whatif.Prefill{}, &whatif.Unanswerable{Reason: whatif.NoFixedLatency,
			Detail: fmt.Sprintf("no P1 estimate of %s at cycle %d; pass --assume-a for a flagged answer", ps.Variant, cycle)}
	}
	p, refused := whatif.PrefillFromEstimate(est)
	if refused != nil {
		if refused.Reason == whatif.NoFixedLatency {
			refused.Detail += "; pass --assume-a for a flagged answer"
		}
		return whatif.Prefill{}, refused
	}
	if pf.assumedVP {
		// The caller's figure, for the prompt asked: neither rescaled nor
		// margined (Prefill.shapedVP).
		p.VPAssumed, p.VPMargin, p.CurveSlope, p.CurveCurvature = true, 0, 0, 0
		p.VPFromPlateau = false
	}
	pf.in.VP, pf.in.VPPromptTokens = p.VP, p.VPPromptTokens
	if p.VPServedOnly && !pf.assumedVP {
		pf.assume("V_P %s tokens/s is only the rate a prefill pod was seen to compute: the pods never queued for capacity, "+
			"so the prefill knee is at least the rate it gives and no TTFT is priced from it; --assume-vp states one", num(round(p.VP)))
	}
	if p.VPWholePromptTokens > 0 {
		hit := p.VPPromptHitRate
		pf.in.VPWholePromptTokens, pf.in.VPPromptHitRate = p.VPWholePromptTokens, &hit
	}
	pf.in.FixedLatencySeconds, pf.in.FixedLatencySource = p.FixedLatency, sourceLearned
	switch {
	case pf.assumedA:
		pf.in.FixedLatencySource = shapeAssumed
	case est.ASource == prefill.ASourceEngineTiming:
		pf.in.FixedLatencySource = sourceEngineTiming
		pf.flags = append(pf.flags, aFromEngineTiming)
		pf.assume("a %.0f ms from engine prefill timing, no low-load minutes (intercept %.0f ms over %d minutes at per-engine occupancy <= %.2f, + overhead %.0f ms)",
			1000*est.A, 1000*est.AIntercept, est.ATimingMinutes, est.ATimingOccupancy, 1000*est.AOverhead)
		if est.AExtrapolated {
			pf.assume("the intercept is extrapolated from long prompts (p10 %.0f computed tokens, over %.0f) and may read low",
				est.AShortestPrompt, prefill.MaxAShortestPrompt)
		}
	}

	p.Replicas = ps.Pods
	pf.in.Replicas, pf.in.ReplicasFrom = ps.Pods, "recording"
	if f.prefill > 0 {
		p.Replicas, pf.in.ReplicasFrom = f.prefill, "--prefill"
		pf.in.Replicas = f.prefill
	}
	switch {
	case f.fixedImbalance > 0 && p.Replicas >= 2:
		// The report's sensitivity to f (fSensitivity): one f at every
		// count P1 has not learned; a learned count keeps its own, as every
		// other reading does, so no row prices a measured count other than
		// it ran.
		if v, ok := whatif.ImbalanceReadingsOf(ps.Estimate, ps.Pods, ps.RawShare).LearnedAt(p.Replicas); ok {
			p.Imbalance, p.ImbalanceAssumed, pf.in.ImbalanceSource = v, false, sourceLearned
			break
		}
		p.Imbalance, p.ImbalanceAssumed = min(float64(p.Replicas), f.fixedImbalance), true
		pf.in.ImbalanceSource = num(f.fixedImbalance) + " for the sensitivity to f"
	case f.imbalanceAcrossCounts && whatif.ImbalanceReadingsOf(ps.Estimate, ps.Pods, ps.RawShare).LearnedAny():
		// The curve needs a count P1 learned: with none, its
		// whatif.FreshImbalance is the analyzer's figure after a restart,
		// not a reading, and the floor below stands.
		p.Imbalance, p.ImbalanceAssumed, pf.in.ImbalanceSource = imbalanceAcross(ps, p.Replicas)
		if p.ImbalanceAssumed {
			pf.assume("f %s on %d pods (%s)", shortNum(p.Imbalance), p.Replicas, pf.in.ImbalanceSource)
		}
	default:
		p.Imbalance, p.ImbalanceAssumed, pf.in.ImbalanceSource = imbalanceAt(ps, p.Replicas)
		if p.ImbalanceAssumed {
			pf.assume("f %s on %d pods (none learned at that count)", shortNum(p.Imbalance), p.Replicas)
		}
	}
	pf.in.Imbalance = max(p.Imbalance, 1)
	pf.routerPolicyNote(f.loadAwareRouter)
	if f.loadAwareRouter {
		p.LoadAwareRouter = true
		p.ImbalanceUtilization = whatif.ImbalanceUtilizationAt(ps.Estimate, p.Replicas, p.VP)
		if p.Replicas >= 2 && p.Imbalance > 1 {
			pf.assume("f %s held to %.2f utilization, then falling to 1 at the pooled prefill knee (--load-aware-router)",
				shortNum(p.Imbalance), p.ImbalanceUtilization)
		}
	}
	if f.fLoadCurve && f.fixedImbalance == 0 {
		// The sensitivity to f prices the f it states, not the curve's.
		pf.priceFLoadCurve(ps, &p)
	}
	return p, nil
}

// imbalanceAcross is f at pods read across counts
// (--imbalance-across-counts, whatif.ImbalanceReadings.At), as the SLO
// analyzer reads it with slo.SwitchTTFTImbalanceAcrossCounts on: none on one
// pod; P1's own at a count it learned; else the curve fitted to the counts P1
// learned and the recorded count's raw share, at least
// whatif.FreshImbalance with no count learned, and at the recorded count at
// least the raw share.
func imbalanceAcross(ps *learnreplay.PrefillState, pods int) (f float64, assumed bool, source string) {
	r := whatif.ImbalanceReadingsOf(ps.Estimate, ps.Pods, ps.RawShare).At(pods)
	return r.F, r.Assumed, r.Source
}

// imbalanceAt is f at pods, by S1's decision 1: P1's own at that count, else
// nothing on one pod, which P3 prices as exactly 1, else an assumed
// min(pods, max(1.5, f)), f the learned figure at the recorded count or the
// raw share. A learned f is never carried unchanged to another count, and one
// pod's exact 1 never reaches two.
//
// More pods never serve less (whatif.HoldToFewerPods): f is held so pods/f
// is at least every smaller count's. Read count by count, the raw share of
// 2.44 at the five pods that ran beside f 1.52 learned at four priced five
// pods at 2.05 effective pods against four's 2.63.
func imbalanceAt(ps *learnreplay.PrefillState, pods int) (f float64, assumed bool, source string) {
	f, assumed, source = imbalanceAtCount(ps, pods)
	if pods <= 1 {
		return f, assumed, source
	}
	held, from := whatif.HoldToFewerPods(pods, f, func(m int) float64 {
		fm, _, _ := imbalanceAtCount(ps, m)
		return fm
	})
	if from == 0 {
		return f, assumed, source
	}
	fFrom, _, _ := imbalanceAtCount(ps, from)
	return held, true, whatif.HeldSource(source, from, fFrom)
}

// imbalanceAtCount is imbalanceAt read at pods alone, before it is held to
// the smaller counts.
func imbalanceAtCount(ps *learnreplay.PrefillState, pods int) (f float64, assumed bool, source string) {
	r := whatif.ImbalanceReadingsOf(ps.Estimate, ps.Pods, ps.RawShare)
	if v, ok := r.LearnedAt(pods); ok {
		return v, false, sourceLearned
	}
	if pods == 1 {
		return 0, false, "one pod"
	}
	base := ps.RawShare
	if v, ok := r.LearnedAt(ps.Pods); ok {
		base = v
	}
	return min(float64(pods), max(whatif.ImbalanceFloor, base)), true, shapeAssumed
}

// promptWords names where a stated prompt came from in the assumed words:
// the flag, else the request's mix or the source's cycles it was read
// from (answerFlags.inputTokensWords).
func (f *answerFlags) promptWords() string {
	if f.inputTokensWords != "" {
		return f.inputTokensWords
	}
	return assumeInputTokensWords
}

// prefillShape is the prompt: --assume-input-tokens, else what the prefill
// pods computed, else the decode variant's effective prompt; and its spread
// and the KV transfer per token. The transfer is read at the measured prompt,
// whatever the prompt asked: it is a figure of the traffic that moved it.
func (f *answerFlags) prefillShape(pf *pricedFleet, ps *learnreplay.PrefillState) {
	p := &pf.fleet.Prefill
	pv := pf.pv
	// The whole prompt and the hit rate beside E[I_eff], so V_P is flagged
	// where the hits moved from those it was read at (Prefill.prefixMoved):
	// each the one the prompt priced was netted by. Unread, both stay 0.
	p.PrefixAttention = pf.prefixAttention
	switch {
	case f.set["assume-input-tokens"]:
		p.PromptTokens, p.PromptHitRate = pf.effectivePrompt(f.inputTokens)
		if s := f.promptMissScale; s > 0 && s != 1 && f.inputTokens > 0 {
			// A hit moved off the bucket's: what the netting leaves
			// computed scales by the ratio of misses.
			p.PromptTokens = min(p.PromptTokens*s, f.inputTokens)
			p.PromptHitRate = max(1-(1-p.PromptHitRate)*s, 0)
			pf.assume("prompt's computed share x%.4g, the stated hit's misses over the bucket's", s)
		}
		p.WholePromptTokens = f.inputTokens
		pf.in.PromptSource = shapeAssumed
		pf.assume("prompt %s tokens "+f.promptWords(), num(round(p.PromptTokens)))
		if hit, replaced, ok := pf.netByComputedHit(); ok {
			pf.assume("prompt netted by the prefill pods' computed-token hit %.3f, not the prefix-cache hit %.3f", hit, replaced)
			if pf.loadShapeRead() {
				// The load's prompt is then in the tokens the prefill pods
				// computed, read off the counter their served work is, so
				// the knee keeps its floor at that work, as measured.
				pf.servedComputed, pf.servedUnsteady = ps.ServedComputed, ps.ServedUnsteady
			}
		}
		pf.stepComputedPrompt(f.inputTokens, f.prefillComputed, f.prefillComputedFrom)
	case ps.PromptTokens > 0:
		p.PromptTokens, pf.in.PromptSource = ps.PromptTokens, shapeMeasured
		pf.servedComputed, pf.servedUnsteady = ps.ServedComputed, ps.ServedUnsteady
		pf.in.PromptFromCycle, pf.in.PromptToCycle = ps.PromptFromCycle, ps.PromptToCycle
		if hit, ok := pf.prefillHit(); ok {
			p.WholePromptTokens, p.PromptHitRate = pf.prefillServed.InputTokens, hit
		}
	case pv != nil && pv.shape.ILeff > 0:
		p.PromptTokens, p.PromptHitRate = pf.effectivePrompt(pv.shape.AvgInputTokens)
		p.WholePromptTokens, pf.in.PromptSource = pv.shape.AvgInputTokens, "decode shape"
		pf.assume("prompt %s tokens (the decode variant's; no computed-token rate on the prefill rows)", num(round(p.PromptTokens)))
	}
	pf.priceHitAtCount(ps)
	pf.in.PromptTokens = p.PromptTokens
	if p.WholePromptTokens > 0 {
		hit := p.PromptHitRate
		pf.in.WholePromptTokens, pf.in.PromptHitRate = p.WholePromptTokens, &hit
	}

	// The window's, whatever the prompt asked: a cv is a figure of the traffic
	// the histogram counted. --assume-prompt-cv overrides it, as every
	// --assume-* flag overrides the recording, with the read figure beside it.
	spread := ps.PromptWindow.SpreadWithin(pf.contextTokens)
	p.PromptCV, p.PromptCVAssumed = spread.CV, spread.Assumed
	switch {
	case !ps.PromptSupport:
	case !f.set["assume-prompt-cv"]:
		// The longest prompt the histogram allows, over its mean: a figure
		// of the traffic, as the cv is (slo.SwitchTTFTPromptSupport).
		p.PromptMaxRatio = spread.MaxRatio
	default:
		// A stated cv carries a bound only where it was read from a
		// histogram too (a backtest's step): a typed one has none.
		p.PromptMaxRatio = f.statedPromptMaxRatio
	}
	pf.in.PromptCV, pf.in.PromptCVSource = spread.CV, shapeMeasured
	switch {
	case f.set["assume-prompt-cv"]:
		p.PromptCV, p.PromptCVAssumed, pf.statedCV = f.assumePromptCV, true, true
		pf.in.PromptCV, pf.in.PromptCVSource = f.assumePromptCV, shapeAssumed
		if spread.Assumed {
			pf.assume("prompt cv %s (--assume-prompt-cv)", num(f.assumePromptCV))
			break
		}
		read := spread.CV
		pf.in.PromptCVRead = &read
		pf.assume("prompt cv %s (--assume-prompt-cv, read %s)", num(f.assumePromptCV), num(read))
	case spread.Assumed:
		pf.in.PromptCVSource = shapeAssumed
		pf.assume("prompt cv %s (no computed-prompt histogram)", shortNum(spread.CV))
	case spread.Clamped:
		pf.in.PromptCVSource = shapeClamped
		pf.assume("prompt cv %s (the histogram reads past its last bound, or above it)", shortNum(spread.CV))
	case spread.ClosedAt > 0:
		pf.assume("prompt cv %s, an upper bound: the histogram's mass past its last bound held under the context window, %s tokens",
			shortNum(spread.CV), shortNum(spread.ClosedAt))
	}

	if pv != nil && pv.state.DecodeTTFT.TransferSeconds > 0 && ps.PromptTokens > 0 {
		p.TransferSecondsPerToken = pf.transferPerToken(ps.PromptTokens, f.assumeTransferBase.Seconds())
	} else if f.set["assume-transfer-base"] {
		pf.assume("--assume-transfer-base not applied: no KV transfer measured on the decode rows")
	}
	pf.cachedContext()
	pf.tierLoad(ps)
}

// transferPerToken is the KV transfer per computed prompt token the price
// folds into a request's own latency (whatif.Prefill.TransferSecondsPerToken):
// the decode rows' measured mean transfer T over read, the prompt the prefill
// pods computed, as before. A stated base b (--assume-transfer-base; the
// recording does not split T into a fixed and a per-token part, so it has no
// default but 0) is a fixed part per request, and T - b goes with the tokens
// moved. With slo.SwitchTTFTPrefixAttention on and the decode variant's
// shape read, the tokens moved are the whole prompt less the decode
// variant's prefix hits, I*(1 - decode hit), as read and as asked (the KV
// pull moves what decode does not hold); off, the computed prompt. The
// transfer is b + (T - b)*moved/movedRead per request, spread over the
// question's computed prompt: exact at the mean, proportional around it.
func (pf *pricedFleet) transferPerToken(read, base float64) float64 {
	t := pf.pv.state.DecodeTTFT.TransferSeconds
	asked := pf.fleet.Prefill.PromptTokens
	moved, movedRead := asked, read
	if m := pf.pv.state.Shape; pf.prefixAttention && m.InputTokens > 0 && pf.pv.shape.ILeff > 0 {
		moved, movedRead = pf.pv.shape.ILeff, m.InputTokens*(1-m.PrefixHitRate)
	}
	if base == 0 && moved == asked && movedRead == read {
		return t / read
	}
	dur := func(s float64) time.Duration { return time.Duration(math.Round(s * float64(time.Second))) }
	// The guard first: a base it drops is not named as applied.
	if !(asked > 0) || !(movedRead > 0) {
		if base > 0 {
			pf.assume("--assume-transfer-base not applied: no tokens read as moved (the decode variant's hit rate 1)")
		}
		return t / read
	}
	switch {
	case base > t:
		pf.assume("KV transfer base %s above the %s measured: priced at the measured, with no per-token part", dur(base), dur(t))
		base = t
	case base > 0:
		pf.assume("KV transfer base %s a request (--assume-transfer-base), the rest of the %s measured per token moved", dur(base), dur(t))
	}
	return (base + (t-base)*moved/movedRead) / asked
}

// effectivePrompt is an assumed whole prompt il less its prefix hits, and the
// hit rate taken off. Off (slo.SwitchTTFTPrefixAttention), it is the decode
// variant's shape's pv.shape.ILeff, il ignored: answer.go built that shape
// from the same il (--assume-input-tokens, or the decode variant's prompt),
// at the decode hit rate, stated or measured; with no decode variant, il and
// none. On, a hit rate stated (--prefix-hit, or a stated IL/OL/hit shape)
// governs the prefill pods too; else the prefill variant's where its shape
// was read (prefillHit): the prefill pods compute the prompt less their own
// hits, not decode's; else the decode variant's, as off.
//
// With slo.SwitchTTFTComputedHit on, or for the load's shape, where
// netByComputedHit holds, it is il less the prefill pods' computed-token
// hit instead, which counts the hits
// of every tier; the hit rate beside it stays a prefix-cache one, the
// prefill variant's where read, so it compares with V_P's (prefixMoved).
func (pf *pricedFleet) effectivePrompt(il float64) (float64, float64) {
	prompt, hit := pf.prefixCachePrompt(il)
	if computed, _, ok := pf.netByComputedHit(); ok {
		if h, read := pf.prefillHit(); read {
			hit = h
		}
		return il * (1 - computed), hit
	}
	return prompt, hit
}

// netByComputedHit is the prefill variant's computed-token hit
// (whatif.PromptWindow.ComputedHit) and the prefix-cache hit
// prefixCachePrompt nets by, true where slo.SwitchTTFTComputedHit is on, the
// computed-token hit was read, no hit was stated, and either hit is above
// whatif.MaterialPrefixHitMove: below it the two agree to within what a
// minute's counters resolve (no committed recording has a hit), and nothing
// moves. A hit the question states (--prefix-hit, an IL/OL/hit shape)
// governs; one the load's cycles filled in (--shape load) is read, not
// stated, and does not.
//
// The load's shape, and a whole prompt read from the source's cycles, nets
// by it with the switch off too (loadShapeRead): its hit is the decode
// variant's, which on a P/D fleet is not a hit of the prefill pods at all,
// and netting by it priced the whole prompt as computed where the measured
// shape prices what the prefill pods computed.
func (pf *pricedFleet) netByComputedHit() (computed, replaced float64, ok bool) {
	if !pf.computedHit && !pf.loadShapeRead() {
		return 0, 0, false
	}
	if pf.pv != nil && pf.pv.assumedHit && !pf.pv.hitRead {
		return 0, 0, false
	}
	computed, ok = pf.promptWindow.ComputedHit()
	if !ok {
		return 0, 0, false
	}
	_, replaced = pf.prefixCachePrompt(0)
	if max(computed, replaced) <= whatif.MaterialPrefixHitMove {
		return 0, 0, false
	}
	return computed, replaced, true
}

// loadShapeRead says the prompt priced is the source's own, its hit read
// from the source, not stated: the load's cycles' (--shape load, the
// report's default shape), or a whole prompt read from them with no hit
// stated (whatifapi.Knobs.PromptTokensRead: a day plan's bucket, a
// backtest's step). A stated hit governs either way.
func (pf *pricedFleet) loadShapeRead() bool {
	switch {
	case pf.pv == nil:
		return false
	case pf.pv.assumedHit:
		return pf.pv.hitRead
	}
	return pf.pv.assumedIL && pf.pv.ilRead
}

// prefixCachePrompt is effectivePrompt netted by a prefix-cache hit rate, as
// before slo.SwitchTTFTComputedHit.
func (pf *pricedFleet) prefixCachePrompt(il float64) (float64, float64) {
	if pf.prefixAttention {
		if pf.pv != nil && pf.pv.assumedHit {
			hit := pf.pv.shape.PrefixHitRate
			return il * (1 - hit), hit
		}
		if hit, ok := pf.prefillHit(); ok {
			return il * (1 - hit), hit
		}
	}
	if pf.pv == nil {
		return il, 0
	}
	return pf.pv.shape.ILeff, pf.pv.shape.PrefixHitRate
}

// stepComputedPrompt prices the prompt a backtest step's or a day plan
// bucket's prefill pods computed, computed tokens of a whole prompt of
// whole (issue llm-d-incubation/llm-d-scaling-manager#311): the prefill
// work is what those pods computed. The request-time law and V_P are both
// in computed tokens (prefill.Law), so a step is priced at its own; netted
// instead by the hit of the fit's rows, a step whose prefill pods hit more
// than those rows was priced as if they computed a share of the prompt
// they never did: the evening's fit, read at a 0.83 hit, priced the
// midday's 115k-token prompts, hit 0.95 or more, at 3.4 times the tokens
// they computed, and past the knee. With slo.SwitchTTFTPrefixAttention on,
// the rest of the whole prompt is also the cached context the attention
// spans (cachedContext); off, it costs nothing, as before.
//
// computedFrom names where computed was read where it is not the step's
// own (whatifapi.Knobs.PrefillComputedFrom): an estimate for a question
// that stated a prompt and no hit. A stated hit governs; with no computed
// prompt read, or with the hit at most whatif.MaterialPrefixHitMove (the
// two prompts are read off different rows, decode's and prefill's, and
// agree only to within that with no cache), nothing moves.
func (pf *pricedFleet) stepComputedPrompt(whole, computed float64, computedFrom string) {
	if !(computed > 0) || !(whole > 0) || !(1-computed/whole > whatif.MaterialPrefixHitMove) {
		return
	}
	if pf.pv != nil && pf.pv.assumedHit && !pf.pv.hitRead {
		return
	}
	p := &pf.fleet.Prefill
	p.PromptTokens, p.PromptHitRate, p.WholePromptTokens = computed, 1-computed/whole, whole
	pf.stepComputed = true
	if computedFrom != "" {
		pf.assume("prompt %s tokens computed of %s, hit %.3f: no hit stated, so %s", num(round(computed)), num(round(whole)), 1-computed/whole, computedFrom)
		return
	}
	pf.assume("prompt %s tokens computed of %s, as the step's prefill pods computed them", num(round(computed)), num(round(whole)))
}

// prefillHit is the prefill variant's measured prefix-cache hit rate, false
// where its shape was not read (no cycle with traffic).
func (pf *pricedFleet) prefillHit() (float64, bool) {
	s := pf.prefillServed
	if s.Cycles == 0 || !(s.InputTokens > 0) || !(s.PrefixHitRate >= 0 && s.PrefixHitRate < 1) {
		return 0, false
	}
	return s.PrefixHitRate, true
}

// sideOmitted is an input left out of the price.
const sideOmitted = "omitted"

// decodeSide is decode's part of the TTFT: the decode variant's line when
// it prices, else the decode engine's measured TTFT, which holds the KV pull
// (TTFTFleet.DecodeTTFT), else nothing, flagged by P3. A line from the class
// prior (pricedVariant.prior) is no measurement of this decode: where its
// engine's TTFT was read, idle (no request waiting on decode capacity), that
// reading prices decode's part, and the prior's line only where none was.
func (pf *pricedFleet) decodeSide() {
	pf.in.TransferSecondsPerToken = pf.fleet.Prefill.TransferSecondsPerToken
	pf.in.TransferSource = shapeMeasured
	if pf.in.TransferSecondsPerToken == 0 {
		pf.in.TransferSource = sideOmitted
	}
	if pf.pv != nil {
		et := pf.pv.state.DecodeTTFT.EngineTTFT
		measured := et.Seconds > 0 && et.Waiting == 0
		if _, ok := whatif.KneeRate(pf.pv.decode).(whatif.Answer); ok && (pf.pv.prior == nil || !measured) {
			d := pf.pv.decode
			pf.fleet.Decode = &d
			pf.in.DecodeSide = "line"
			// Only a line prices the transfer: with the decode engine's TTFT it is
			// held in that figure.
			if pf.pv.state.DecodeTTFT.TransferHeld {
				pf.flags = append(pf.flags, whatif.TransferHeld)
			}
			pf.decodeTerm()
			return
		}
		pf.fleet.DecodeTTFT = pf.pv.state.DecodeTTFT.EngineTTFT
	}
	if pf.fleet.DecodeTTFT.Seconds > 0 {
		pf.in.TransferSecondsPerToken, pf.in.TransferSource = 0, sideDecodeEngine
		pf.in.DecodeSide = sideDecodeEngine
		pf.in.DecodeTTFTSeconds = pf.fleet.DecodeTTFT.Seconds
		pf.in.DecodeTTFTPromptTokens = pf.fleet.DecodeTTFT.PromptTokens
		if pf.pv != nil && pf.pv.state.DecodeTTFT.BacklogUnread {
			pf.flags = append(pf.flags, decodeQueueUnread)
			pf.assume("%s", backlogUnreadWords)
		}
		return
	}
	pf.in.DecodeSide = sideOmitted
}

// backlogUnreadWords is the note on a decode engine TTFT whose rows do not
// say why requests wait: a figure read under load is not caught there.
const backlogUnreadWords = "decode queue unread: the decode engine reports no capacity wait " +
	"(vllm:num_requests_waiting_by_reason), so a decode TTFT read while decode queued is not caught"

// hintSource is where the question's source is set, which words a calm
// cycle is named in: the CLI's flags, or the API's source fields.
type hintSource int

const (
	hintCLIRecording hintSource = iota
	hintCLIPrometheus
	hintAPIRecording
	hintAPIPrometheus
)

// calmCycleHint is a DecodeTTFTUnderLoad refusal with the latest calm cycle
// to answer at, in the words of the source's own setting, and that cycle on
// the wire (DecodeTTFTCalmCycle); any other result as it is.
func (pf *pricedFleet) calmCycleHint(r whatif.Result) whatif.Result {
	u, ok := r.(whatif.Unanswerable)
	if !ok || u.Reason != whatif.DecodeTTFTUnderLoad || pf.pv == nil {
		return r
	}
	d := pf.pv.state.DecodeTTFT
	if d.CalmCycle == 0 {
		u.Detail += "; no cycle of the source read decode without a queue"
		return u
	}
	at := d.CalmAt.UTC().Format(time.RFC3339)
	if pf.hint == hintCLIPrometheus || pf.hint == hintAPIPrometheus {
		pf.in.DecodeTTFTCalmAt = at
	} else {
		pf.in.DecodeTTFTCalmCycle = d.CalmCycle
	}
	switch pf.hint {
	case hintCLIPrometheus:
		u.Detail += fmt.Sprintf("; end the window before decode queued: --to %s, the latest cycle with no decode queue", at)
	case hintAPIRecording:
		u.Detail += fmt.Sprintf("; answer at a calmer cycle: source.cycle %d, the latest with no decode queue", d.CalmCycle)
	case hintAPIPrometheus:
		u.Detail += fmt.Sprintf("; end the window before decode queued: source.to %s, the latest cycle with no decode queue", at)
	default:
		u.Detail += fmt.Sprintf("; answer at a calmer cycle: --cycle %d, the latest with no decode queue", d.CalmCycle)
	}
	return u
}

// decodeTerm is the term on the decode line: what the recording's cycles
// taught the variant, each input with no fit named as assumed.
func (pf *pricedFleet) decodeTerm() {
	t := pf.pv.state.DecodeTTFT.Term
	if pf.promptAssumed {
		t.WholePromptTokens = 0
	}
	pf.fleet.DecodeTerm = &t
	pf.in.DecodeTermSource = shapeMeasured
	pf.in.DecodeTermRefused, pf.in.RouterHopRefused = string(t.EngineRefused), string(t.HopRefused)
	switch {
	case t.StepLaw:
		pf.in.TransferSource = termHoldsTransfer
		pf.in.DecodeStepCount = t.StepCount
		pf.in.DecodeTermSource = stepLawSource
		if t.StepCountPrior {
			pf.in.DecodeTermSource = stepLawPrior
			pf.assume("decode TTFT by the step law: %.1f ms + %.3g ms per 1k whole-prompt tokens + k = %.2f steps at the priced step time; "+
				"k is the prior %.1f, read from data on other fleets: no deployment here moved its load enough to read its own",
				1000*t.Engine.Base, 1e6*t.Engine.PerToken, t.StepCount, prefill.StepCountPrior)
		}
	case t.EngineOmitted:
		pf.in.DecodeTermSource = sideOmitted
		pf.assume("decode term omitted (no fit, %s, and no quiet decode row): T_xfer + ITL stands for it", t.EngineRefused)
	case t.StepAssumed && t.StepTokens > 0:
		pf.in.DecodeTermSource = shapeAssumed
		pf.in.TransferSource = termHoldsTransfer
		pf.assume("decode TTFT %.1f ms held from a quiet speculating row (%.2f tokens a step), slope %s on ITL per token above %.2f ms (no fit: %s)",
			1000*t.Engine.Base, t.StepTokens, shortNum(t.PerStep), 1000*t.FromITL, t.EngineRefused)
	case t.StepAssumed:
		pf.in.DecodeTermSource = shapeAssumed
		pf.in.TransferSource = termHoldsTransfer
		pf.assume("decode TTFT %.1f ms held from a quiet row, slope %s on ITL above %.2f ms (no fit: %s)",
			1000*t.Engine.Base, shortNum(t.PerStep), 1000*t.FromITL, t.EngineRefused)
	default:
		pf.in.TransferSource = termHoldsTransfer
	}
	pf.in.DecodeBaseSeconds, pf.in.DecodePerTokenSeconds = t.Engine.Base, t.Engine.PerToken
	pf.in.DecodeHeldPromptTokens, pf.in.DecodeFromITLSeconds = t.Engine.HeldPromptTokens, t.FromITL
	pf.in.DecodePerStep = t.PerStep
	pf.in.RouterHopSource = shapeMeasured
	if t.HopFromWindowMeans {
		pf.in.RouterHopSource = hopFromWindowMeans
	}
	switch {
	case pf.assumedHop != nil:
		if !t.HopAssumed {
			learned := t.Hop.Base
			pf.in.RouterHopLearnedBaseSeconds = &learned
		}
		t.Hop, t.HopAssumed, t.HopFromRest = whatif.PromptLine{Base: pf.assumedHop.Seconds()}, true, false
		pf.fleet.DecodeTerm = &t
		pf.in.RouterHopSource = shapeAssumed
		pf.assume("router hop %s (--assume-router-hop)", pf.assumedHop)
	case t.HopAssumed:
		pf.in.RouterHopSource = shapeAssumed
		pf.assume("router hop %.0f ms (no fit: %s); --assume-router-hop supplies one", 1000*t.Hop.Base, t.HopRefused)
	case t.HopFromRest:
		r := t.RestFit
		pf.assume("router rest %.0f ms + %.3g us a prompt token in place of the hop (no hop fit: %s): the router's mean "+
			"less both engines' over %d windows, half-life %s, at a mean prompt of %.0f; p10 %.0f ms, p90 %.0f ms; "+
			"non-streamed share %.4g at %.0f output tokens (%.0f ms of the mean at the windows' ITL); --assume-router-hop supplies one",
			1000*t.Hop.Base, 1e6*t.Hop.PerToken, t.HopRefused, r.Windows, r.HalfLife, r.PromptTokens, 1000*r.Low, 1000*r.High,
			r.Share, r.OutputTokens, 1000*r.Generation)
	}
	pf.in.RouterHopBaseSeconds, pf.in.RouterHopPerTokenSeconds = t.Hop.Base, t.Hop.PerToken
	pf.in.RouterHopHeldPromptTokens = t.Hop.HeldPromptTokens
}

// hopFromWindowMeans is R's source where it was learned on its router windows'
// means (slo.SwitchTTFTHopWindowMeans): the median window, held at the median
// prompt.
const hopFromWindowMeans = "measured, window means"

// termHoldsTransfer is T_xfer's source with a D priced: the term holds the pull.
const termHoldsTransfer = "held by the decode term, not priced"

// assumedMove is the move, either way, past which an assumed term is said to
// decide an answer. Stated: past it the operator should read the term first.
const assumedMove = 1.25

// noteAssumedTerm says on the assumed row when the decode term's assumed parts
// alone decide r: a refusal the fleet would answer, or a figure they move by
// assumedMove or more. price is the question asked of the fleet.
func (pf *pricedFleet) noteAssumedTerm(r whatif.Result, price func(whatif.TTFTFleet) whatif.Result) {
	if pf.refused != nil {
		return
	}
	plain, ok := whatif.WithoutAssumedTerms(pf.atServedWork(pf.fleet))
	if !ok {
		return
	}
	figure := func(r whatif.Result) float64 {
		switch v := r.(type) {
		case whatif.Answer:
			return v.Value
		case whatif.TTFT:
			return v.Seconds
		}
		return 0
	}
	with, without := figure(r), figure(price(plain))
	switch {
	case !(without > 0):
	case !(with > 0):
		pf.assume("an assumed decode term alone decides this refusal: without it the answer is %.4g", without)
	case with >= assumedMove*without || without >= assumedMove*with:
		pf.assume("an assumed decode term moves this answer from %.4g to %.4g", without, with)
	}
}

// flowControl is flow control as --flow-control states it, else inferred from
// its series: S1's rule with slo.flowControl unset. The CLI does not read that
// field, so a tier that declares the state is still inferred here. On carries
// the router's own gate (gate, slo.GateFlowControl): its thresholds and its
// prefill-stage caps, the defaults flagged where nothing was read.
func (pf *pricedFleet) flowControl(st *learnreplay.State, stated string, gate domain.FlowControlRead) {
	on := st.FlowControlSeries
	switch stated {
	case flowControlOn, flowControlOff:
		on = stated == flowControlOn
		pf.assume("flow control %s (--flow-control)", stated)
	}
	if on {
		pf.fleet.FlowControl = slo.GateFlowControl(whatif.FlowControl{State: whatif.FlowControlOn}, gate)
		pf.in.FlowControl = "on"
		if gate.Assumed != "" {
			pf.flags = append(pf.flags, flowControlThresholdsAssumed)
			pf.assume("flow-control thresholds %s and %s, the router's defaults, assumed: %s (--%s)",
				num(gate.QueueThreshold.Value), num(gate.KVThreshold.Value), gate.Assumed, routerConfigFlag)
			return
		}
		pf.assume("router flow-control gate priced: %s, the request TTL shown, not priced (--%s)", gate.Words(), routerConfigFlag)
		return
	}
	if stated == flowControlOff {
		pf.fleet.FlowControl = whatif.FlowControl{State: whatif.FlowControlOff}
		pf.in.FlowControl = "off"
		return
	}
	pf.fleet.FlowControl = whatif.FlowControl{State: whatif.FlowControlNoSeries}
	pf.in.FlowControl = "off, inferred"
	pf.assume("flow control off (no queue series)")
}

// The states --flow-control takes.
const (
	flowControlOn  = "on"
	flowControlOff = "off"
)

// routerPolicyNote says where the router's policy as its series read it
// (wireTTFT.RouterPolicy) contradicts --load-aware-router, stated is the
// flag's value. The flag still prices f; nothing is said where the series
// do not decide whether the router scores load.
func (pf *pricedFleet) routerPolicyNote(stated bool) {
	if pf.in.RouterPolicy == nil {
		return
	}
	aware, detected := pf.in.RouterPolicy.LoadAwareRouter()
	switch {
	case !detected || aware == stated:
	case stated:
		pf.assume("--load-aware-router stated, but the router's series read it not load-aware (%s)", pf.in.RouterPolicy.Policy)
	default:
		pf.assume("f priced without --load-aware-router, but the router's series read it load-aware (%s)", pf.in.RouterPolicy.Policy)
	}
}

// describe is the fleet's inputs, in a line.
func (pf *pricedFleet) describe() {
	p := pf.fleet.Prefill
	var b strings.Builder
	fmt.Fprintf(&b, "V_P %s ", num(round(p.VP)))
	switch {
	case pf.assumedVP && pf.in.VPLearned != nil:
		fmt.Fprintf(&b, "ASSUMED, learned %s", num(round(*pf.in.VPLearned)))
	case pf.assumedVP:
		b.WriteString("ASSUMED")
	case p.VPPromptTokens > 0:
		fmt.Fprintf(&b, "learned (%s, at %s tokens%s)", pf.in.VPOrigin, num(round(p.VPPromptTokens)),
			pf.wholeText(p.VPWholePromptTokens, p.VPPromptHitRate))
	default:
		fmt.Fprintf(&b, "learned (%s)", pf.in.VPOrigin)
	}
	fmt.Fprintf(&b, "; a %s; f %.4g (%s); N_p %d (%s)", pf.aText(), pf.in.Imbalance, pf.in.ImbalanceSource,
		p.Replicas, pf.in.ReplicasFrom)
	fmt.Fprintf(&b, "; prompt %s tokens (%s", num(round(p.PromptTokens)), pf.in.PromptSource)
	if pf.in.PromptFromCycle > 0 {
		fmt.Fprintf(&b, ", cycles %d-%d", pf.in.PromptFromCycle, pf.in.PromptToCycle)
	}
	b.WriteString(pf.wholeText(p.WholePromptTokens, p.PromptHitRate))
	b.WriteString(")")
	switch pf.in.DecodeSide {
	case "line":
		fmt.Fprintf(&b, "; decode by its line, term %s, hop %s", pf.in.DecodeTermSource, pf.in.RouterHopSource)
	case sideDecodeEngine:
		fmt.Fprintf(&b, "; decode engine TTFT %.1f ms at %s tokens, measured", 1000*pf.fleet.DecodeTTFT.Seconds, num(round(pf.fleet.DecodeTTFT.PromptTokens)))
	default:
		b.WriteString("; decode side omitted")
	}
	if rp := pf.in.RouterPolicy; rp != nil {
		fmt.Fprintf(&b, "; router %s (from its series)", rp.Policy)
	}
	pf.inputsText = b.String()
}

// wholeText is a whole prompt and its prefix-cache hit rate as the inputs
// row prints them beside a computed prompt, so a VPShapeMoved the hits
// raised (whatif.Prefill.prefixMoved) shows why. Empty where the whole
// prompt is unknown, or where neither V_P's nor the question's hit rate is
// above 0: the whole prompt then is the computed one, already printed.
func (pf *pricedFleet) wholeText(whole, hit float64) string {
	p := pf.fleet.Prefill
	if !(whole > 0) || !(max(p.PromptHitRate, p.VPPromptHitRate) > 0) {
		return ""
	}
	return fmt.Sprintf(", %s whole at a %.2f prefix hit rate", num(round(whole)), hit)
}

// aText is a as the inputs row prints it: the learned figure beside an
// assumed one, as for V_P.
func (pf *pricedFleet) aText() string {
	a := fmt.Sprintf("%.2f ms", 1000*pf.fleet.Prefill.FixedLatency)
	switch {
	case pf.assumedA && pf.in.FixedLatencyLearned != nil:
		return fmt.Sprintf("%s ASSUMED, learned %.2f ms", a, 1000**pf.in.FixedLatencyLearned)
	case pf.assumedA:
		return a + " ASSUMED"
	}
	return a + " learned"
}

// verdict is the words every TTFT figure prints beside it: the envelope's
// verdict on the figure, and each input the figure assumed.
func (pf *pricedFleet) verdict(on whatif.Validation) string {
	v := on.String()
	if pf.assumedVP {
		v += "; V_P ASSUMED"
	}
	if pf.assumedA {
		v += "; a ASSUMED"
	}
	return v
}

// busyFleetTTFTNote is the line every TTFT answer carries when a fleet's a
// came from engine prefill timing (aFromEngineTiming): such a fleet is busy
// at every load, and the busy-minute V_P it is priced on is a lower bound.
const busyFleetTTFTNote = "TTFT on a fleet that never goes quiet is not validated: prefill capacity V_P is a lower bound."

// busyFleetNote is busyFleetTTFTNote where some fleet's a came from engine
// prefill timing, and "" otherwise.
func busyFleetNote(fleets []*pricedFleet) string {
	if slices.ContainsFunc(fleets, func(pf *pricedFleet) bool { return slices.Contains(pf.flags, aFromEngineTiming) }) {
		return busyFleetTTFTNote
	}
	return ""
}

// footerNote is the fleets' closing note. The direction turns on the spread:
// the frozen table's assumed row was read at whatif.AssumedPromptCV, so a
// measured cv (the collector's Q1), or one --assume-prompt-cv states at any
// other figure, has only the sent spread's row to go by. Both rows were read at
// Poisson arrivals, so a stated Ca^2 has neither. A refused fleet read no spread
// of its own, but what its flags stated still rules out a row.
func footerNote(fleets []*pricedFleet) string {
	note := ttftNoteOpen + fmt.Sprintf(ttftNoteAssumed, num(whatif.AssumedPromptCV))
	switch {
	case slices.ContainsFunc(fleets, func(pf *pricedFleet) bool { return pf.in.ArrivalCV2 > 0 }):
		note = ttftNoteOpen + ttftNoteArrivals
		if slices.ContainsFunc(fleets, func(pf *pricedFleet) bool { return pf.in.ArrivalCV2 > 1 }) {
			note += ttftNoteBurst
		}
	case slices.ContainsFunc(fleets, func(pf *pricedFleet) bool {
		if pf.statedCV {
			return pf.in.PromptCV != whatif.AssumedPromptCV
		}
		return pf.refused == nil && !pf.fleet.Prefill.PromptCVAssumed
	}):
		note = ttftNoteOpen + ttftNoteMeasured
	}
	if slices.ContainsFunc(fleets, func(pf *pricedFleet) bool { return pf.assumedVP }) {
		note += " V_P ASSUMED."
	}
	if slices.ContainsFunc(fleets, func(pf *pricedFleet) bool { return pf.assumedA }) {
		note += " a ASSUMED."
	}
	if slices.ContainsFunc(fleets, func(pf *pricedFleet) bool { return pf.fleet.Prefill.VPFromPlateau }) {
		note += " V_P from the occupancy plateau (experimental, --" + vpPlateauFlag + "): every prefill and TTFT figure priced from it is OUTSIDE VALIDATED REGION."
	}
	if slices.ContainsFunc(fleets, func(pf *pricedFleet) bool { return pf.fleet.Prefill.ExperimentalTTFT }) {
		note += " Experimental TTFT model (--" + experimentalTTFTFlag + "): every prefill and TTFT figure is OUTSIDE VALIDATED REGION."
	}
	return note
}

// priced is the fleet's Result from price, or the refusal of an input with no
// source.
func (pf *pricedFleet) priced(price func(whatif.TTFTFleet) whatif.Result) whatif.Result {
	if pf.refused != nil {
		return *pf.refused
	}
	return pf.calmCycleHint(pf.floorFlags(pf.qualify(price(pf.atServedWork(pf.fleet)))))
}

// atServedWork is fl with V_P raised, with prefill-vp-at-served-work on
// (pf.vpAtServedOn), by the ratio that takes the prefill knee it gives, a knee
// on a lower bound of V_P, to the rate the prefill pods' sustained
// computed-token work serves at the prompt priced (servedKneeFloor's floor):
// the knee is linear in V_P, so the raised V_P gives the floor. The TTFT is
// then priced from the V_P the knee rests on. fl as it is with the switch
// off, a stated V_P, a knee on a V_P that is no lower bound, or a floor no
// higher than the knee.
func (pf *pricedFleet) atServedWork(fl whatif.TTFTFleet) whatif.TTFTFleet {
	ratio, ok := pf.servedRatio(fl.Prefill)
	if !ok {
		return fl
	}
	fl.Prefill = fl.Prefill.WithVP(fl.Prefill.VP * ratio)
	return fl
}

// servedRatio is the floor over the knee p gives (atServedWork), and whether
// V_P is raised by it.
func (pf *pricedFleet) servedRatio(p whatif.Prefill) (float64, bool) {
	if !pf.vpAtServedOn || pf.assumedVP || !(p.PromptTokens > 0) || !(p.VP > 0) {
		return 0, false
	}
	k, ok := whatif.PrefillKnee(p).(whatif.Answer)
	if !ok || !k.HasFlag(whatif.VPLowerBound) || !(k.Value > 0) {
		return 0, false
	}
	floor := pf.servedWork[p.Replicas] / p.PromptTokens
	if !whatif.Finite(floor) || !(floor > k.Value) {
		return 0, false
	}
	return floor / k.Value, true
}

// noteAtServedWork flags and says a V_P raised for the fleet as built.
func (pf *pricedFleet) noteAtServedWork() {
	if pf.refused != nil {
		return
	}
	ratio, ok := pf.servedRatio(pf.fleet.Prefill)
	if !ok {
		return
	}
	pf.flags = append(pf.flags, vpAtServedWork)
	pf.assume("V_P raised %.2fx for the TTFT, to %s tokens/s, with the knee floored at the prefill pods' served work: the TTFT is priced from the V_P that knee rests on, still a lower bound",
		ratio, num(round(pf.fleet.Prefill.VP*ratio)))
}

// floorFlags adds to a floor refusal what S1's side says of the floor: above the
// peak, a larger cv prices a shorter one.
func (pf *pricedFleet) floorFlags(r whatif.Result) whatif.Result {
	u, ok := r.(whatif.Unanswerable)
	if !ok || u.Reason != whatif.TargetBelowFloor || !slices.Contains(pf.flags, promptSpreadAbovePeak) {
		return r
	}
	u.Flags = append(slices.Clone(u.Flags), promptSpreadAbovePeak)
	return u
}

// qualify adds what the fleet says of an answer: the decode variant's flags
// where its line priced it, an assumed shape in any case, and the fleet's own.
func (pf *pricedFleet) qualify(r whatif.Result) whatif.Result {
	add := slices.Clone(pf.flags)
	if pf.pv != nil {
		if pf.fleet.Decode != nil {
			r = pf.pv.qualify(r)
			add = append(add, pf.pv.flags...)
		}
		if pf.pv.assumed() {
			add = append(add, whatif.AssumedShape)
		}
	}
	return withFlags(r, add)
}

// withFlags is r with each of add it does not carry; a refusal keeps only what
// its term rests on (Unanswerable.Flags).
func withFlags(r whatif.Result, add []whatif.Flag) whatif.Result {
	switch v := r.(type) {
	case whatif.Answer:
		v.Flags = mergeFlags(slices.Clone(v.Flags), add)
		return v
	case whatif.TTFT:
		v.Flags = mergeFlags(slices.Clone(v.Flags), add)
		return v
	}
	return r
}

// mergeFlags is flags with each of add it does not carry appended, in
// add's order. It appends to flags: clone a slice another result shares.
func mergeFlags(flags, add []whatif.Flag) []whatif.Flag {
	for _, fl := range add {
		if !slices.Contains(flags, fl) {
			flags = append(flags, fl)
		}
	}
	return flags
}

// knee is the prefill knee, or the refusal of its inputs.
func (pf *pricedFleet) knee() whatif.Result {
	return pf.answerRate(pf.modelKnee())
}

// modelKnee is the prefill knee as the model prices it, refused where it
// refuses; knee answers it with the switch on.
func (pf *pricedFleet) modelKnee() whatif.Result {
	if pf.refused != nil {
		return *pf.refused
	}
	price := func(fl whatif.TTFTFleet) whatif.Result { return whatif.PrefillKnee(fl.Prefill) }
	r := pf.servedKneeFloor(withSpan(price(pf.atServedWork(pf.fleet)), pf.corners(price)))
	if fb := pf.fleet.Fallback; fb != nil {
		// A knee read off the fallback's prefill is the fallback's.
		r = fb.Mark(r)
	}
	return r
}

// servedKneeFloor is r, a prefill knee, raised to the computed-token work
// the fleet's prefill pods sustained (whatif.ServedKneeFloor), at the work
// the replay kept (servedComputed, servedUnsteady). A V_P stated with
// --assume-vp is priced as given: its knee is not floored.
func (pf *pricedFleet) servedKneeFloor(r whatif.Result) whatif.Result {
	if pf.assumedVP {
		return r
	}
	return whatif.ServedKneeFloor(r, pf.fleet.Prefill, pf.servedComputed, pf.servedUnsteady)
}

// corners is the question asked of the fleet at each corner of the V_P and f
// sweep (whatif.SensitivityFleets); none on a fleet refused before pricing.
func (pf *pricedFleet) corners(price func(whatif.TTFTFleet) whatif.Result) []whatif.Result {
	if pf.refused != nil {
		return nil
	}
	defer pf.timing.Stage(whatifapi.StageCorners)()
	fleets := whatif.SensitivityFleets(pf.atServedWork(pf.fleet))
	out := make([]whatif.Result, len(fleets))
	for i, fl := range fleets {
		out[i] = price(fl)
	}
	return out
}

// withSpan is r with its span over the corners. A refusal has no figure to
// span, and stays as it is.
func withSpan(r whatif.Result, corners []whatif.Result) whatif.Result {
	switch v := r.(type) {
	case whatif.Answer:
		v.Sensitivity = whatif.SensitivitySpan(v.Value, corners)
		return v
	case whatif.TTFT:
		v.Sensitivity = whatif.SensitivitySpan(v.Seconds, corners)
		return v
	}
	return r
}

// sweptText names what the fleet's bands swept: one pod has one f.
func (pf *pricedFleet) sweptText() string {
	p := pf.fleet.Prefill
	if p.Replicas < 2 || p.Imbalance < 1 {
		return fmt.Sprintf("V_P +-%.0f%%", 100*whatif.SensitivityShare)
	}
	return fmt.Sprintf("V_P and f +-%.0f%%", 100*whatif.SensitivityShare)
}

// spanText prints a span in format, a refused corner in place of its worse
// side: the higher TTFT, or the lower rate.
func spanText(s *whatif.Sensitivity, format string, scale float64, worseIsHigh bool) string {
	if s == nil {
		return ""
	}
	lo, hi := fmt.Sprintf(format, scale*s.Lo), fmt.Sprintf(format, scale*s.Hi)
	switch {
	case s.Refused == "":
	case worseIsHigh:
		hi = string(s.Refused)
	default:
		lo = string(s.Refused)
	}
	return fmt.Sprintf("[%s .. %s]", lo, hi)
}

// operatingTTFT is question 2's TTFT on one fleet.
type operatingTTFT struct {
	fleet *pricedFleet
	q     ttftQuestion
	// knee is the prefill knee, and ttft the answer at rate.
	knee, ttft whatif.Result
	// rateSpan is the span of a rate the prefill knee set, nil on any other:
	// the knee's, at the headroom.
	rateSpan *whatif.Sensitivity
	// prefillBinds says the prefill knee set the operating rate: it is the
	// lower of the two, and no rate was given.
	prefillBinds bool
	rate         float64
}

// atOperatingPoint prices the fleet at --rate, or at the headroom times the
// lower of the roles' knees. It leaves query as it is unless the prefill knee
// binds, and then it asks for that rate: the fleet's operating point is one
// rate, and the TPOT is read at it.
func (pf *pricedFleet) atOperatingPoint(q ttftQuestion, query whatif.ReplicasQuery, given *float64, headroom float64, decodeKnee whatif.Result) (operatingTTFT, whatif.ReplicasQuery) {
	o := operatingTTFT{fleet: pf, q: q, knee: pf.knee()}
	pk, ok := o.knee.(whatif.Answer)
	if ok && given == nil && !(pk.Value > 0) && pk.HasFlag(whatif.AnsweredRefusal) {
		// A knee answered at 0 (nothing known) sets no operating rate: the
		// TTFT there is the model's refusal of the knee, answered too.
		o.ttft = whatif.AnswerRefusedLatency(pf.modelKnee(), 0, true)
		return o, query
	}
	if !ok && given == nil {
		o.ttft = o.knee
		return o, query
	}
	if given != nil {
		o.rate = *given
		pf.in.RateSource = "--rate"
	} else {
		lowest := pk.Value
		dk, decoded := decodeKnee.(whatif.Answer)
		o.prefillBinds = !decoded || pk.Value < dk.Value
		pf.in.RateSource = sourcePrefillKnee
		if !o.prefillBinds {
			lowest = dk.Value
			pf.in.RateSource = "headroom x decode knee"
		}
		o.rate = headroom * lowest
		if o.prefillBinds {
			query.Rate, query.Headroom = o.rate, 0
		}
		if o.prefillBinds && pk.Sensitivity != nil {
			o.rateSpan = &whatif.Sensitivity{Lo: headroom * pk.Sensitivity.Lo, Hi: headroom * pk.Sensitivity.Hi}
			if decoded {
				// The rate is the headroom on the lower knee: past the decode
				// knee a better V_P raises nothing.
				o.rateSpan.Hi = min(o.rateSpan.Hi, headroom*dk.Value)
			}
		}
	}
	pf.in.Rate = &o.rate
	price := func(fl whatif.TTFTFleet) whatif.Result { return whatif.TTFTAt(fl, o.rate, q.q) }
	o.ttft = withSpan(pf.priced(price), pf.corners(price))
	pf.noteAssumedTerm(o.ttft, price)
	o.knee = settled(o.knee, pf.kneeValidation(o.knee))
	o.ttft = pf.answerTTFT(settled(o.ttft, pf.ttftValidation(q.q, o.rate, o.ttft)), o.rate, q.q)
	pf.roleSizing(o.rate)
	return o, query
}

// results is the Results the exit code reads.
func (o operatingTTFT) results() []whatif.Result { return []whatif.Result{o.knee, o.ttft} }

// onDecode is a decode figure read at the operating rate. A rate the prefill
// knee set rests on V_P, so a figure read at it carries the flags the knee
// does: it is no more validated than that rate.
func (o operatingTTFT) onDecode(r whatif.Result) whatif.Result {
	if k, ok := o.knee.(whatif.Answer); ok && o.prefillBinds {
		return withFlags(r, k.Flags)
	}
	return r
}

// onRate is the operating rate with its span, where the prefill knee set it.
func (o operatingTTFT) onRate(r whatif.Result) whatif.Result {
	if a, ok := r.(whatif.Answer); ok && o.rateSpan != nil {
		a.Sensitivity = o.rateSpan
		return a
	}
	return r
}

// decodeNote is what a decode row read at the operating rate adds to its
// basis: nothing unless the prefill knee set that rate.
func (o *operatingTTFT) decodeNote() string {
	if o == nil || !o.prefillBinds {
		return ""
	}
	return "; at the prefill knee's rate"
}

// boundDecodeKneeAsRefused names a fleet held, with a TPOT asked, at decode's
// knee answered as refused (decodeHold.answered) under the rate decode's row
// reads off the point knee.
const boundDecodeKneeAsRefused whatif.Bound = "decode knee held as refused"

// boundEndToEnd names a fleet bound by the TTFT target asked, end to end.
func boundEndToEnd(q ttftQuestion) whatif.Bound { return whatif.Bound(q.label() + ", end to end") }

// boundDecode names a fleet bound by decode's own rate d, by what bounds d.
func boundDecode(d whatif.Answer) whatif.Bound {
	return whatif.Bound("decode " + boundText(d.Basis.BoundBy))
}

// fleetRate is question 1's fleet row: the smaller of the roles' rates and
// the operating point of the lower knee. decode is nil when no TPOT was
// asked and decode's knee prices (kneeRefusal). hold is what decode's knee
// holds the fleet under (holdFor), with a TPOT asked or not, and the
// operating point is headroom times the lower of it and the TTFT's knee:
// decode's own rate is capped at headroom times its point knee, and the
// hold at its banded safe edge. The TTFT's knee holds
// decode's only where the TTFT prices decode's part on the line: on the
// decode engine's measured TTFT (whatif.DecodeEngineMeasured) it is
// prefill's alone, and without decode's knee nothing would hold the fleet
// under it. A hold that stands in for a refused knee carries its flags
// whether or not it binds. With a TPOT asked, such a hold binding under
// decode's own rate (read off the point knee) is named beside the cap
// (boundDecodeKneeAsRefused), so the fleet's row says why it is under the
// decode row's. A hold refused (decodeHold.refused) is the fleet's
// refusal first, with a TPOT asked or not, as the plan's cap names decode's
// knee first (whatifapi curveSet.capRefusal); then a role's refusal,
// decode's first. A limit at no rate above 0 (always answer's, in place of
// a refusal) names the refusal of the bound that holds it there last, so
// that the refusal it is written as (whatif.RefusalAnswered) is that
// bound's, in the cap's order: decode's knee held at 0, then the TTFT's,
// then decode's own rate (atNothing).
//
// The TTFT's knee is read with prefill, the prefill knee, by the rule the
// plan's cap reads it by (whatifapi.HeldPrefillKnee): held to the prefill
// knee, which it can pass on a rate fallback or an always-answer at-least
// rate; and where the TTFT's knee reads no finite positive rate, the
// prefill knee holds the fleet in its place, if it reads one. prefill may
// be nil: the TTFT's knee alone.
func fleetRate(q ttftQuestion, headroom float64, decode whatif.Result, hold decodeHold, ttft, prefill whatif.Result) whatif.Result {
	if hold.refused != nil {
		// With a TPOT asked or not: decode's rate is read off the point
		// knee, which holds no fleet the knee itself refuses.
		return *hold.refused
	}
	if u, ok := decode.(whatif.Unanswerable); ok {
		return u
	}
	d, decodePriced := decode.(whatif.Answer)
	t, ok := ttft.(whatif.Answer)
	if !ok {
		return ttft
	}
	type bound struct {
		rate float64
		by   whatif.Bound
	}
	// knee is the prefill side's knee (whatifapi.HeldPrefillKnee): the
	// TTFT's held to the prefill knee, else the prefill knee where that
	// reads a finite positive rate, else the TTFT's as it stands (0 or
	// NaN, refused below).
	knee := t.Basis.TTFT.KneeRate
	if k, ok := whatifapi.HeldPrefillKnee(whatifapi.TTFTKnee(t), prefill).(whatif.Answer); ok && whatif.FinitePositive(k.Value) {
		knee = k.Value
	}
	bounds := []bound{{headroom * knee, whatif.BoundOperatingPoint},
		{t.Value, boundEndToEnd(q)}}
	flags := slices.Clone(t.Flags)
	// band is decode's calibrated band (decodeHold.band), carried with its
	// flags so the fleet's figure shows the knee's uncertainty.
	var band *whatif.FallbackBand
	// The hold applies with a TPOT asked too: decode's rate is capped at
	// headroom times the point knee (RateForTPOT), over headroom times the
	// band's safe edge where the band reaches under the point.
	heldAsRefused := false
	// holdAtNothing is decode's knee held as refused at no rate above 0
	// (always answer, nothing served): it holds the fleet at 0 over every
	// other bound, one at no rate (NaN) included, as the cap names decode's
	// refusal first.
	holdAtNothing := hold.set && hold.answered && !(headroom*hold.rate > 0)
	if hold.set {
		binds := headroom*hold.rate < bounds[0].rate || (holdAtNothing && math.IsNaN(bounds[0].rate))
		if binds {
			bounds[0].rate = headroom * hold.rate
		}
		if binds || hold.answered {
			flags = mergeFlags(flags, hold.flags)
			band = hold.band
		}
		heldAsRefused = binds && hold.answered
	}
	if decodePriced {
		if heldAsRefused && bounds[0].rate < d.Value {
			// Decode's row reads its rate off the point knee, the fleet is
			// held under it at the knee answered as refused (its safe edge
			// not known): the safe side, named beside the cap so the
			// fleet's figure says why it is under decode's.
			bounds = slices.Insert(bounds, 1, bound{bounds[0].rate, boundDecodeKneeAsRefused})
		}
		bounds = append(bounds, bound{d.Value, boundDecode(d)})
		flags = mergeFlags(flags, d.Flags)
		band = d.Basis.DecodeBand
	}
	// A bound at no rate (NaN, as a TTFT knee read at none gives) leaves
	// the fleet's limit unknown: min would carry the NaN through as the
	// limit. So would bounds all infinite.
	lowest := math.Inf(1)
	for _, b := range bounds {
		if math.IsNaN(b.rate) && holdAtNothing {
			continue
		}
		if math.IsNaN(b.rate) {
			return whatif.Unanswerable{Reason: whatif.NoCapacity, Flags: flags,
				Detail: fmt.Sprintf("the fleet's %s reads no rate (NaN): its limit is not known", b.by)}
		}
		lowest = min(lowest, b.rate)
	}
	if math.IsInf(lowest, 0) {
		return whatif.Unanswerable{Reason: whatif.NoCapacity, Flags: flags,
			Detail: fmt.Sprintf("the fleet's every bound reads %g r/s, no finite rate: its limit is not known", lowest)}
	}
	if !(lowest > 0) {
		var at []whatif.Flag
		switch {
		case holdAtNothing:
			at = hold.flags
		case !(headroom*knee > 0) || !(t.Value > 0):
			at = t.Flags
		case decodePriced:
			at = d.Flags
		}
		var ok bool
		if flags, ok = atNothing(flags, at); !ok {
			return whatif.Unanswerable{Reason: whatif.NoCapacity, Flags: flags,
				Detail: fmt.Sprintf("the fleet's limit reads %g r/s, and the bound that holds it there stands in for no refusal: its limit is not known", lowest)}
		}
	}
	a := whatif.Answer{Value: lowest, Flags: flags}
	if band != nil {
		b := *band
		a.Basis.DecodeBand = &b
	}
	for _, b := range bounds {
		if b.rate == lowest {
			a.Basis.BoundBy = append(a.Basis.BoundBy, b.by)
		}
	}
	return a
}

// atNothing is flags, a fleet limit's at no rate above 0, with the refusal
// flag of at, the flags of the bound that holds it there, moved last: the
// refusal the limit is written as (whatif.RefusalAnswered reads the last)
// is that bound's. ok is false where at names no refusal: the bound is at
// no rate for no refusal always answer answered.
func atNothing(flags, at []whatif.Flag) ([]whatif.Flag, bool) {
	var reason whatif.Flag
	for _, f := range at {
		if _, ok := whatif.ReasonOf(f); ok {
			reason = f
		}
	}
	if reason == "" || !slices.Contains(at, whatif.AnsweredRefusal) {
		return flags, false
	}
	out := slices.DeleteFunc(slices.Clone(flags), func(f whatif.Flag) bool { return f == reason })
	if !slices.Contains(out, whatif.AnsweredRefusal) {
		out = append(out, whatif.AnsweredRefusal)
	}
	return append(out, reason), true
}

// msText is a duration in seconds, in milliseconds.
func msText(s float64) string { return fmt.Sprintf("%.1f ms", 1000*s) }

// ttftBoundText names what set a TTFT rate, the target by its percentile.
func ttftBoundText(q ttftQuestion, by []whatif.Bound) string {
	parts := make([]string, len(by))
	for i, b := range by {
		parts[i] = string(b)
		if b == whatif.BoundTTFT {
			parts[i] = q.label()
		}
	}
	return strings.Join(parts, ", ")
}

// writeInputs prints the fleet's inputs and every assumed one, under an
// indent.
func (pf *pricedFleet) writeInputs(b *strings.Builder, inputsLabel, assumedLabel string) {
	if pf.inputsText != "" {
		fmt.Fprintf(b, "%s%s\n", inputsLabel, pf.inputsText)
	}
	if len(pf.in.Assumed) > 0 {
		fmt.Fprintf(b, "%s%s\n", assumedLabel, strings.Join(pf.in.Assumed, "; "))
	}
}

// kneeBasis spells the prefill knee: N_p x V_P x (1 - margin) / (f x prompt),
// V_P at the prompt asked, read back from the knee, so it is the V_P priced
// (rescaled along P1's curve, where it was) and not the one learned.
func (pf *pricedFleet) kneeBasis(knee float64) string {
	p := pf.fleet.Prefill
	vp := knee * pf.in.Imbalance * p.PromptTokens / float64(p.Replicas) / (1 - p.VPMargin)
	margin := ""
	if p.VPMargin > 0 {
		margin = fmt.Sprintf(" x (1 - %s margin)", num(p.VPMargin))
	}
	return fmt.Sprintf("N_p %d x V_P %s%s / (f %.4g x %s tokens); %s", p.Replicas, num(round(vp)), margin,
		pf.in.Imbalance, num(round(p.PromptTokens)), pf.verdict(pf.kneeValidation(pf.knee())))
}

// writeRows prints question 2's TTFT rows.
func (o operatingTTFT) writeRows(b *strings.Builder) {
	pf := o.fleet
	if k, ok := o.knee.(whatif.Answer); ok {
		rate, basis := rateText(k.Value), pf.kneeBasis(k.Value)
		if k.HasFlag(whatif.KneeAtServedWork) {
			basis = servedWorkWords(k.Value, pf.fleet.Prefill.PromptTokens) + "; " + pf.verdict(pf.kneeValidation(k))
		}
		if k.HasFlag(whatif.KneeAtServedWork) || pf.fleet.Prefill.VPServedOnly && !pf.assumedVP {
			// As at-replicas prints a lower-bound knee (#280): at least its
			// rate. A knee from another lower bound prints as before.
			rate, basis = ">="+rate, basis+"; at least: V_P is a lower bound"
		}
		row(b, "prefill knee", rate, spanText(k.Sensitivity, "%.2f", 1, false), basis)
	}
	switch v := o.ttft.(type) {
	case whatif.TTFT:
		row(b, o.q.label(), msText(v.Seconds), spanText(v.Sensitivity, "%.1f", 1000, true), "end to end; "+pf.verdict(pf.ttftValidation(o.q.q, o.rate, o.ttft)))
		fmt.Fprintf(b, "%-16s(bands: %s, a sweep, not a confidence interval)\n", "", pf.sweptText())
		if msText(v.Independent) != msText(v.Seconds) {
			fmt.Fprintf(b, "%-16s(%s if prefill and decode waits were independent)\n", "", msText(v.Independent))
		}
		fmt.Fprintf(b, "%-16s(floor %s, pooled %s, worst pod utilization %.3f)\n", "", msText(v.Floor), msText(v.Pooled), v.PrefillUtilization)
		if ns := v.NonStreamed; ns != nil {
			row(b, "non-streamed", nonStreamedValue(*ns), "", nonStreamedBasis(*ns))
		}
	case whatif.Unanswerable:
		fmt.Fprintf(b, "%-16s%s\n", o.q.label(), refusedText(v))
	}
	pf.writeInputs(b, fmt.Sprintf("%-16s", "ttft inputs"), fmt.Sprintf("%-16s", "assumed"))
}

// writeRateRows prints question 1's prefill and fleet rows, for layout's
// columns.
func writeRateRows(b *strings.Builder, layout string, pf *pricedFleet, fleets int, q ttftQuestion, ttft, fleet whatif.Result) {
	role := pf.label(rolePrefill, fleets)
	switch r := ttft.(type) {
	case whatif.Answer:
		fmt.Fprintf(b, layout, role, rateText(r.Value), ttftBoundText(q, r.Basis.BoundBy), pf.sweptBasis(q.q, r, ttft))
	case whatif.Unanswerable:
		fmt.Fprintf(b, "%-9s%s\n", role, refusedText(r))
	}
	pf.writeInputs(b, fmt.Sprintf("%-9sinputs ", ""), fmt.Sprintf("%-9sassumed ", ""))
	role = pf.label("fleet", fleets)
	switch r := fleet.(type) {
	case whatif.Answer:
		fmt.Fprintf(b, layout, role, rateText(r.Value), boundText(r.Basis.BoundBy), pf.sweptBasis(q.q, r, ttft))
	case whatif.Unanswerable:
		fmt.Fprintf(b, "%-9s%s\n", role, refusedText(r))
	}
}

// sweptBasis is a rate's basis on question 1: the verdict and the rate's span.
func (pf *pricedFleet) sweptBasis(q float64, a whatif.Answer, role whatif.Result) string {
	return fmt.Sprintf("%s %s at %s", pf.verdict(pf.rateValidation(q, a, role)), spanText(a.Sensitivity, "%.2f", 1, false), pf.sweptText())
}
