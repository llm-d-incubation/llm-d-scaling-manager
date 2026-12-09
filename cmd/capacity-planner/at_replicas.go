package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// runAtReplicas answers what a fleet of N replicas gives, for each request
// shape asked and at each load asked: the load the window saw, the
// utilization there, the capacity, the SLO against load, and a verdict
// (report.go). The recording is replayed once for all of them.
func runAtReplicas(ctx context.Context, args []string, out, warn io.Writer) error {
	return asJSONError(reportQuestion, args, out, atReplicas(ctx, args, out, warn))
}

// atReplicasRefused are the answer flags at-replicas does not read: it prices
// on the API's fleet (servedState), which takes the defaults for them, and
// states lengths with --shape.
var atReplicasRefused = []string{"seed", "price-router-wait", "router-wait-in-prefill", "ps-onsets", "prefill-running-cap", "charge-decode-gate",
	routerConfigFlag, "gate-threshold", "gate-kv-threshold", "prefill-epp-ttl", "gate-form",
	"assume-input-tokens", "assume-output-tokens", "assume-transfer-base"}

// listFlag is a repeatable flag: each use adds its value.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(s string) error {
	*l = append(*l, s)
	return nil
}

// reportFlags are at-replicas' own flags.
type reportFlags struct {
	shapes, loads     listFlag
	loadSeen, seenX   float64
	loadStatistic     string
	tpot, tpotPercent string
	spare             int
}

func atReplicas(ctx context.Context, args []string, out, warn io.Writer) error {
	fs := newAnswerFlags(reportQuestion, args, out)
	f := answerFlags{question: reportQuestion, warn: warn}
	f.register(fs)
	fs.Lookup("ttft").Usage = "the TTFT target to judge by, end to end: a mean (2s) or a percentile (2s@p90); default the policy's"
	fs.Lookup("ttft-percentile").Usage = "the TTFT percentiles the tables print, in percent, comma separated (50,90; mean for the mean); a tail past p95 on an assumed prompt spread is flagged"
	fs.Lookup("ttft-percentile").DefValue = "50,90"
	fs.Lookup("headroom").Usage = "the operating point as a fraction of the fleet knee, in (0, 1); default the policy's scaleUpThreshold"
	fs.Lookup("variant").Usage = "the decode variant to judge; required when the model has several (the refusal names them)"
	var rf reportFlags
	fs.Var(&rf.shapes, "shape", "a request shape to answer for, repeatable: load (the default: the shape of the cycles the load judged at was read from, "+
		"or measured where none read one), measured (the decode variant's latest cycles), or IL/OL[/hit] in tokens, k for 1024 (8k/200, 1k/4k/0.3)")
	fs.Var(&rf.loads, "load", "a rate the tables price, repeatable: 5r/s, 80% of the shape's fleet knee, 64c (a mean of 64 requests in the system, "+
		"translated into the rate that holds them), seen, or seen x1.5 (a growth what-if with its own verdict); default 50%, 80%, 100% and seen")
	fs.StringVar(&rf.loadStatistic, "load-statistic", whatifapi.DefaultLoadStatistic,
		"the statistic of the window's per-cycle arrival rate to judge at: mean, p95, peak, or p95-modulation (the p95 less the one-minute rate's counting noise, "+
			"which the queueing model already prices)")
	fs.Float64Var(&rf.loadSeen, "load-seen", 0, "the load to judge at, requests per second, in place of the window's")
	fs.Float64Var(&rf.seenX, "load-seen-x", 0, "an alias for --load 'seen xN': a column and a verdict at the load seen times N "+
		"(1.5 asks what 50% more traffic does), beside the verdict at the load seen, which it never changes")
	fs.StringVar(&rf.tpot, "tpot", "", "the TPOT target to judge by: a mean (30ms) or a per-request percentile (60ms@p90); default the policy's")
	fs.StringVar(&rf.tpotPercent, "tpot-percentile", "90", "the TPOT percentile the tables print beside the mean, in percent; mean for the mean alone")
	fs.IntVar(&rf.spare, "spare", 0, "spare replicas of each role to add to the fleet needed (N+1 is 1): the fleet that still holds with that many of each role lost, "+
		"on the needed line under each verdict")
	if ok, err := parse(fs, args); !ok {
		return err
	}
	if err := f.check(fs); err != nil {
		return err
	}
	warnKVHoldAlone(warn, f.rankMixtureFit.kvHold, f.rankMixtureFit.remainderSpread)
	q, err := f.reportQuery(rf)
	if err != nil {
		return err
	}
	f.withLatency = true
	st, err := f.readState(ctx)
	if err != nil {
		return err
	}
	variants, err := f.decodeVariants(st)
	if err != nil {
		return err
	}
	switch len(variants) {
	case 0:
		return usagef("no decode variant at cycle %d of %s/%s: the report judges a decode role", st.Cycle, st.Namespace, st.ModelID)
	case 1:
	default:
		names := make([]string, len(variants))
		for i, pv := range variants {
			names[i] = pv.state.Variant
		}
		return usagef("the model has %d decode variants (%s); name one with --variant%s", len(names), strings.Join(names, ", "),
			noRoleHint(variants))
	}
	ps, err := f.prefillState(st)
	if err != nil {
		return err
	}
	s := &servedState{st: st, decodeVariant: variants[0].state.Variant, prefillVariant: f.prefillVariant, hint: f.hintSource(),
		imbalanceAcrossCounts: f.imbalanceAcrossCounts, loadAwareRouter: f.loadAwareRouter, cachedCost: f.cachedCost,
		experimentalTTFT: f.experimentalTTFT, vpServiceLine: f.vpServiceLine, chunkedTailPS: f.chunkedTailPS, queueTail: f.queueTail, prefillV3: f.prefillV3, fLoadCurve: f.fLoadCurve,
		decodeLoopGain: f.decodeLoopGain}
	rep, err := buildReport(ctx, st, s, q)
	if err != nil {
		if whatifapi.IsInputError(err) {
			return usageError{err}
		}
		return err
	}
	rep.SchemaVersion = whatifapi.SchemaVersion
	sel := modelChoiceOf(givenIn(f.set), f.rankMixtureTTFT, f.rankMixtureNLLine, f.rankMixtureAgg, f.tpotModel).
		selectModels(whatif.ClassOf(classSignalsOf(st, variants[0].state.Variant, ps)))
	chose := sel
	if f.recording == "" {
		sel = withoutRecording(sel)
	}
	if on, nl, modes := byClassTTFT(sel); on {
		f.rankMixtureTTFT, f.rankMixtureNLLine, f.ttftFallback = true, nl, sel.TTFT.Fallback
		f.rankMixtureFit.kvHold, f.rankMixtureFit.remainderSpread = modes, modes
	}
	if m := byClassTPOT(sel); m != "" {
		f.tpotDistribution, f.tpotModel = true, m
	}
	if f.rankMixtureTTFT || f.tpotDistribution {
		if err := f.experimentalReport(ctx, rep, q); err != nil {
			return err
		}
	}
	rep.Models = chose.Shown(sel.PricedBy(rep.TTFTModel, rep.TPOTModel))
	rep.Source.Recording = f.recording
	rep.SelfCheck = f.checked
	// As POST /v1/report: an over the router measured missing its TTFT
	// target at the load judged is withheld.
	rep.WithholdOverOnMeasured(f.series, f.latency)
	// And a decode fill under the one the fleet measured at that load is
	// held to it.
	rep.HoldFillToMeasured(f.series)
	rep.AttachKVSpread(f.series)
	rep.JudgeTrust()
	if f.output == outputJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		if _, err := io.WriteString(out, f.sourceLine(st)); err != nil {
			return err
		}
		if _, err := io.WriteString(out, reportText(rep)); err != nil {
			return err
		}
	}
	if rep.ExitCode != whatif.ExitAnswered {
		return exitStatus(rep.ExitCode)
	}
	return nil
}

