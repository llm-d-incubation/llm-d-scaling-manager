package whatifsource

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/prometheus/common/model"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
)

// ControllerSeries are the controller's series a capture reads, in the
// order the window line records them: X and Y (what the analyzers asked for,
// and what the variant gets after the limiters and the share), the part of
// X minus Y each reason accounts for, and the latency the slo analyzer
// predicts at the running replicas, its own learner's.
var ControllerSeries = []string{
	constants.LLMSMReplicasSuggested, constants.LLMSMReplicasProvided, constants.LLMSMReplicasShort,
	constants.LLMSMSLOPredictedTTFTSeconds, constants.LLMSMSLOPredictedTPOTSeconds,
}

// exportedNamespace is the label Prometheus moves a scraped series' own
// namespace label to when the scrape target's namespace takes its place:
// on the controller's series, the model's namespace, while namespace is
// the controller's (docs/reference/prometheus.md).
const exportedNamespace = "exported_namespace"

// labelIs is one equality matcher of a series selector: label = value, and
// value "" matches a series without the label.
type labelIs struct{ label, value string }

// controllerRead is how each of ControllerSeries is read: the label beside
// variant_name it is read by ("" for none), a matcher of its own beyond the
// namespace's, and a label it is summed over (after the most any controller
// instance published of each). byOptional keeps a sample without the by
// label, read as label "".
var controllerRead = map[string]struct {
	by         string
	byOptional bool
	match      []labelIs
	sum        string
}{
	// The analyzers' own X: learner ttft-mixture is what they would ask on
	// the v2 TTFT model, a would-be figure beside it.
	constants.LLMSMReplicasSuggested: {match: []labelIs{{constants.LabelLearner, ""}}},
	// Y, by mode: whether the controller applied it (active) or only
	// published it (passive, shadow). A controller that labels no mode is
	// still read.
	constants.LLMSMReplicasProvided: {by: constants.LabelMode, byOptional: true},
	// A reason quota is short once per quota entry that bounds the variant.
	constants.LLMSMReplicasShort:           {by: constants.LabelReason, sum: constants.LabelLimiterName},
	constants.LLMSMSLOPredictedTTFTSeconds: {by: constants.LabelStatistic, match: []labelIs{{constants.LabelLearner, learn.SLO}}},
	constants.LLMSMSLOPredictedTPOTSeconds: {by: constants.LabelStatistic, match: []labelIs{{constants.LabelLearner, learn.SLO}}},
}

// controllerSelectors are the selectors ControllerQuery reads series by in
// namespace, any of them selecting: the model's namespace as Prometheus
// scrapes the controller (exported_namespace), and as one that honors the
// controller's labels keeps it (namespace, with no exported_namespace).
func controllerSelectors(namespace, series string) [][]labelIs {
	own := controllerRead[series].match
	return [][]labelIs{
		append([]labelIs{{exportedNamespace, namespace}}, own...),
		append([]labelIs{{constants.LabelNamespace, namespace}, {exportedNamespace, ""}}, own...),
	}
}

// ControllerQuery is the PromQL that reads series, one of ControllerSeries,
// for each variant in namespace: the most any controller instance
// published, by variant (and by the series' own label: the reason, the
// statistic). The series carry in variant_name the name of the
// ScaledObject that scales the variant, which matchControllerVariants
// matches to the variant the capture names by its scale target.
// The model's namespace is in exported_namespace as Prometheus scrapes the
// controller, its own namespace in namespace; a Prometheus that honors the
// controller's labels keeps the model's in namespace and writes no
// exported_namespace. Both are read.
func ControllerQuery(namespace, series string) string {
	c := controllerRead[series]
	by := constants.LabelVariantName
	if c.by != "" {
		by += ", " + c.by
	}
	selectors := controllerSelectors(namespace, series)
	sels := make([]string, 0, len(selectors))
	for _, s := range selectors {
		ms := make([]string, len(s))
		for i, m := range s {
			ms[i] = m.label + `="` + source.EscapePromQLValue(m.value) + `"`
		}
		sels = append(sels, series+"{"+strings.Join(ms, ", ")+"}")
	}
	q := strings.Join(sels, " or ")
	if c.sum != "" {
		return "sum by (" + by + ") (max by (" + by + ", " + c.sum + ") (" + q + "))"
	}
	return "max by (" + by + ") (" + q + ")"
}

