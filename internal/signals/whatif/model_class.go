package whatif

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/balance"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// This file chooses the latency models a fleet is priced with by its class:
// the TTFT model (the rank mixture's variant QueueRankMixtureNLLine with
// both its modes, or the planner's classic model) and the TPOT percentile
// model (the per-request distributions, or the classic percentiles). A
// model is used only on a class cell where it was shown better
// (ModelByClass); every other class is classic. An explicit flag or request
// overrides the table.
//
// It is shared so that the controller reads the same table: the slo
// analyzer's v2 learners choose their models here, behind the slo switch
// slo-class-table, which the controller's constructor turns on (issue
// #169). Both read the axes the table keys on with one reader
// (ClassSignals.ReadRoles).

// The class axes, with the class matrix's names: the columns of the
// per-class validation study's classifier, and L, the fit window, which
// that study derives (issues #499 to #503).
const (
	// ClassAxisRoles is R: "pd", "agg", "decode-only" or "unknown"
	// (classRolesOf).
	ClassAxisRoles = "R"
	// ClassAxisMoE is M: "dense", "moe-tp", "moe-ep" or "unknown", the MoE
	// class of the prefill role's engine (the decode role's without one).
	ClassAxisMoE = "M"
	// ClassAxisAttention is A: "full", "mla", "sliding-window", "hybrid"
	// or "unknown", the same engine's attention kind.
	ClassAxisAttention = "A"
	// ClassAxisStepBudget is B: the same engine's step budget binding
	// class (capacity.StepTokens.Binding): "binds", "does-not-bind" or
	// "unknown".
	ClassAxisStepBudget = "B"
	// ClassAxisRouter is P: what the router scores (the policy
	// balance.DetectRouterPolicy names): "both", "cache", "load", "none" or
	// "unknown".
	ClassAxisRouter = "P"
	// ClassAxisVP is V, how the classic model's TTFT figures read V_P.
	// An outcome axis (OutcomeClassAxes).
	ClassAxisVP = "V"
	// ClassAxisFloor is F: the decode line's floor below the band (the
	// line's own intercept on a line not pinned on the default): "hi" at
	// ClassFloorHiSeconds or more, "lo" under it, "none" with neither.
	ClassAxisFloor = "F"
	// ClassAxisLoopGain is G, the decode loop gain at the knee. An outcome
	// axis.
	ClassAxisLoopGain = "G"
	// ClassAxisFillSpread is W, the fill spread of the fit window's decode
	// rows. An outcome axis.
	ClassAxisFillSpread = "W"
	// ClassAxisTier is T: "tier" where the prefill side's cached tokens
	// come from a tier outside the GPU (the tier load a window reads,
	// PromptWindow.TierLoad), "none" otherwise.
	ClassAxisTier = "T"
	// ClassAxisPods is N: "multi" for a median of more than one prefill
	// pod over the source's cycles (decode pods on an aggregated fleet),
	// "single" for one, "unknown" where none was read.
	ClassAxisPods = "N"
	// ClassAxisTransfer is X: "transfer" for a backtest whose fit fleet's
	// pod count (N's) differs from its test's, "same" where they agree or
	// one source is split, "unknown" elsewhere (ClassOfBacktest).
	ClassAxisTransfer = "X"
	// ClassAxisFitWindow is L: "long" for a fit window of ClassLongFitWindow
	// or more, "short" under it, "unknown" where the window was not read
	// (either end zero): no entry keyed on L holds such a fleet.
	ClassAxisFitWindow = "L"
)

// ClassAxes is every axis, in the classifier's column order, then L.
var ClassAxes = []string{ClassAxisRoles, ClassAxisMoE, ClassAxisAttention, ClassAxisStepBudget, ClassAxisRouter, ClassAxisVP,
	ClassAxisFloor, ClassAxisLoopGain, ClassAxisFillSpread, ClassAxisTier, ClassAxisPods, ClassAxisTransfer, ClassAxisFitWindow}

// ClassUnknown is an axis whose signal was not read.
const ClassUnknown = "unknown"