// reportQuery reads the flags into the API's question, so that the command
// and POST /v1/report ask the same one.
func (f *answerFlags) reportQuery(rf reportFlags) (whatifapi.ReportQuery, error) {
	var q whatifapi.ReportQuery
	for _, name := range atReplicasRefused {
		if f.set[name] {
			return q, usagef("--%s is not read by %s (state lengths with --shape)", name, reportQuestion)
		}
	}
	if f.set["batch-cap"] && !f.prometheus() {
		return q, usagef("--batch-cap is not read by %s from a recording: it prices the batch cap the analyzer priced at", reportQuestion)
	}
	switch {
	case f.set["load-seen"] && !(rf.loadSeen > 0 && finite(rf.loadSeen)):
		return q, usagef("--load-seen %g, want a finite rate above 0", rf.loadSeen)
	case f.set["load-seen-x"] && !(rf.seenX > 0 && finite(rf.seenX)):
		return q, usagef("--load-seen-x %g, want a finite factor above 0", rf.seenX)
	case f.set["headroom"] && !(f.headroom > 0 && f.headroom < 1):
		return q, usagef("--headroom %g, want a fraction of the knee in (0, 1)", f.headroom)
	case rf.spare < 0 || rf.spare > whatifapi.MaxSpare:
		return q, usagef("--spare %d, want 0 to %d replicas of each role", rf.spare, whatifapi.MaxSpare)
	case f.set["load-statistic"] && f.set["load-seen"]:
		return q, usagef("--load-statistic and --load-seen: the load is the window's at a statistic or the one stated, not both")
	}
	if err := whatifapi.CheckLoadStatistic(rf.loadStatistic); err != nil {
		return q, usagef("--load-statistic %v", err)
	}
	q.Prefill, q.Decode, q.LoadSeen, q.LoadSeenX, q.Spare = f.prefill, f.decode, rf.loadSeen, rf.seenX, rf.spare
	if f.set["load-statistic"] {
		q.LoadStatistic = rf.loadStatistic
	}
	if f.set["headroom"] {
		q.Headroom = f.headroom
	}
	for _, s := range rf.shapes {
		sh, err := whatifapi.ParseReportShape(s)
		if err != nil {
			return q, usagef("--shape: %v", err)
		}
		q.Shapes = append(q.Shapes, sh)
	}
	for _, s := range rf.loads {
		l, err := whatifapi.ParseReportLoad(s)
		if err != nil {
			return q, usagef("--load: %v", err)
		}
		q.Loads = append(q.Loads, l)
	}
	var err error
	if f.ttft != "" {
		if q.TTFT, err = parseTarget("--ttft", f.ttft); err != nil {
			return q, err
		}
	}
	if rf.tpot != "" {
		if q.TPOT, err = parseTarget("--tpot", rf.tpot); err != nil {
			return q, err
		}
		warnTPOTPercentile(f.warn, rf.tpot)
	}
	q.TTFTPercentiles = []float64{0.5, 0.9}
	if f.ttftPercentile != "" {
		q.TTFTPercentiles = nil
		for _, s := range strings.Split(f.ttftPercentile, ",") {
			p, err := percentOrMean("--ttft-percentile", strings.TrimSpace(s))
			if err != nil {
				return q, err
			}
			q.TTFTPercentiles = append(q.TTFTPercentiles, p)
		}
	}
	if q.TPOTPercentile, err = percentOrMean("--tpot-percentile", rf.tpotPercent); err != nil {
		return q, err
	}
	if f.set["assume-tpot-ratio"] && q.TPOTPercentile == 0 && (q.TPOT == nil || q.TPOT.Percentile == 0) {
		return q, usagef("--assume-tpot-ratio needs a TPOT percentile (--tpot-percentile 90)")
	}
	if q.Assume, err = f.assume(); err != nil {
		return q, err
	}
	if f.set["arrival-cv2"] {
		q.ArrivalCV2 = &f.arrivalCV2
	}
	return q, nil
}