// controllerReadings is what a capture read of the controller's series:
// each series as the window line records it, and each step's reading by
// variant. A step or variant with no sample is not in at: it is absent,
// never 0.
type controllerReadings struct {
	series []learnreplay.CaptureSeries
	at     map[model.Time]map[string]*domain.ControllerReading
	// targets is the scale target of each ScaledObject's HPA, and its
	// replica bounds (scalerTargetsOf).
	targets scalerTargets
}

// reading is variant's reading at at, made where there is none yet.
func (c *controllerReadings) reading(at model.Time, variant string) *domain.ControllerReading {
	if c.at == nil {
		c.at = map[model.Time]map[string]*domain.ControllerReading{}
	}
	if c.at[at] == nil {
		c.at[at] = map[string]*domain.ControllerReading{}
	}
	r := c.at[at][variant]
	if r == nil {
		r = &domain.ControllerReading{}
		c.at[at][variant] = r
	}
	return r
}

// checkController reads the controller's series over the window, as
// checkOptional reads an optional series: on an API of its own, one range
// query a series at the capture's step. None is required: a window with no
// controller records each absent, and a query that fails (a Prometheus that
// refuses it, say) records that series unchecked with why. Neither is a 0.
// Only a cancelled ctx stops the capture. It returns the range queries and
// samples it took.
func checkController(ctx context.Context, opts Options, maxSamples int) (controllerReadings, int, int, error) {
	api := newWindowAPI(opts.Prometheus, opts.From, opts.To, opts.Step, opts.RangeQueryPoints, nil)
	api.maxSamples = maxSamples
	var out controllerReadings
	for _, name := range ControllerSeries {
		cs := learnreplay.CaptureSeries{Name: name}
		byTime, _, err := api.fetch(ctx, ControllerQuery(opts.Namespace, name))
		if err != nil {
			if ctx.Err() != nil {
				return out, 0, 0, ctx.Err()
			}
			cs.Err = err.Error()
			out.series = append(out.series, cs)
			continue
		}
		read := controllerRead[name]
		by := model.LabelName(read.by)
		for at, vec := range byTime {
			for _, s := range vec {
				v := float64(s.Value)
				variant := string(s.Metric[constants.LabelVariantName])
				if variant == "" || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
					continue
				}
				label := ""
				if by != "" {
					if label = string(s.Metric[by]); label == "" && !read.byOptional {
						continue
					}
				}
				if setReading(out.reading(at, variant), name, label, v) {
					cs.Present = true
				}
			}
		}
		out.series = append(out.series, cs)
	}
	// The HPAs are read whether or not the controller published: their
	// replica bounds are the variants' floor and ceiling the replayed
	// controller applies (setReplicaBounds).
	targets, n, err := scalerTargetsOf(ctx, api, opts)
	if err != nil {
		return out, 0, 0, err
	}
	out.targets = targets
	return out, len(ControllerSeries) + n, api.held(), nil
}