// ClassAxisValues is every value each axis takes, as the classifier names
// them.
var ClassAxisValues = map[string][]string{
	ClassAxisRoles:      {"pd", "agg", "decode-only", ClassUnknown},
	ClassAxisMoE:        {"dense", "moe-tp", "moe-ep", ClassUnknown},
	ClassAxisAttention:  {"full", "mla", "sliding-window", "hybrid", ClassUnknown},
	ClassAxisStepBudget: {"binds", "does-not-bind", ClassUnknown},
	ClassAxisRouter:     {"both", "cache", "load", "none", ClassUnknown},
	ClassAxisVP:         {"learned", "lb-queued", "lb-never", "U"},
	ClassAxisFloor:      {"hi", "lo", "none"},
	ClassAxisLoopGain:   {"high", "low", "unread"},
	ClassAxisFillSpread: {"spread", "no-spread", "thin", "error"},
	ClassAxisTier:       {"tier", "none"},
	ClassAxisPods:       {"multi", "single", ClassUnknown},
	ClassAxisTransfer:   {"transfer", "same", ClassUnknown},
	ClassAxisFitWindow:  {"long", "short", ClassUnknown},
}

// OutcomeClassAxes are the axes read from what a model priced, not from
// the fleet: V from the classic model's TTFT figures, G from the loop
// gain's TPOT figures, W from the fit rows' fill against the window
// classifier. A cell on one names a class only after pricing it, so it
// cannot choose the model that prices: a verdict on such a cell is not
// eligible for the table (ValidateModelTable), and ClassOf leaves them
// out.
var OutcomeClassAxes = []string{ClassAxisVP, ClassAxisLoopGain, ClassAxisFillSpread}

// ClassLongFitWindow is the shortest fit window L reads long: the study's
// 12 h, the rank mixture's default shortest fit window.
const ClassLongFitWindow = 12 * time.Hour

// ClassFloorHiSeconds is where F reads hi: the default intercept B,
// itl.DefaultBaselineSec.
const ClassFloorHiSeconds = itl.DefaultBaselineSec

// ModelOff is the model asked for, or a table entry's, that prices with
// the classic model: the value of --experimental-ttft=off and
// --experimental-tpot=off, and of the API's ttftModel and tpotModel.
const ModelOff = "off"

// ModelClass is a fleet's value on each axis the planner reads, by axis
// name: every axis of ClassAxes but OutcomeClassAxes.
type ModelClass map[string]string

// String is the class as the class matrix names it, axis by axis in
// ClassAxes's order: "R=pd M=dense A=full B=unknown ...".
func (c ModelClass) String() string {
	parts := make([]string, 0, len(c))
	for _, a := range ClassAxes {
		if v, ok := c[a]; ok {
			parts = append(parts, a+"="+v)
		}
	}
	return strings.Join(parts, " ")
}

// ClassSignals is what the planner reads a fleet's class from, the same
// signals the study's classifier reads.
type ClassSignals struct {
	// PrefillRole says a prefill variant is priced, and DecodeRole is the
	// decode variant's role (domain.RoleDecode, RoleBoth; "" where it is
	// not known, read as aggregated without a prefill role).
	PrefillRole bool
	DecodeRole  string
	// PrefillPods and DecodePods are the median serving pods of each role
	// over the source's cycles, below 0 where none was read.
	PrefillPods, DecodePods float64
	// MoE and Attention are the engine's MoE class and attention kind: the
	// prefill variant's engine, the decode variant's without one.
	MoE       capacity.MoEClass
	Attention capacity.AttentionKind
	// StepBudgetBinding is the same engine's step budget binding class,
	// "" where none was read.
	StepBudgetBinding string
	// RouterPolicy is the router's policy (balance.RouterPolicy.Policy),
	// "" where none was read.
	RouterPolicy string
	// FloorSeconds is the decode line's floor below the band, 0 with none;
	// LineTier and LineB the line's tier and intercept B.
	FloorSeconds float64
	LineTier     string
	LineB        float64
	// TierLoad says the prefill side reads cached tokens from a tier
	// outside the GPU, at least whatif.MinTierShare of the prompt, every
	// one of them with its transfer measured.
	TierLoad bool
	// From and To are the window the models fit on.
	From, To time.Time
}