// percentOrMean reads a percentile in percent, or "mean" as 0.
func percentOrMean(flagName, s string) (float64, error) {
	if s == "mean" {
		return 0, nil
	}
	return parseTTFTPercent(flagName, s)
}

// parseTarget reads a target: a duration, and optionally "@p" and a
// percentile in percent.
func parseTarget(flagName, s string) (*whatifapi.ReportTarget, error) {
	value, pct, hasPct := strings.Cut(s, "@")
	d, err := time.ParseDuration(value)
	if err != nil {
		return nil, usagef("%s %q: %v", flagName, s, err)
	}
	if d <= 0 {
		return nil, usagef("%s %q: want a target above 0", flagName, s)
	}
	t := &whatifapi.ReportTarget{Seconds: d.Seconds()}
	if hasPct {
		if !strings.HasPrefix(pct, "p") {
			return nil, usagef("%s %q: a percentile is written @p90", flagName, s)
		}
		if t.Percentile, err = parseTTFTPercent(flagName, pct); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// errNoFigure is a figure with neither a value nor a refusal.
var errNoFigure = errors.New("no figure")

// figureValue is a figure's value, or what stands in its place: "saturated"
// or the refusal's reason.
func figureValue(f whatifapi.Figure) (float64, string, error) {
	switch {
	case f.Value != nil:
		return *f.Value, "", nil
	case f.Refused != nil && servedOnlyRefusal(f.Refused.Reason, slices.Contains(f.Refused.Flags, string(whatif.VPLowerBound))):
		return 0, servedOnlyWords, nil
	case f.Refused != nil:
		return 0, plainReason(f.Refused.Reason), nil
	}
	return 0, "", errNoFigure
}

// figText prints a figure in format, scaled, or what stands in its place.
func figText(f whatifapi.Figure, format string, scale float64) string {
	v, words, err := figureValue(f)
	switch {
	case err != nil:
		return "-"
	case words != "":
		return words
	}
	return fmt.Sprintf(format, scale*v)
}

// windowText is the window a report was read from.
func windowText(s whatifapi.ReportSource) string {
	from, to := s.FirstAt.UTC(), s.LastAt.UTC()
	if from.Format(time.DateOnly) == to.Format(time.DateOnly) {
		return fmt.Sprintf("%s %s-%sZ", from.Format(time.DateOnly), from.Format("15:04"), to.Format("15:04"))
	}
	return from.Format(time.RFC3339) + " to " + to.Format(time.RFC3339)
}

// cellMarks are the summary's marks in words, so that a cell does not rely on
// color.
var cellMarks = map[string]string{
	whatifapi.CellMet: "ok", whatifapi.CellMissed: "MISS", whatifapi.CellOnset: "MISS*", whatifapi.CellSaturated: "SAT",
	whatifapi.CellPastLowerBound: "LB", whatifapi.CellVPLowerBound: "LV", whatifapi.CellUnknown: "?", whatifapi.CellNoTarget: "",
}

// shapeName is a shape's name in the summary and its section.
func shapeName(s whatifapi.ReportShape) string {
	name := s.Label
	if s.Extrapolated {
		name += " EXTRAPOLATED"
	}
	return name
}

// reportText is the report in the page's layout: the fleet and the load, the
// shape-by-load summary and each shape's verdict first, then each shape's
// detail.
func reportText(r *whatifapi.ReportResponse) string {
	var b strings.Builder
	fl := r.Fleet
	prefill := fmt.Sprintf("%d prefill", fl.Prefill)
	if fl.PrefillVariant != "" {
		prefill += " (" + fl.PrefillVariant + ")"
	}
	fmt.Fprintf(&b, "%s/%s  P/D %s + %d decode (%s)  window %s, cycle %d of %d\n", r.Source.Namespace, r.Source.Model,
		prefill, fl.Decode, fl.DecodeVariant, windowText(r.Source), r.Source.Cycle, r.Source.TotalCycles)
	if g := r.Source.Gaps.Text(); g != "" {
		fmt.Fprintf(&b, "%-16s%s: the load and the figures are read from the cycles present\n", "window gaps", g)
	}
	if e := fl.DecodeEngine; e != nil {
		fmt.Fprintf(&b, "%-16s%s\n", "decode engine", engineInfoText(e))
	}
	if e := fl.PrefillEngine; e != nil {
		fmt.Fprintf(&b, "%-16s%s\n", "prefill engine", engineInfoText(e))
	}
	fmt.Fprintf(&b, "%-16s%s\n", "load judged", loadText(r.Load))
	fmt.Fprintf(&b, "%-16s%s\n", "SLO", sloText(r.SLO))

	b.WriteString(summaryText(r))
	verdicts := make([][]string, 1, 1+len(r.Shapes))
	verdicts[0] = []string{"verdicts"}
	for _, s := range r.Shapes {
		verdicts = append(verdicts, []string{"  " + shapeName(s), s.Verdict.Summary})
		if s.Verdict.Trust != "" {
			verdicts = append(verdicts, []string{"", "self-check: " + s.Verdict.Trust + "."})
		}
		for _, g := range s.Growth {
			verdicts = append(verdicts, []string{"", growthText(g)})
		}
	}
	b.WriteString(columns(verdicts))
	for _, s := range r.Shapes {
		b.WriteString("\n")
		shapeText(&b, s)
	}
	b.WriteString("\nnot validated:\n")
	for _, n := range r.NotValidated {
		fmt.Fprintf(&b, "  - %s\n", n)
	}
	return b.String()
}

// loadText is the load judged at and where it came from, and the load the
// window saw: its mean, p95 and peak per cycle, and its busiest stretch.
func loadText(l whatifapi.ReportLoad) string {
	s := figText(l.Rate, "%.2f r/s", 1)
	switch l.Source {
	case sourceObserved:
		// A refused load (WindowGapAtPeak) read no statistic to name.
		if l.Seen != nil {
			s += fmt.Sprintf(", the %s of the %d of %d cycles with traffic", statWords(l.Statistic), l.CyclesWithTraffic, l.Cycles)
		}
	case sourceAsked:
		s += " (--load-seen)"
	}
	if l.Mean != nil {
		p95 := fmt.Sprintf("%.2f", *l.P95)
		if l.P95IsPeak {
			p95 += " (= peak: fewer than 20 cycles)"
		}
		s += fmt.Sprintf("\n%-16sper cycle (1-minute rates): mean %.2f, p95 %s, peak %.2f r/s", "load seen", *l.Mean, p95, *l.Peak)
		if l.P95Modulation != nil {
			s += fmt.Sprintf("; p95 less counting noise %.2f", *l.P95Modulation)
		}
		if l.Rolling != nil {
			s += fmt.Sprintf("; busiest %s (%d cycles): %.2f r/s", time.Duration(l.Rolling.WindowSeconds*float64(time.Second)).Round(time.Second),
				l.Rolling.Cycles, l.Rolling.Peak)
		}
	}
	return s
}

// summaryText is the shape-by-load matrix: each cell the TTFT and TPOT at
// the statistics the SLO judges (TTFT p90 and the table's TPOT percentile
// where no target is set), and its mark in words. A cell whose TPOT
// percentile is refused prints the mean, marked m.
func summaryText(r *whatifapi.ReportResponse) string {
	ttft, tpot := whatifapi.ReportStatisticName(cellTTFTQ), whatifapi.ReportStatisticName(0)
	if r.SLO.TTFT != nil {
		ttft = r.SLO.TTFT.Statistic
	}
	if r.SLO.TPOT != nil {
		tpot = r.SLO.TPOT.Statistic
	} else {
		for _, s := range r.Shapes {
			for _, row := range s.Table {
				if row.TPOTPercentile != nil {
					tpot = row.TPOTPercentile.Statistic
				}
			}
		}
	}
	head := append(make([]string, 0, 1+len(r.Loads)), "summary")
	head = append(head, r.Loads...)
	cells := make([][]string, 1, 1+len(r.Shapes))
	cells[0] = head
	lowerBound, lowerBoundVP := false, false
	for _, s := range r.Shapes {
		row := []string{"  " + shapeName(s)}
		for _, l := range r.Loads {
			i := -1
			for j, t := range s.Table {
				if t.Load == l {
					i = j
					break
				}
			}
			if i < 0 {
				row = append(row, "-")
				continue
			}
			c := s.Table[i].Cell
			tp := cellText(c.TPOT.Figure, "%.1f")
			if c.TPOT.Value != nil && c.TPOT.Statistic != tpot {
				tp += "m"
			}
			text := fmt.Sprintf("%s/%s @%.2f", cellText(c.TTFT.Figure, "%.0f"), tp, s.Table[i].Rate)
			lowerBound = lowerBound || c.Mark == whatifapi.CellPastLowerBound
			lowerBoundVP = lowerBoundVP || c.Mark == whatifapi.CellVPLowerBound
			if m := cellMarks[c.Mark]; m != "" {
				text += " " + m
			}
			row = append(row, text)
		}
		cells = append(cells, row)
	}
	legend := fmt.Sprintf("cell = TTFT %s ms / TPOT %s ms @ the rate priced, r/s; - refused (the shape's table says why)", ttft, tpot)
	if tpot != whatifapi.ReportStatisticName(0) {
		legend += fmt.Sprintf("; m the TPOT mean, where the %s is refused", tpot)
	}
	return legend + "\nmark = " + markLegend(r.SLO, lowerBound, lowerBoundVP) + "\n" + columns(cells)
}

// markLegend says what a cell's mark judges: the SLO's own statistics, which
// need not be the ones the cell prints.
// lowerBound adds the LB mark where a cell carries it, and lowerBoundVP the
// LV mark (whatifapi.CellVPLowerBound).
func markLegend(s whatifapi.ReportSLO, lowerBound, lowerBoundVP bool) string {
	lb := ""
	if lowerBound {
		lb = ", LB at or past a prefill knee priced from a lower bound of V_P (the knee is at least that rate), so not judged saturated"
	}
	if s.TTFT == nil && s.TPOT == nil {
		return "SAT saturated" + lb + " (no SLO target to judge)"
	}
	ub := ""
	if lowerBoundVP && s.TTFT != nil {
		ub = ", LV a TTFT over its target priced from a lower bound of V_P, which can read it high, so the miss is not known"
	}
	return fmt.Sprintf("the SLO (%s) at that rate: ok met, MISS missed, MISS* missed past the prefill flow-control onset "+
		"(the router queues) though the figure is within, SAT saturated%s%s, ? not judged", sloText(s), lb, ub)
}

// kvSpreadText is the decode KV spread the window measured, in words: the
// busiest decode pod's fill over the pods' mean (each pod at its busiest
// engine rank), of the fleet that ran. It is reported beside the KV fill
// the model predicts, not priced into it.
func kvSpreadText(k whatifapi.ReportKVSpread) string {
	pods := fmt.Sprintf("%d decode pods", k.Pods.Min)
	if k.Pods.Max != k.Pods.Min {
		pods = fmt.Sprintf("%d-%d decode pods (median %g)", k.Pods.Min, k.Pods.Max, k.Pods.Median)
	}
	s := fmt.Sprintf("busiest pod's fill over the pods' mean, measured on the fleet that ran (%s), not priced: "+
		"median %.2f, p95 %.2f, peak %.2f over %d cycles", pods, k.Median, k.P95, k.Peak, k.Cycles)
	if k.AtLoad != nil {
		s += fmt.Sprintf("; %.2f at the load judged (%d cycles)", *k.AtLoad, k.AtLoadCycles)
	}
	return s + fmt.Sprintf("; fill peak busiest %.3f, mean %.3f", k.BusiestFillPeak, k.MeanFillPeak)
}

// shapeText is one shape's detail.
func shapeText(b *strings.Builder, s whatifapi.ReportShape) {
	fmt.Fprintf(b, "shape %s: IL %s OL %s, prefix hit %.2f (%s)\n", s.Label, num(round(s.InputTokens)), num(round(s.OutputTokens)),
		s.PrefixHitRate, s.Source)
	if s.Extrapolated {
		fmt.Fprintf(b, "  EXTRAPOLATED: %s\n", s.ExtrapolatedWhy)
	}
	b.WriteString(loadShapeText(s))
	b.WriteString("utilization at the load judged\n")
	d := s.Utilization.Decode
	fmt.Fprintf(b, "  %-14sKV fill %s (band top %s), slots %s of %d, wait p %s\n", "decode",
		figText(d.KVFill, "%.3f", 1), num(d.BandTop), figText(d.SlotsOccupied, "%.0f", 1), d.Slots, figText(d.WaitProbability, "%.3f", 1))
	if k := d.KVPull; k != nil {
		pull := fmt.Sprintf("utilization %.3f per decode pod", k.Utilization)
		switch {
		case k.Utilization >= 1:
			pull += ", saturated: TTFT is refused"
		case k.Wait == nil && k.Unpriced == whatifapi.KVPullFirstCome:
			pull += ", mean wait unpriced (TTFT priced first come: prompts too uneven for processor sharing)"
		case k.Wait == nil:
			pull += ", mean wait unpriced (TTFT refused)"
		default:
			pull += ", mean wait " + msText(*k.Wait)
		}
		if k.SetsTTFT {
			pull += ": the larger mean wait in TTFT sits on the decode pods"
		}
		fmt.Fprintf(b, "  %-14s%s\n", "KV pull", pull)
	}
	if k := d.KVSpread; k != nil {
		fmt.Fprintf(b, "  %-14s%s\n", "KV spread", kvSpreadText(*k))
	}
	p := s.Utilization.Prefill
	pre := fmt.Sprintf("utilization pooled %s, worst pod %s", figText(p.Pooled, "%.2f", 1), figText(p.WorstPod, "%.2f", 1))
	if p.Imbalance > 0 {
		pre += fmt.Sprintf(" (f %.3g)", p.Imbalance)
	}
	fmt.Fprintf(b, "  %-14s%s\n", rolePrefill, pre)
	fmt.Fprintf(b, "  %-14s%s\n", "verdict", s.Verdict.Summary)
	if s.Verdict.Trust != "" {
		fmt.Fprintf(b, "  %-14s%s\n", "self-check", s.Verdict.Trust+".")
	}
	for _, g := range s.Growth {
		fmt.Fprintf(b, "  %-14s%s\n", "", growthText(g))
	}
	if t := spareText(s.Verdict.Needed); t != "" {
		if s.Verdict.Verdict == whatifapi.VerdictRight && s.Verdict.Needed.Minimizes != "" {
			// The fleet judged holds: the line names a cheaper mix, not a need.
			t = "a mix of fewer GPUs also holds: " + t
		}
		fmt.Fprintf(b, "  %-14s%s\n", "needed", t)
	}

	c := s.Capacity
	const capLayout = "  %-18s%-10s%-12s%-12s%s\n"
	fmt.Fprintf(b, "%-20s%-10s%-12s%-12s%s\n", "capacity", "req/s", "out tok/s", "in system", "bound by")
	for _, row := range []struct {
		label string
		rate  whatifapi.ReportRate
	}{{"prefill knee", c.PrefillKnee}, {"decode knee", c.DecodeKnee}, {"fleet knee", c.FleetKnee},
		{fmt.Sprintf("operating (%s)", num(c.Headroom)), c.Operating}, {"max at SLO", c.MaxAtSLO}} {
		if row.rate.Value == nil {
			fmt.Fprintf(b, capLayout, row.label, figText(row.rate.Figure, "", 1), "", "", refusedDetail(row.rate.Figure))
			continue
		}
		tok := ""
		if row.rate.OutputTokensPerSecond != nil {
			tok = fmt.Sprintf("%.0f", *row.rate.OutputTokensPerSecond)
		}
		value, binds := fmt.Sprintf("%.2f", *row.rate.Value), row.rate.Binds
		if row.rate.LowerBound {
			// V_P is known only as a lower bound: the rate is at least this.
			value, binds = ">="+value, binds+"; at least: V_P is a lower bound"
		}
		fmt.Fprintf(b, capLayout, row.label, value, tok, concurrencyText(row.rate.Concurrency), binds)
		if row.rate.Validation != nil {
			fmt.Fprintf(b, "  %-18s%s\n", "", row.rate.Validation.Label)
		}
	}
	b.WriteString(tableText(s.Table))
	b.WriteString(reportKappaNote(s))
	for _, u := range s.Untranslated {
		fmt.Fprintf(b, "  %s concurrent: no rate, %s\n", u.Load, u.Reason)
	}
	for _, row := range s.Table {
		fc := row.FromConcurrency
		switch {
		case fc == nil:
		case fc.AtKnee && c.FleetKnee.Value != nil && fc.Rate < *c.FleetKnee.Value:
			fmt.Fprintf(b, "  %s: the fleet holds fewer requests than that at any rate it prices; a load kept at %s requests open runs at "+
				"%.2f r/s, short of the knee, where the mean time in the system is first refused\n",
				row.Load, whatifapi.ConcurrencyNumber(fc.Concurrency), fc.Rate)
		case fc.AtKnee:
			fmt.Fprintf(b, "  %s: the fleet holds fewer requests than that below its knee; a load kept at %s requests open saturates it "+
				"at the knee's %.2f r/s, and more concurrency adds queueing, not throughput\n",
				row.Load, whatifapi.ConcurrencyNumber(fc.Concurrency), fc.Rate)
		}
	}
	b.WriteString("checks\n")
	for _, ch := range s.Verdict.Checks {
		state := "holds"
		switch {
		case ch.Holds:
		case ch.Known:
			state = "does not hold"
		default:
			state = "not judged"
		}
		fmt.Fprintf(b, "  %-22s%s: %s\n", fleetText(ch.Prefill, ch.Decode), state, plainText(ch.Reason))
	}
	if len(s.Assumed) > 0 {
		fmt.Fprintf(b, "assumed: %s\n", strings.Join(s.Assumed, "; "))
	}
	if len(s.Flags) > 0 {
		fmt.Fprintf(b, "flags: %s\n", strings.Join(s.Flags, "; "))
	}
}

// spareText is the needed fleet's GPUs and its spare, for the line under
// the verdict: "8 prefill + 5 decode = 69 GPUs (8 a prefill replica, 1 a
// decode replica), the fewest GPUs that hold; or 9 + 4 = 76 GPUs; with 1
// spare of each role 9 + 6 = 78 GPUs". Empty when it adds nothing to the
// verdict: no spare asked, and the roles' GPUs per replica equal or not
// stated, where the fewest GPUs are the fewest replicas the verdict names.
func spareText(n *whatifapi.ReportNeeded) string {
	if n == nil || n.Unmet != "" {
		return ""
	}
	g := n.GPUsPerReplica
	weighed := g != nil && g.Prefill != g.Decode && !n.DecodeOnly
	if !weighed && n.WithSpare == nil {
		return ""
	}
	gpus := func(x *int) string {
		switch {
		case x == nil:
			return ""
		case n.DecodeOnly:
			return fmt.Sprintf(" = %d decode GPUs", *x)
		}
		return fmt.Sprintf(" = %d GPUs", *x)
	}
	fleet := func(f whatifapi.FleetCounts) string {
		if n.DecodeOnly {
			return fmt.Sprintf("at least %d decode", f.Decode)
		}
		return fmt.Sprintf("%d prefill + %d decode", f.Prefill, f.Decode)
	}
	var b strings.Builder
	b.WriteString(fleet(whatifapi.FleetCounts{Prefill: n.Prefill, Decode: n.Decode}) + gpus(n.GPUs))
	if weighed {
		fmt.Fprintf(&b, " (%d a prefill replica, %d a decode replica)", g.Prefill, g.Decode)
		if n.Minimizes == whatifapi.MinimizesGPUs {
			b.WriteString(", the fewest GPUs that hold")
		}
		for _, alt := range n.Alternatives {
			fmt.Fprintf(&b, "; or %d + %d%s", alt.Prefill, alt.Decode, gpus(whatifapi.FleetGPUs(alt, *g)))
		}
	}
	if s := n.WithSpare; s != nil {
		of := "of each role"
		if n.DecodeOnly {
			of = roleDecodeWord
		}
		fmt.Fprintf(&b, "; with %d spare %s %s%s, which still holds with %d %s lost",
			s.Spare, of, fleet(s.Fleet), gpus(s.GPUs), s.Spare, of)
	}
	return b.String()
}

// growthText is a growth what-if's verdict line.
func growthText(g whatifapi.ReportGrowth) string {
	s := fmt.Sprintf("x%s (%s): %s", num(g.X), rateWords(g.Rate), g.Verdict.Summary)
	if g.Verdict.Trust != "" {
		s += " Self-check: " + g.Verdict.Trust + "."
	}
	return s
}

// refusedDetail is a refused figure's detail, "" otherwise.
func refusedDetail(f whatifapi.Figure) string {
	if f.Refused == nil {
		return ""
	}
	return plainText(f.Refused.Detail)
}

// sloText names the targets judged by.
func sloText(s whatifapi.ReportSLO) string {
	var parts []string
	for _, o := range []struct {
		name string
		obj  *whatifapi.ReportObjective
	}{{"TTFT", s.TTFT}, {"TPOT", s.TPOT}} {
		if o.obj == nil {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %s %s (%s)", o.name, o.obj.Statistic, msText(o.obj.Target), o.obj.Source))
	}
	if len(parts) == 0 {
		return "none (the policy sets none; pass --ttft or --tpot)"
	}
	return strings.Join(parts, ", ")
}

// tableText is a shape's SLO against load.
func tableText(rows []whatifapi.ReportRow) string {
	if len(rows) == 0 {
		return "SLO vs load      no rate to price: no knee and no load\n"
	}
	var stats []string
	for _, s := range rows[0].TTFT {
		stats = append(stats, strings.TrimPrefix(s.Statistic, "p"))
	}
	ttftHead := "TTFT " + strings.Join(stats, "/") + " ms"
	if len(stats) > 0 && rows[0].TTFT[0].Statistic != "mean" {
		ttftHead = "TTFT p" + strings.Join(stats, "/") + " ms"
	}
	tpotHead := "TPOT mean ms"
	if p := rows[0].TPOTPercentile; p != nil {
		tpotHead = "TPOT mean/" + p.Statistic + " ms"
	}
	cells := [][]string{{"SLO vs load", "r/s", ttftHead, tpotHead, "e2e mean (sum)", "in system (mean)"}}
	for _, row := range rows {
		label := "  " + row.Label
		if strings.HasPrefix(row.Label, "load seen") && row.ShareOfKnee != nil {
			label = fmt.Sprintf("  %s (%.0f%%)", row.Label, 100**row.ShareOfKnee)
		}
		cells = append(cells, []string{label, fmt.Sprintf("%.2f", row.Rate), statsText(row.TTFT, "%.1f"),
			tpotText(row), figText(row.E2EMeanSum, "%.2f s", 1), concurrencyText(row.Concurrency)})
	}
	return columns(cells)
}

// concurrencyText is a mean concurrency in a column: the requests in the
// system on average, "unbounded" at or past the knee, "not known" at or
// past a knee known only as a lower bound (the true knee may be higher),
// "-" where refused otherwise (the latency columns say why).
func concurrencyText(c *whatifapi.Concurrency) string {
	switch {
	case c == nil:
		return ""
	case c.Unbounded:
		return "unbounded"
	case c.Fleet.Refused != nil && c.Fleet.Refused.Reason == string(whatif.PastLowerBoundKnee):
		return "not known"
	case c.Fleet.Value == nil:
		return "-"
	}
	return whatifapi.ConcurrencyNumber(*c.Fleet.Value)
}

// statsText is a row's figures at its statistics, "/" between them; one
// reason in place of them all when every one is refused for it.
func statsText(stats []whatifapi.ReportStat, format string) string {
	out := make([]string, len(stats))
	for i, s := range stats {
		out[i] = figText(s.Figure, format, 1000)
	}
	if len(out) > 1 && out[0] == out[len(out)-1] && stats[0].Value == nil {
		same := true
		for _, s := range out {
			same = same && s == out[0]
		}
		if same {
			return out[0]
		}
	}
	return strings.Join(out, "/")
}

// tpotText is a row's TPOT mean and percentile.
func tpotText(row whatifapi.ReportRow) string {
	stats := []whatifapi.ReportStat{{Statistic: "mean", Figure: row.TPOTMean}}
	if p := row.TPOTPercentile; p != nil {
		stats = append(stats, *p)
	}
	return statsText(stats, "%.2f")
}

// columns lays cells out in columns two spaces apart, each as wide as its
// widest cell.
func columns(cells [][]string) string {
	var widths []int
	for _, row := range cells {
		for i, c := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], len(c))
		}
	}
	var b strings.Builder
	for _, row := range cells {
		var line strings.Builder
		for i, c := range row {
			if i == len(row)-1 {
				line.WriteString(c)
				break
			}
			fmt.Fprintf(&line, "%-*s  ", widths[i], c)
		}
		b.WriteString(strings.TrimRight(line.String(), " ") + "\n")
	}
	return b.String()
}

// cellText is a summary cell's figure in ms; a refusal is "-", its reason is
// in the shape's table.
func cellText(f whatifapi.Figure, format string) string {
	if f.Value == nil {
		return "-"
	}
	return fmt.Sprintf(format, 1000**f.Value)
}