// setReading records one sample of series, read by label, on r, and says
// whether it held a figure: a reason's short of 0 holds none.
func setReading(r *domain.ControllerReading, series, label string, v float64) bool {
	switch series {
	case constants.LLMSMReplicasSuggested:
		r.Suggested, r.SuggestedSet = int(math.Round(v)), true
	case constants.LLMSMReplicasProvided:
		// Two modes at one step (the variant changed mode inside the
		// lookback) keep the most published, as the query does across
		// controller instances, and the passive mode: a step the controller
		// held the model passive at any point applied nothing.
		if n := int(math.Round(v)); !r.ProvidedSet || n > r.Provided {
			r.Provided = n
		}
		r.ProvidedSet = true
		if label != "" && (r.Mode == "" || label == constants.ReplicasModePassive) {
			r.Mode = label
		}
	case constants.LLMSMReplicasShort:
		if !(v > 0) {
			return false
		}
		if r.Short == nil {
			r.Short = map[string]int{}
		}
		r.Short[label] = int(math.Round(v))
	case constants.LLMSMSLOPredictedTTFTSeconds:
		if r.TTFTSeconds == nil {
			r.TTFTSeconds = map[string]float64{}
		}
		r.TTFTSeconds[label] = v
	case constants.LLMSMSLOPredictedTPOTSeconds:
		if r.TPOTSeconds == nil {
			r.TPOTSeconds = map[string]float64{}
		}
		r.TPOTSeconds[label] = v
	default:
		return false
	}
	return true
}

// The controller publishes a variant's figures by the name of the
// ScaledObject that scales it (variant_name), and finds the variant from
// the ScaledObject's spec.scaleTargetRef, which a past window no longer
// shows. A capture names the variant by its scale target. The link between
// the two names is the HPA KEDA makes of each ScaledObject: kube-state-
// metrics exports its scale target, and KEDA names it keda-hpa-<name>
// unless spec.advanced.horizontalPodAutoscalerConfig.name names it, and
// labels it app.kubernetes.io/part-of=<name> either way (kedacore/keda,
// controllers/keda/hpa.go).
const (
	kedaHPAPrefix = "keda-hpa-"
	ksmHPAPartOf  = "label_app_kubernetes_io_part_of"
	// How a name the controller published by was matched to a variant
	// (learnreplay.CaptureScaler.By).
	matchedByHPA  = "hpa"
	matchedByName = "name"
)

// scaleTarget is the workload an HPA scales, as kube-state-metrics shows it,
// and the HPA's replica bounds at the step (nil where none was read).
type scaleTarget struct {
	kind, name string
	min, max   *int
}

// scalerTargets is the scale target of each ScaledObject's HPA as
// kube-state-metrics showed it: at each step, and the latest of the window
// for a step at which it showed none. why, when not empty, says why there
// is none: no kube-state-metrics read, or a query that failed.
type scalerTargets struct {
	at     map[model.Time]map[string]scaleTarget
	latest map[string]scaleTarget
	why    string
	// partOfWhy says why no HPA's part-of label could be read, where
	// kube_horizontalpodautoscaler_labels was refused.
	partOfWhy string
	// boundsWhy says why the HPAs' replica bounds could not be read, where
	// kube_horizontalpodautoscaler_spec_min_replicas or _max_replicas was
	// refused: the cycles then carry no floor or ceiling.
	boundsWhy string
}

// of is the scale target of scaler's HPA at at.
func (s scalerTargets) of(at model.Time, scaler string) (scaleTarget, bool) {
	if t, ok := s.at[at][scaler]; ok {
		return t, true
	}
	t, ok := s.latest[scaler]
	return t, ok
}