// RoleClassAxes is the axes ReadRoles reads: R, N and L. The controller's
// slo analyzer reads no other, so the table keys on these alone while it
// reads the table (a test holds that).
var RoleClassAxes = []string{ClassAxisRoles, ClassAxisPods, ClassAxisFitWindow}

// ReadRoles sets the signals R, N and L are read from: whether a prefill
// variant is priced (prefillRole), the decode variant's role (""
// unknown), each role's serving pods at every cycle (-1 at a cycle that
// did not name the variant; nil none read), and the window the models fit
// on. The capacity planner reads them off its replayed state, and the
// controller's slo analyzer off its v2 learners' window, both here, so
// that the two read a fleet's class the same.
func (s *ClassSignals) ReadRoles(prefillRole bool, decodeRole string, prefillServing, decodeServing []int, from, to time.Time) {
	s.PrefillRole, s.DecodeRole, s.From, s.To = prefillRole, decodeRole, from, to
	s.PrefillPods, s.DecodePods = -1, MedianPods(decodeServing)
	if prefillRole {
		s.PrefillPods = MedianPods(prefillServing)
	}
}

// moeClassNames maps an engine's MoE class onto the class matrix's M.
var moeClassNames = map[capacity.MoEClass]string{capacity.MoEDense: "dense", capacity.MoETensorParallel: "moe-tp",
	capacity.MoEExpertParallel: "moe-ep"}

// routerPolicyNames maps the router's policy onto the class matrix's P;
// every other policy reads unknown, as the classifier reads it.
var routerPolicyNames = map[string]string{
	balance.PolicyCacheAndLoadAware: "both", balance.PolicyCacheAware: "cache", balance.PolicyCacheAwareLoadNotDetected: "cache",
	balance.PolicyLoadAware: "load", balance.PolicyLoadAwareCacheNotDetected: "load", balance.PolicyNotDetected: "none",
}

// ClassOf is the class of the fleet s reads: every axis the planner reads,
// with X unknown (ClassOfBacktest sets it).
func ClassOf(s ClassSignals) ModelClass {
	c := ModelClass{
		ClassAxisRoles:      classRolesOf(s),
		ClassAxisMoE:        valueOr(moeClassNames[s.MoE]),
		ClassAxisAttention:  s.Attention.String(),
		ClassAxisStepBudget: valueOr(s.StepBudgetBinding),
		ClassAxisRouter:     valueOr(routerPolicyNames[s.RouterPolicy]),
		ClassAxisFloor:      floorOf(s),
		ClassAxisTier:       "none",
		ClassAxisPods:       podsClass(PodsOf(s)),
		ClassAxisTransfer:   ClassUnknown,
		ClassAxisFitWindow:  fitWindowOf(s.From, s.To),
	}
	if s.TierLoad {
		c[ClassAxisTier] = "tier"
	}
	return c
}

// ClassOfBacktest is the class of a backtest's test fleet, fitted on fit:
// L is the fit's window, and X compares the two fleets' pod counts, same
// where one source is split (sameSource).
func ClassOfBacktest(fit, test ClassSignals, sameSource bool) ModelClass {
	c := ClassOf(test)
	c[ClassAxisFitWindow] = fitWindowOf(fit.From, fit.To)
	fp, tp := PodsOf(fit), PodsOf(test)
	switch {
	case sameSource:
		c[ClassAxisTransfer] = "same"
	case fp < 0 || tp < 0:
	case fp == tp:
		c[ClassAxisTransfer] = "same"
	default:
		c[ClassAxisTransfer] = "transfer"
	}
	return c
}

// valueOr is v, unknown for "".
func valueOr(v string) string {
	if v == "" {
		return ClassUnknown
	}
	return v
}

// classRolesOf is R: pd with a prefill role that served pods (the median over
// the cycles above 0, or not read), agg with a prefill role that served
// none or none at all, decode-only for a decode variant alone.
func classRolesOf(s ClassSignals) string {
	switch {
	case s.PrefillRole && s.PrefillPods != 0:
		return "pd"
	case s.PrefillRole:
		return "agg"
	case domain.CanonicalRole(s.DecodeRole) == domain.RoleDecode:
		return "decode-only"
	}
	return "agg"
}