// scalerTargetsOf reads, over the window, the scale target of each
// ScaledObject's HPA in the namespace: the HPA's ScaledObject is its name
// less keda-hpa-, else, for an HPA the ScaledObject names itself, its
// app.kubernetes.io/part-of label where kube-state-metrics exports it. The
// name comes first: KEDA copies the ScaledObject's own labels over the
// part-of it sets, so a ScaledObject labelled part-of=<app> gives its HPA
// that label. An HPA with neither is of no ScaledObject the capture can
// name. It returns the range queries it asked. Only a cancelled
// ctx is an error; a failed query is said in why.
func scalerTargetsOf(ctx context.Context, api *windowAPI, opts Options) (scalerTargets, int, error) {
	if !opts.KubeStateMetrics {
		return scalerTargets{why: "the capture read no kube-state-metrics (--kube-state-metrics), so the scale target of its ScaledObject is unknown"}, 0, nil
	}
	k := KSMQueries(opts.Namespace)
	partOf := map[string]string{}
	labels, _, err := api.fetch(ctx, k.HPALabels)
	partOfWhy := ""
	if err != nil {
		if ctx.Err() != nil {
			return scalerTargets{}, 0, ctx.Err()
		}
		partOfWhy = "kube_horizontalpodautoscaler_labels could not be read: " + err.Error()
	}
	for _, vec := range labels {
		for _, s := range vec {
			if so := string(s.Metric[ksmHPAPartOf]); so != "" {
				partOf[string(s.Metric["horizontalpodautoscaler"])] = so
			}
		}
	}
	info, _, err := api.fetch(ctx, k.HPAInfo)
	if err != nil {
		if ctx.Err() != nil {
			return scalerTargets{}, 0, ctx.Err()
		}
		return scalerTargets{why: "kube_horizontalpodautoscaler_info could not be read: " + err.Error()}, 2, nil
	}
	out := scalerTargets{at: map[model.Time]map[string]scaleTarget{}, latest: map[string]scaleTarget{}, partOfWhy: partOfWhy}
	mins, maxs, boundsWhy, err := hpaBounds(ctx, api, k)
	if err != nil {
		return scalerTargets{}, 0, err
	}
	out.boundsWhy = boundsWhy
	for _, at := range slices.Sorted(maps.Keys(info)) {
		for _, s := range info[at] {
			hpa := string(s.Metric["horizontalpodautoscaler"])
			so, ok := strings.CutPrefix(hpa, kedaHPAPrefix)
			if !ok {
				if so, ok = partOf[hpa]; !ok {
					continue
				}
			}
			t := scaleTarget{kind: string(s.Metric["scaletargetref_kind"]), name: string(s.Metric["scaletargetref_name"]),
				min: mins[at][hpa], max: maxs[at][hpa]}
			if t.name == "" {
				continue
			}
			if out.at[at] == nil {
				out.at[at] = map[string]scaleTarget{}
			}
			out.at[at][so], out.latest[so] = t, t
		}
	}
	return out, 4, nil
}

// hpaBounds reads each HPA's spec.minReplicas and spec.maxReplicas over the
// window, by step and HPA name. KEDA writes them from the ScaledObject's
// minReplicaCount and maxReplicaCount, which the controller reads as the
// variant's floor and ceiling; a past window shows the HPA's copy only.
//
// A minimum of 1 is not kept: KEDA writes 1 for a minReplicaCount of 0, 1 or
// none (an HPA cannot hold 0), so it does not say which, and the floor is
// left unset as it was before any was read. A ceiling is kept as read: KEDA
// writes its default, 100, for a ScaledObject that sets none, and so does
// the controller. A refused query is said in why, never read as no bound.
func hpaBounds(ctx context.Context, api *windowAPI, k KSM) (mins, maxs map[model.Time]map[string]*int, why string, err error) {
	read := func(q string, keep func(int) bool) (map[model.Time]map[string]*int, error) {
		byTime, _, err := api.fetch(ctx, q)
		if err != nil {
			return nil, err
		}
		out := map[model.Time]map[string]*int{}
		for at, vec := range byTime {
			for _, s := range vec {
				v := float64(s.Value)
				hpa := string(s.Metric["horizontalpodautoscaler"])
				if hpa == "" || !finite(v) || v < 0 {
					continue
				}
				n := int(math.Round(v))
				if !keep(n) {
					continue
				}
				if out[at] == nil {
					out[at] = map[string]*int{}
				}
				out[at][hpa] = &n
			}
		}
		return out, nil
	}
	mins, err = read(k.HPAMinReplicas, func(n int) bool { return n > 1 })
	if err == nil {
		maxs, err = read(k.HPAMaxReplicas, func(n int) bool { return n > 0 })
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, "", ctx.Err()
		}
		return nil, nil, "the HPAs' replica bounds could not be read: " + err.Error(), nil
	}
	return mins, maxs, "", nil
}

// matchedReading is one step's reading of a name the controller published
// by, and the variant it was matched to ("" for none).
type matchedReading struct {
	scaler, variant, by, why string
	r                        *domain.ControllerReading
}