// PodsOf is N's count: the median prefill pods where above 0, else the
// median decode pods; below 0 where neither was read.
func PodsOf(s ClassSignals) float64 {
	if s.PrefillRole && s.PrefillPods > 0 {
		return s.PrefillPods
	}
	return s.DecodePods
}

// podsClass is N of a pod count.
func podsClass(n float64) string {
	switch {
	case n > 1:
		return "multi"
	case n == 1:
		return "single"
	}
	return ClassUnknown
}

// floorOf is F: the floor below the band, or, on a line not pinned on the
// default intercept, the line's own B.
func floorOf(s ClassSignals) string {
	f := s.FloorSeconds
	if !(f > 0 && !math.IsInf(f, 0)) && s.LineTier != itl.TierPinnedB {
		f = s.LineB
	}
	switch {
	case !(f > 0 && !math.IsInf(f, 0)):
		return "none"
	case f >= ClassFloorHiSeconds:
		return "hi"
	}
	return "lo"
}

// fitWindowOf is L of the window from to to.
func fitWindowOf(from, to time.Time) string {
	if from.IsZero() || to.IsZero() {
		return ClassUnknown
	}
	if to.Sub(from) >= ClassLongFitWindow {
		return "long"
	}
	return "short"
}

// MedianPods is the median of counts, each -1 where the cycle did not name
// the variant (skipped); -1 with none.
func MedianPods(counts []int) float64 {
	xs := make([]float64, 0, len(counts))
	for _, n := range counts {
		if n >= 0 {
			xs = append(xs, float64(n))
		}
	}
	if len(xs) == 0 {
		return -1
	}
	sort.Float64s(xs)
	m := len(xs) / 2
	if len(xs)%2 == 1 {
		return xs[m]
	}
	return (xs[m-1] + xs[m]) / 2
}

// ClassTerm is one axis=value pair of a class cell.
type ClassTerm struct {
	Axis, Value string
}

// ClassCell is a conjunction of axis=value pairs: a fleet is in the cell
// where its class has every pair. The cell the study names "R=pd,L=long"
// is two terms; "M=moe-ep" is one.
type ClassCell []ClassTerm

// ParseClassCell is the cell s names: "R=pd" or "R=pd,L=long", the pairs
// separated by commas, spaces around them ignored. Every axis is one of
// ClassAxes, named once, with one of its ClassAxisValues.
func ParseClassCell(s string) (ClassCell, error) {
	var k ClassCell
	for _, part := range strings.Split(s, ",") {
		a, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		a, v = strings.TrimSpace(a), strings.TrimSpace(v)
		if !ok || a == "" || v == "" {
			return nil, fmt.Errorf("class cell %q: %q is not axis=value", s, part)
		}
		values, known := ClassAxisValues[a]
		if !known {
			return nil, fmt.Errorf("class cell %q: axis %q, want one of %s", s, a, strings.Join(ClassAxes, " "))
		}
		if !slices.Contains(values, v) {
			return nil, fmt.Errorf("class cell %q: %s=%q, want one of %s", s, a, v, strings.Join(values, ", "))
		}
		if slices.ContainsFunc(k, func(t ClassTerm) bool { return t.Axis == a }) {
			return nil, fmt.Errorf("class cell %q: axis %s named twice", s, a)
		}
		k = append(k, ClassTerm{Axis: a, Value: v})
	}
	slices.SortFunc(k, func(x, y ClassTerm) int { return slices.Index(ClassAxes, x.Axis) - slices.Index(ClassAxes, y.Axis) })
	return k, nil
}

// MustClassCell is ParseClassCell for a cell written in code; it panics on
// an error, which TestModelByClass_TableIsValid catches first.
func MustClassCell(s string) ClassCell {
	k, err := ParseClassCell(s)
	if err != nil {
		panic(err)
	}
	return k
}

// String is the cell as the study names it, its axes in ClassAxes's order:
// "R=pd,L=long".
func (k ClassCell) String() string {
	parts := make([]string, len(k))
	for i, t := range k {
		parts[i] = t.Axis + "=" + t.Value
	}
	return strings.Join(parts, ",")
}

// Matches is whether a fleet of class c is in the cell. An axis the
// planner does not read (OutcomeClassAxes) matches no fleet.
func (k ClassCell) Matches(c ModelClass) bool {
	for _, t := range k {
		if v, ok := c[t.Axis]; !ok || v != t.Value {
			return false
		}
	}
	return true
}

// ClassModels is one entry of the table: on every fleet in Cell, TTFT is
// priced with TTFT and the TPOT percentiles with TPOT. Each is the model
// (QueueRankMixtureNLLine with both its modes, or QueueRankMixture as
// shipped; TPOTRenewalLognormal or TPOTPerLengthMixture), ModelOff for the
// classic one (a "not better" verdict on a cell inside one that is
// better), or "" where the entry holds no verdict on that latency.
// Evidence cites the verdict that earned the entry: the per-class
// validation study's result for the cell. Provisional marks an entry
// earned on development evidence, before a scored verdict: its Evidence
// starts "provisional:" and says what it rests on, and the answer says so
// (ModelSelection.Provisional).
//
// TTFTNoModes prices TTFT's QueueRankMixtureNLLine without its two modes
// (the KV hold and the remainder's spread), as --experimental-ttft=v2nl-line
// alone does. TTFTFallback is the TTFT model fitted in TTFT's place where
// TTFT abstains on the fit, priced without the modes, before the classic
// figure and its fallback band: the chain v2, then v2nl-line, then the band.
// A fallback prices the cell as much as TTFT does, so it is earned the same
// way: TTFTFallbackEvidence cites its own verdict on the cell, and a
// fallback with none is refused (ValidateModelTable). Where the chosen
// model abstains and the cell validates no other, the classic figure and
// its band price.
type ClassModels struct {
	Cell                 ClassCell
	TTFT                 string
	TPOT                 string
	Evidence             string
	Provisional          bool
	TTFTNoModes          bool
	TTFTFallback         string
	TTFTFallbackEvidence string
	// TPOTAggLine is the aggregated TPOT line's axis (AggTPOTLine) the
	// mean TPOT is priced from where the planner refuses it, on an
	// aggregated cell only; "" none.
	TPOTAggLine AggTPOTAxis
}

// ProvisionalPrefix starts a provisional entry's Evidence.
const ProvisionalPrefix = "provisional:"

// ModelByClass is the table. An entry is added only from a per-class
// verdict, in its own commit, citing that verdict, and only on a cell of
// the axes the planner reads (ValidateModelTable); every class no entry
// holds is priced with the classic models.
//
// Its entries are provisional, on development evidence, and are revisited
// when the study's part 2 and its A2R re-run (P/D) and the held-out
// aggregated days (R=agg) are scored:
//
//   - the production P/D class on a long fit window (R=pd,L=long) takes v2
//     as shipped (the rank mixture, --experimental-ttft=v2) and TPOT v2.
//     Where v2 abstains on the fit, the classic figure and its fallback band
//     stand, as on any abstention. It has no fallback model: v2nl-line
//     without its modes was one, with no verdict of its own on a long
//     window, and on the production P/D day it read TTFT p90 under 0.8 of
//     the measured figure on 12 of the 18 steps it priced in v2's place
//     (median 0.75; the controller's class-table check of 2026-12-02);
//   - the P/D class on a short fit window (R=pd,L=short) takes v2nl-line
//     without its modes for TTFT: v2 abstains there. Its TPOT stays classic;
//   - the aggregated class (R=agg) takes its mean TPOT from the aggregated
//     TPOT line, the axis selected on the fit window, where the planner's
//     decode line refuses it, and TPOT v2's percentiles around it. Its TTFT
//     stays classic: no aggregated TTFT arm passed the safety rule.
//
// Each latency is chosen on its own: of the entries whose cell holds the
// fleet and that hold a verdict on that latency, the one with the most
// terms wins (R=pd,L=long over R=pd), and of two with as many terms, the
// one first in the table.
//
// It is a package variable so that tests can swap it. The controller's slo
// analyzer reads this same table (its switch slo-class-table, issue #169).
var ModelByClass = []ClassModels{{
	Cell: MustClassCell("R=pd,L=long"), TTFT: string(QueueRankMixture), TPOT: TPOTRenewalLognormal, Provisional: true,
	Evidence: ProvisionalPrefix + " DEV evidence, not a scored verdict (A4.1 part 1: cross-day TTFT mean median 1.06, 93% within 20%; " +
		"TPOT p90 2 against 317 certain misses)",
}, {
	Cell: MustClassCell("R=pd,L=short"), TTFT: string(QueueRankMixtureNLLine), TTFTNoModes: true, Provisional: true,
	Evidence: ProvisionalPrefix + " DEV evidence. v2 abstains on short windows; v2nl-line without modes covers them (production " +
		"cross-day mean within 20% on 72% against v2's 93%, so v2 is first where it prices).",
}, {
	Cell: MustClassCell("R=agg"), TPOT: TPOTRenewalLognormal, TPOTAggLine: AggTPOTSelect, Provisional: true,
	Evidence: ProvisionalPrefix + " client CV (aggregated DEV day, 7 folds, pre-registered: the mean within 20% on 100% of the " +
		"median fold in every fold type, no p90 or p95 certain miss on 447 steps, where the planner priced none).",
}}