// matchControllerVariants matches each name the controller published
// figures by to the captured variant they are of, step by step: the
// variant its ScaledObject's HPA scales, else the variant of its own name
// (one --role-of names so, or a ScaledObject named as its target). Two
// names on one variant at a step keep the HPA's, then the first by name;
// the other is unmatched. It returns each step's readings by variant, and
// every name with the variant it was matched to, or why none, and on how
// many steps: nothing published is dropped unsaid.
func matchControllerVariants(c controllerReadings, targets scalerTargets, variants []learnreplay.CaptureVariant) (
	map[model.Time]map[string]*domain.ControllerReading, []learnreplay.CaptureScaler) {
	known := map[string]bool{}
	for _, v := range variants {
		known[v.Name] = true
	}
	byVariant := map[model.Time]map[string]*domain.ControllerReading{}
	type key struct{ scaler, variant, by, why string }
	steps := map[key]int{}
	for at, readings := range c.at {
		ms := make([]matchedReading, 0, len(readings))
		for scaler, r := range readings {
			m := matchedReading{scaler: scaler, r: r}
			t, hasTarget := targets.of(at, scaler)
			switch {
			case hasTarget && known[t.name]:
				m.variant, m.by = t.name, matchedByHPA
			case known[scaler]:
				m.variant, m.by = scaler, matchedByName
			case hasTarget:
				m.why = "its HPA scales " + t.kind + "/" + t.name + ", no variant the capture found"
			case targets.why != "":
				m.why = targets.why + ", and no variant has its name"
			default:
				m.why = "kube-state-metrics shows no HPA of it (" + kedaHPAPrefix + scaler +
					", or one labelled app.kubernetes.io/part-of=" + scaler + "), and no variant has its name"
				if targets.partOfWhy != "" {
					m.why += " (" + targets.partOfWhy + ")"
				}
			}
			ms = append(ms, m)
		}
		slices.SortFunc(ms, func(a, b matchedReading) int {
			if (a.by == matchedByHPA) != (b.by == matchedByHPA) {
				if a.by == matchedByHPA {
					return -1
				}
				return 1
			}
			return strings.Compare(a.scaler, b.scaler)
		})
		taken := map[string]string{}
		for _, m := range ms {
			if m.variant != "" {
				if other, ok := taken[m.variant]; ok {
					m.why = "its variant " + m.variant + " has the figures of " + other + " at the step"
					m.variant, m.by = "", ""
				} else {
					taken[m.variant] = m.scaler
					if byVariant[at] == nil {
						byVariant[at] = map[string]*domain.ControllerReading{}
					}
					byVariant[at][m.variant] = m.r
				}
			}
			steps[key{m.scaler, m.variant, m.by, m.why}]++
		}
	}
	out := make([]learnreplay.CaptureScaler, 0, len(steps))
	for k, n := range steps {
		out = append(out, learnreplay.CaptureScaler{Name: k.scaler, Variant: k.variant, By: k.by, Why: k.why, Steps: n})
	}
	slices.SortFunc(out, func(a, b learnreplay.CaptureScaler) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Variant, b.Variant), strings.Compare(a.Why, b.Why))
	})
	return byVariant, out
}

// setControllerReadings stamps each captured cycle's variant states with
// what the controller published for the variant at the cycle's step
// (domain.VariantReplicaState.Controller), where it published anything,
// and returns how each name it published by was matched
// (matchControllerVariants).
func setControllerReadings(cycles []stepCycle, c controllerReadings, variants []learnreplay.CaptureVariant) []learnreplay.CaptureScaler {
	if len(c.at) == 0 {
		return nil
	}
	byTime, matched := matchControllerVariants(c, c.targets, variants)
	for i := range cycles {
		byVariant := byTime[model.TimeFromUnixNano(cycles[i].at.UnixNano())]
		states := cycles[i].cycle.Input.VariantStates
		for j := range states {
			if r, ok := byVariant[states[j].VariantName]; ok {
				states[j].Controller = r
			}
		}
	}
	return matched
}