// WithoutAggLine is table less the entries that price their TPOT through the
// aggregated TPOT line (ClassModels.TPOTAggLine): the table of a caller that
// has no aggregated line, so that such an entry's TPOT model is never fitted
// where its mean cannot be priced. Only the planner's backtest prices the
// line; the main view and the slo analyzer read this table (#169 tracks the
// port).
func WithoutAggLine(table []ClassModels) []ClassModels {
	out := make([]ClassModels, 0, len(table))
	for _, e := range table {
		if e.TPOTAggLine == AggTPOTOff {
			out = append(out, e)
		}
	}
	return out
}

// ValidateModelTable is why table cannot be priced, nil where it can:
// every cell parses (no outcome axis among its terms), no cell is listed
// twice, every TTFT is "", ModelOff, QueueRankMixtureNLLine (priced with
// both its modes) or QueueRankMixture (as shipped), every TPOT is "",
// ModelOff or a TPOT distribution (IsTPOTDistModel), every entry holds a
// verdict and cites it, a TTFT fallback cites its own
// (TTFTFallbackEvidence), and an entry's Provisional and its Evidence's
// ProvisionalPrefix agree.
func ValidateModelTable(table []ClassModels) error {
	seen := map[string]bool{}
	for i, e := range table {
		cell := e.Cell.String()
		if len(e.Cell) == 0 {
			return fmt.Errorf("entry %d: no cell", i)
		}
		if _, err := ParseClassCell(cell); err != nil {
			return fmt.Errorf("entry %d: cell %q: %w", i, cell, err)
		}
		for _, t := range e.Cell {
			if slices.Contains(OutcomeClassAxes, t.Axis) {
				return fmt.Errorf("entry %d: cell %s: %s is read from what a model priced, so it cannot choose the model", i, cell, t.Axis)
			}
		}
		if seen[cell] {
			return fmt.Errorf("entry %d: cell %s listed twice", i, cell)
		}
		seen[cell] = true
		if e.TTFT != "" && e.TTFT != ModelOff && e.TTFT != string(QueueRankMixtureNLLine) && e.TTFT != string(QueueRankMixture) {
			return fmt.Errorf("entry %d (%s): TTFT %q, want %q, %q, %q or none", i, cell, e.TTFT, QueueRankMixtureNLLine, QueueRankMixture, ModelOff)
		}
		if e.TPOT != "" && e.TPOT != ModelOff && !IsTPOTDistModel(e.TPOT) {
			return fmt.Errorf("entry %d (%s): TPOT %q, want %q, %q, %q or none", i, cell, e.TPOT, TPOTRenewalLognormal, TPOTPerLengthMixture, ModelOff)
		}
		if e.TPOTAggLine != AggTPOTOff && (e.TPOT == "" || e.Cell.String() != "R=agg") {
			return fmt.Errorf("entry %d (%s): the aggregated TPOT line is the R=agg cell's, beside a TPOT model", i, cell)
		}
		if e.TTFT == "" && e.TPOT == "" {
			return fmt.Errorf("entry %d (%s): no verdict on TTFT or TPOT", i, cell)
		}
		if e.TTFTNoModes && e.TTFT != string(QueueRankMixtureNLLine) {
			return fmt.Errorf("entry %d (%s): no modes is %q's, not TTFT %q's", i, cell, QueueRankMixtureNLLine, e.TTFT)
		}
		switch f := e.TTFTFallback; {
		case f == "" && strings.TrimSpace(e.TTFTFallbackEvidence) != "":
			return fmt.Errorf("entry %d (%s): fallback evidence cited, but no TTFT fallback", i, cell)
		case f == "":
		case e.TTFT != string(QueueRankMixtureNLLine) && e.TTFT != string(QueueRankMixture):
			return fmt.Errorf("entry %d (%s): TTFT fallback %q, but no TTFT model to fall from", i, cell, f)
		case f == e.TTFT || f != string(QueueRankMixtureNLLine) && f != string(QueueRankMixture):
			return fmt.Errorf("entry %d (%s): TTFT fallback %q, want the other of %q and %q", i, cell, f, QueueRankMixture, QueueRankMixtureNLLine)
		case strings.TrimSpace(e.TTFTFallbackEvidence) == "":
			return fmt.Errorf("entry %d (%s): TTFT fallback %q cites no verdict of its own on the cell", i, cell, f)
		}
		if strings.TrimSpace(e.Evidence) == "" {
			return fmt.Errorf("entry %d (%s): no evidence cited", i, cell)
		}
		if e.Provisional != strings.HasPrefix(e.Evidence, ProvisionalPrefix) {
			return fmt.Errorf("entry %d (%s): provisional %t, but its evidence %q", i, cell, e.Provisional, e.Evidence)
		}
	}
	return nil
}

// ModelSelection is which model priced one latency of a fleet, and why.
type ModelSelection struct {
	// Model is the model that priced (QueueRankMixtureNLLine,
	// TPOTRenewalLognormal, ...), "" for the classic one.
	Model string `json:"model"`
	// Class is the fleet's class (ModelClass.String).
	Class string `json:"class"`
	// Asked says a flag or a request chose the model, over the table.
	Asked bool `json:"asked,omitempty"`
	// Provisional says the table's entry that chose the model is
	// provisional (ClassModels.Provisional): Reason says what it rests on.
	Provisional bool `json:"provisional,omitempty"`
	// NoModes says the TTFT variant (QueueRankMixtureNLLine) is priced
	// without its two modes (ClassModels.TTFTNoModes, or a fallback).
	NoModes bool `json:"noModes,omitempty"`
	// Fallback is the TTFT model fitted, without the modes, where Model
	// abstains (ClassModels.TTFTFallback); once priced (FellBack) it is
	// empty, and Model and Reason name the model that priced.
	Fallback string `json:"fallback,omitempty"`
	// AggLine is the aggregated TPOT line's axis the entry that chose the
	// TPOT model names (ClassModels.TPOTAggLine); "" none, and never on a
	// model a flag asked for.
	AggLine AggTPOTAxis `json:"aggLine,omitempty"`
	// Reason is the choice in words: "v2nl-line, validated for class cell
	// R=pd", "classic: no TTFT model validated for this class", the model
	// asked, or, where the model chosen abstained (Abstained), "classic:
	// v2nl-line abstained (why)".
	Reason string `json:"reason"`
}

// Abstained is s once its model abstained for why: the classic model
// priced, and the reason says so.
func (s ModelSelection) Abstained(why string) ModelSelection {
	return s.classicFor("abstained", why)
}

// NotUsed is s where an answer did not price with its model, for why: the
// classic model priced.
func (s ModelSelection) NotUsed(why string) ModelSelection {
	return s.classicFor("not used", why)
}

// classicFor is s with the classic model in its model's place: what the
// model did, and why.
func (s ModelSelection) classicFor(did, why string) ModelSelection {
	if s.Model == "" || why == "" {
		return s
	}
	asked := ""
	if s.Asked {
		asked = " asked, but"
	}
	s.Reason = fmt.Sprintf("classic: %s%s %s (%s)", s.words(), asked, did, why)
	s.Model, s.Provisional, s.NoModes, s.Fallback = "", false, false, ""
	return s
}