// setReplicaBounds stamps each captured cycle's variant states with the
// replica bounds of the HPA that scales the variant at the cycle's step
// (domain.VariantReplicaState.MinReplicas, MaxReplicas), as the controller
// reads them from the variant's ScaledObject: the replayed controller's
// optimizer floors and caps the variant at them. A step at which
// kube-state-metrics showed the HPA no bound leaves the variant unbounded:
// the latest bound of the window is not carried to it, since an HPA gone is
// a ScaledObject gone. Two ScaledObjects on one variant keep the first by
// name. It returns the caveats to flag: why no bound could be read, or
// else each variant left with no bound at some step and why, none where
// every variant had one at every step.
func setReplicaBounds(cycles []stepCycle, targets scalerTargets) []string {
	unbounded := map[string]int{}
	for i := range cycles {
		at := targets.at[model.TimeFromUnixNano(cycles[i].at.UnixNano())]
		byVariant := map[string]scaleTarget{}
		for _, so := range slices.Sorted(maps.Keys(at)) {
			if t := at[so]; t.min != nil || t.max != nil {
				if _, ok := byVariant[t.name]; !ok {
					byVariant[t.name] = t
				}
			}
		}
		states := cycles[i].cycle.Input.VariantStates
		for j := range states {
			if t, ok := byVariant[states[j].VariantName]; ok {
				states[j].MinReplicas, states[j].MaxReplicas = t.min, t.max
				continue
			}
			unbounded[states[j].VariantName]++
		}
	}
	if targets.boundsWhy != "" {
		return []string{targets.boundsWhy}
	}
	why := targets.why
	if why == "" {
		// Words the learner export can place (learnreplay.MessageWords): the
		// prefix written out, as a word joined at run time is in no literal,
		// and the label named without its domain, which the export reads as
		// a host.
		why = "kube-state-metrics shows no HPA of a ScaledObject that scales it (keda-hpa-NAME, " +
			"or one whose part-of label names it), as without KEDA"
	}
	var out []string
	for _, v := range slices.Sorted(maps.Keys(unbounded)) {
		out = append(out, fmt.Sprintf("variant %s has no ScaledObject floor or ceiling at %d of %d steps: %s",
			v, unbounded[v], len(cycles), why))
	}
	return out
}

// ControllerVariantsText is the lines the capture prints of how each name
// the controller published figures by was matched to a variant: the
// variant and how, or that it matched none and why.
func ControllerVariantsText(scalers []learnreplay.CaptureScaler) []string {
	lines := make([]string, 0, len(scalers))
	for _, s := range scalers {
		how := "its HPA scales it"
		if s.By == matchedByName {
			how = "the variant has its name"
		}
		if s.Variant == "" {
			lines = append(lines, fmt.Sprintf("controller's %s matched no variant at %d steps, its figures not on any cycle: %s", s.Name, s.Steps, s.Why))
			continue
		}
		lines = append(lines, fmt.Sprintf("controller's %s is variant %s at %d steps (%s)", s.Name, s.Variant, s.Steps, how))
	}
	return lines
}

// ControllerText is the line the capture prints of the controller's
// series: those present, those absent, and those unchecked and why.
func ControllerText(series []learnreplay.CaptureSeries) string {
	var present, absent, unchecked []string
	for _, c := range series {
		switch {
		case c.Err != "":
			unchecked = append(unchecked, c.Name+": "+c.Err)
		case !c.Present:
			absent = append(absent, c.Name)
		default:
			present = append(present, c.Name)
		}
	}
	var parts []string
	if len(present) > 0 {
		parts = append(parts, "present "+strings.Join(present, ", "))
	}
	if len(absent) > 0 {
		parts = append(parts, "absent "+strings.Join(absent, ", ")+" (no controller published it in the window)")
	}
	if len(unchecked) > 0 {
		parts = append(parts, "unchecked "+strings.Join(unchecked, "; "))
	}
	if len(parts) == 0 {
		return "controller's series: none read"
	}
	return "controller's series: " + strings.Join(parts, "; ")
}