// modelWords is a model's name in words, as the flags name it.
func modelWords(m string) string {
	switch m {
	case string(QueueRankMixtureNLLine):
		return "v2nl-line"
	case string(QueueRankMixture):
		return "v2"
	case TPOTRenewalLognormal:
		return "TPOT v2"
	case TPOTPerLengthMixture:
		return "TPOT v2-mix"
	}
	return m
}

// SelectModels is the TTFT and TPOT models a fleet of class c is priced
// with, from table: askedTTFT and askedTPOT are the models a flag or a
// request named ("" none; ModelOff the classic model), each overriding its
// latency's entries.
func SelectModels(c ModelClass, askedTTFT, askedTPOT string, table []ClassModels) (ttft, tpot ModelSelection) {
	var at int
	ttft, at = selectOne(c, askedTTFT, table, "TTFT", func(e ClassModels) string { return e.TTFT })
	if at >= 0 && ttft.Model != "" {
		ttft.NoModes, ttft.Fallback = table[at].TTFTNoModes, table[at].TTFTFallback
		if ttft.NoModes {
			ttft.Reason = strings.Replace(ttft.Reason, modelWords(ttft.Model), ttft.words(), 1)
		}
	}
	tpot, at = selectOne(c, askedTPOT, table, "TPOT", func(e ClassModels) string { return e.TPOT })
	if at >= 0 && tpot.Model != "" && !tpot.Asked {
		tpot.AggLine = table[at].TPOTAggLine
	}
	return ttft, tpot
}

// words is s's model in words, its modes off said ("v2nl-line without
// modes").
func (s ModelSelection) words() string {
	if s.NoModes {
		return modelWords(s.Model) + " without modes"
	}
	return modelWords(s.Model)
}

// FellBack is s, a TTFT model chosen by the table with a fallback, once
// its model abstained (why) and the fallback was fitted in its place: the
// fallback priced where fwhy is "", and the classic model, after both,
// where it abstained too (fwhy).
func (s ModelSelection) FellBack(why, fwhy string) ModelSelection {
	if s.Model == "" || s.Fallback == "" {
		return s.Abstained(why)
	}
	first := fmt.Sprintf("%s abstained (%s)", modelWords(s.Model), why)
	next := ModelSelection{Model: s.Fallback, NoModes: true}
	if fwhy == "" {
		s.Reason = fmt.Sprintf("%s, after %s; %s", next.words(), first, s.Reason)
		s.Model, s.NoModes, s.Fallback = s.Fallback, true, ""
		return s
	}
	s.Reason = fmt.Sprintf("classic: %s; %s abstained (%s)", first, next.words(), fwhy)
	s.Model, s.NoModes, s.Fallback, s.Provisional = "", false, "", false
	return s
}

// selectOne is one latency's choice: name is the latency, "TTFT" or
// "TPOT". A classic reason names no model: no entry holds one for the
// class, or the entry holds the classic one.
// The entry's index is returned too, -1 where none chose.
func selectOne(c ModelClass, asked string, table []ClassModels, name string, column func(ClassModels) string) (ModelSelection, int) {
	s := ModelSelection{Class: c.String()}
	if asked != "" {
		s.Asked = true
		if asked == ModelOff {
			s.Reason = "classic, asked"
			return s, -1
		}
		s.Model, s.Reason = asked, asked+", asked"
		return s, -1
	}
	best := -1
	for i, e := range table {
		if column(e) == "" || !e.Cell.Matches(c) {
			continue
		}
		if best < 0 || len(e.Cell) > len(table[best].Cell) {
			best = i
		}
	}
	if best < 0 {
		s.Reason = "classic: no " + name + " model validated for this class"
		return s, -1
	}
	e := table[best]
	if m := column(e); m == ModelOff {
		s.Reason = fmt.Sprintf("classic: no %s model better on class cell %s", name, e.Cell)
	} else if e.Provisional {
		s.Model, s.Provisional = m, true
		s.Reason = fmt.Sprintf("%s for class cell %s", modelWords(m), e.Cell)
	} else {
		s.Model = m
		s.Reason = fmt.Sprintf("%s, validated for class cell %s", modelWords(m), e.Cell)
	}
	s.Reason += " (" + e.Evidence + ")"
	return s, best
}
