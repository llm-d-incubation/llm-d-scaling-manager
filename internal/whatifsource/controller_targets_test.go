package whatifsource

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// kindSeries is testdata/kind-controller-series.json: what a kind cluster's
// Prometheus held of the controller's series, of the HPA kube-state-metrics
// exports of its ScaledObject, and of the Pod owners, saved by an instant
// query of each (the data.result of the answer), with the namespace the
// model ran in. The controller published there by the ScaledObject's name
// (dev-model-decode-llmsm); a capture names the variant by the Deployment
// (dev-model-decode).
type kindSeries struct {
	Namespace string
	Series    map[string][]struct {
		Metric map[string]string
		Value  [2]any
	}
}

// loadKindSeries reads the fixture, every namespace label of the model's
// namespace moved to testNS.
func loadKindSeries(t *testing.T) map[string][]scrapedSample {
	t.Helper()
	b, err := os.ReadFile("testdata/kind-controller-series.json")
	require.NoError(t, err)
	var k kindSeries
	require.NoError(t, json.Unmarshal(b, &k))
	require.NotEmpty(t, k.Namespace)
	out := map[string][]scrapedSample{}
	for name, results := range k.Series {
		for _, r := range results {
			l := map[string]string{}
			for key, v := range r.Metric {
				if (key == constants.LabelNamespace || key == exportedNamespace) && v == k.Namespace {
					v = testNS
				}
				l[key] = v
			}
			s, ok := r.Value[1].(string)
			require.True(t, ok, "%s: value %v", name, r.Value)
			v, err := strconv.ParseFloat(s, 64)
			require.NoError(t, err)
			out[name] = append(out[name], scrapedSample{labels: l, value: v})
		}
	}
	return out
}

// serveKindSeries answers the capture's queries from the fixture: each
// controller query evaluated on the saved series, the HPA series as saved,
// and the fleet as kube-state-metrics showed the HPA's target's Pod. It
// returns the variant the HPA scales and the name the controller published
// it by.
func serveKindSeries(t *testing.T, srv *promtest.Server, raw map[string][]scrapedSample) (target, scaler string) {
	t.Helper()
	for _, s := range ControllerSeries {
		values := evalControllerQuery(t, ControllerQuery(testNS, s), raw[s])
		series := make([]promtest.Series, 0, len(values))
		for labels, v := range values {
			l := map[string]string{}
			for _, kv := range strings.Split(labels, ",") {
				if k, val, ok := strings.Cut(kv, "="); ok {
					l[k] = val
				}
			}
			series = append(series, promtest.Const(l, v))
		}
		srv.Set(ControllerQuery(testNS, s), series...)
	}
	k := KSMQueries(testNS)
	for name, q := range map[string]string{"kube_horizontalpodautoscaler_info": k.HPAInfo,
		"kube_horizontalpodautoscaler_labels": k.HPALabels} {
		for _, s := range raw[name] {
			srv.Add(q, promtest.Const(s.labels, s.value))
		}
	}
	require.Len(t, raw["kube_horizontalpodautoscaler_info"], 1, "premise: the fixture holds one HPA")
	hpa := raw["kube_horizontalpodautoscaler_info"][0].labels
	target = hpa["scaletargetref_name"]
	scaler = strings.TrimPrefix(hpa["horizontalpodautoscaler"], kedaHPAPrefix)
	for _, p := range raw["kube_pod_owner"] {
		hash, ok := strings.CutPrefix(p.labels["owner_name"], target+"-")
		if !ok {
			continue
		}
		pod := p.labels["pod"]
		addKSMPod(srv, ksmPod{name: pod, deployment: target, hash: hash, node: "n1", role: "decode", ready: true,
			created: t0.Add(-time.Hour), started: t0.Add(-time.Hour), readySince: t0.Add(-50 * time.Minute)})
		baseFleet(t, srv, pod)
		return target, scaler
	}
	require.Failf(t, "no Pod", "the fixture has no Pod owned by a ReplicaSet of %s", target)
	return "", ""
}

// On the series a real controller published in kind, the capture puts the
// controller's figures on the variant: the controller names it by its
// ScaledObject, the capture by its Deployment, and the HPA kube-state-metrics
// exports links the two. Matched by name alone, as the capture did before,
// no cycle has a reading.
func TestCapture_TheKindControllersFiguresReachTheDeploymentsVariant(t *testing.T) {
	raw := loadKindSeries(t)
	srv := promtest.New()
	defer srv.Close()
	target, scaler := serveKindSeries(t, srv, raw)
	require.NotEqual(t, target, scaler, "premise: the controller names the variant otherwise than the capture")
	require.NotEmpty(t, raw[constants.LLMSMReplicasSuggested], "premise: the controller published X")
	for _, s := range raw[constants.LLMSMReplicasSuggested] {
		require.Equal(t, scaler, s.labels[constants.LabelVariantName], "premise: X is published by the ScaledObject's name")
	}
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0.Add(2 * 15 * time.Second),
		Step: 15 * time.Second, KubeStateMetrics: true}
	d, sum := capture(t, opts)

	require.Len(t, d.window.Variants, 1)
	require.Equal(t, target, d.window.Variants[0].Name, "the capture names the variant by its Deployment")
	require.Len(t, d.cycles, 3)
	with := 0
	for _, c := range d.cycles {
		for _, s := range c.Input.VariantStates {
			if s.VariantName == target && s.Controller != nil {
				with++
				assert.True(t, s.Controller.SuggestedSet)
				assert.True(t, s.Controller.ProvidedSet)
			}
		}
	}
	assert.Equal(t, 3, with, "every cycle carries the controller's reading")
	want := []learnreplay.CaptureScaler{{Name: scaler, Variant: target, By: matchedByHPA, Steps: 3}}
	assert.Equal(t, want, d.window.ControllerVariants, "the window line records the match")
	assert.Equal(t, want, sum.ControllerVariants)
	assert.Equal(t, []string{"controller's " + scaler + " is variant " + target + " at 3 steps (its HPA scales it)"},
		ControllerVariantsText(sum.ControllerVariants))

	// The old match, by name alone: the same readings land on no cycle.
	var c controllerReadings
	for at := range 3 {
		c.reading(model.TimeFromUnixNano(t0.Add(time.Duration(at)*15*time.Second).UnixNano()), scaler).SuggestedSet = true
	}
	byName, matched := matchControllerVariants(c, scalerTargets{why: "none read"}, d.window.Variants)
	assert.Empty(t, byName, "matched by name alone, no cycle has a reading")
	require.Len(t, matched, 1)
	assert.Empty(t, matched[0].Variant)
	assert.Equal(t, 3, matched[0].Steps, "the unmatched readings are counted, not dropped")
}

// hpaInfo is kube_horizontalpodautoscaler_info of hpa, scaling kind/name.
func hpaInfo(hpa, kind, name string) promtest.Series {
	return promtest.Const(map[string]string{constants.LabelNamespace: testNS, "horizontalpodautoscaler": hpa,
		"scaletargetref_kind": kind, "scaletargetref_name": name}, 1)
}

// Each name the controller publishes by is matched to the variant its
// ScaledObject's HPA scales, whatever the ScaledObject is named and
// whatever it scales; else to the variant of its own name; else to none,
// with why, and its steps counted. Nothing it published is dropped unsaid.
func TestMatchControllerVariants(t *testing.T) {
	type want struct{ variant, by, why string }
	for _, tc := range []struct {
		name     string
		ksm      bool
		hpa      []promtest.Series
		labels   []promtest.Series
		failHPA  bool
		failPart bool
		variants []string
		scalers  map[string]want
	}{
		{name: "the default name, <deployment>-llmsm", ksm: true,
			hpa:      []promtest.Series{hpaInfo("keda-hpa-qwen-decode-llmsm", "Deployment", "qwen-decode")},
			variants: []string{"qwen-decode"},
			scalers:  map[string]want{"qwen-decode-llmsm": {"qwen-decode", matchedByHPA, ""}}},
		{name: "a ScaledObject named otherwise than its Deployment", ksm: true,
			hpa:      []promtest.Series{hpaInfo("keda-hpa-team-a-scaler", "Deployment", "qwen-decode")},
			variants: []string{"qwen-decode"},
			scalers:  map[string]want{"team-a-scaler": {"qwen-decode", matchedByHPA, ""}}},
		{name: "a LeaderWorkerSet target", ksm: true,
			hpa:      []promtest.Series{hpaInfo("keda-hpa-glm-llmsm", "LeaderWorkerSet", "glm")},
			variants: []string{"glm"},
			scalers:  map[string]want{"glm-llmsm": {"glm", matchedByHPA, ""}}},
		{name: "an HPA named by the ScaledObject, its part-of label exported", ksm: true,
			hpa: []promtest.Series{hpaInfo("my-hpa", "Deployment", "qwen-decode")},
			labels: []promtest.Series{promtest.Const(map[string]string{constants.LabelNamespace: testNS,
				"horizontalpodautoscaler": "my-hpa", ksmHPAPartOf: "qwen-so"}, 1)},
			variants: []string{"qwen-decode"},
			scalers:  map[string]want{"qwen-so": {"qwen-decode", matchedByHPA, ""}}},
		{name: "a KEDA HPA whose part-of label the ScaledObject's own labels replaced", ksm: true,
			hpa: []promtest.Series{hpaInfo("keda-hpa-qwen-decode-llmsm", "Deployment", "qwen-decode")},
			labels: []promtest.Series{promtest.Const(map[string]string{constants.LabelNamespace: testNS,
				"horizontalpodautoscaler": "keda-hpa-qwen-decode-llmsm", ksmHPAPartOf: "llm-d"}, 1)},
			variants: []string{"qwen-decode"},
			scalers:  map[string]want{"qwen-decode-llmsm": {"qwen-decode", matchedByHPA, ""}}},
		{name: "an HPA named by the ScaledObject, its labels unreadable", ksm: true, failPart: true,
			hpa:      []promtest.Series{hpaInfo("my-hpa", "Deployment", "qwen-decode")},
			variants: []string{"qwen-decode"},
			scalers:  map[string]want{"qwen-so": {why: "kube_horizontalpodautoscaler_labels could not be read"}}},
		{name: "an HPA named by the ScaledObject, no part-of label", ksm: true,
			hpa:      []promtest.Series{hpaInfo("my-hpa", "Deployment", "qwen-decode")},
			variants: []string{"qwen-decode"},
			scalers:  map[string]want{"qwen-so": {why: "kube-state-metrics shows no HPA of it (keda-hpa-qwen-so"}}},
		{name: "no HPA series", ksm: true, variants: []string{"qwen-decode"},
			scalers: map[string]want{"qwen-decode-llmsm": {why: "kube-state-metrics shows no HPA of it"}}},
		{name: "the HPA series unreadable", ksm: true, failHPA: true, variants: []string{"qwen-decode"},
			scalers: map[string]want{"qwen-decode-llmsm": {why: "kube_horizontalpodautoscaler_info could not be read"}}},
		{name: "no kube-state-metrics", variants: []string{"qwen-decode"},
			scalers: map[string]want{"qwen-decode-llmsm": {why: "the capture read no kube-state-metrics"}}},
		{name: "no kube-state-metrics, the variant named as the ScaledObject (--role-of)", variants: []string{"qwen-decode-llmsm"},
			scalers: map[string]want{"qwen-decode-llmsm": {"qwen-decode-llmsm", matchedByName, ""}}},
		{name: "the HPA scales no captured variant", ksm: true,
			hpa:      []promtest.Series{hpaInfo("keda-hpa-other-llmsm", "Deployment", "other")},
			variants: []string{"qwen-decode"},
			scalers:  map[string]want{"other-llmsm": {why: "its HPA scales Deployment/other, no variant the capture found"}}},
		{name: "two names on one variant: the HPA's wins", ksm: true,
			hpa:      []promtest.Series{hpaInfo("keda-hpa-qwen-decode-llmsm", "Deployment", "qwen-decode")},
			variants: []string{"qwen-decode"},
			scalers: map[string]want{"qwen-decode-llmsm": {"qwen-decode", matchedByHPA, ""},
				"qwen-decode": {why: "its variant qwen-decode has the figures of qwen-decode-llmsm"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := promtest.New()
			defer srv.Close()
			k := KSMQueries(testNS)
			srv.Set(k.HPAInfo, tc.hpa...)
			srv.Set(k.HPALabels, tc.labels...)
			if tc.failHPA {
				srv.Fail(k.HPAInfo, "forbidden")
			}
			if tc.failPart {
				srv.Fail(k.HPALabels, "forbidden")
			}
			from := t0
			to := t0.Add(15 * time.Second)
			opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: from, To: to, Step: 15 * time.Second,
				KubeStateMetrics: tc.ksm}
			api := newWindowAPI(opts.Prometheus, from, to, opts.Step, 0, nil)
			targets, _, err := scalerTargetsOf(context.Background(), api, opts)
			require.NoError(t, err)
			var c controllerReadings
			for scaler := range tc.scalers {
				for _, at := range []time.Time{from, to} {
					r := c.reading(model.TimeFromUnixNano(at.UnixNano()), scaler)
					r.Suggested, r.SuggestedSet = 3, true
				}
			}
			variants := make([]learnreplay.CaptureVariant, 0, len(tc.variants))
			for _, v := range tc.variants {
				variants = append(variants, learnreplay.CaptureVariant{Name: v})
			}
			byTime, matched := matchControllerVariants(c, targets, variants)
			require.Len(t, matched, len(tc.scalers), "every name is listed: %+v", matched)
			for _, m := range matched {
				w, ok := tc.scalers[m.Name]
				require.True(t, ok, m.Name)
				assert.Equal(t, 2, m.Steps, "%s: both steps counted", m.Name)
				assert.Equal(t, w.variant, m.Variant, m.Name)
				assert.Equal(t, w.by, m.By, m.Name)
				if w.why == "" {
					assert.Empty(t, m.Why, m.Name)
					for _, at := range []time.Time{from, to} {
						r := byTime[model.TimeFromUnixNano(at.UnixNano())][m.Variant]
						require.NotNil(t, r, "%s at %s", m.Name, at)
						assert.Equal(t, 3, r.Suggested)
					}
					continue
				}
				assert.Contains(t, m.Why, w.why, m.Name)
				line := ControllerVariantsText([]learnreplay.CaptureScaler{m})[0]
				assert.Contains(t, line, "matched no variant at 2 steps", m.Name)
			}
		})
	}
}

// A step at which kube-state-metrics shows no HPA (a missed scrape) takes
// the window's latest: the figures of every step land on the variant.
func TestScalerTargets_AStepWithoutTheHPATakesTheLatest(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	srv.Set(KSMQueries(testNS).HPAInfo, promtest.Series{Labels: hpaInfo("keda-hpa-q-llmsm", "Deployment", "q").Labels,
		Value: func(at time.Time) (float64, bool) { return 1, at.Equal(t0) }})
	to := t0.Add(2 * 15 * time.Second)
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: to, Step: 15 * time.Second, KubeStateMetrics: true}
	targets, n, err := scalerTargetsOf(context.Background(), newWindowAPI(opts.Prometheus, t0, to, opts.Step, 0, nil), opts)
	require.NoError(t, err)
	assert.Equal(t, 4, n, "four range queries: the HPAs' labels, their targets and their two bounds")
	for at := t0; !at.After(to); at = at.Add(15 * time.Second) {
		got, ok := targets.of(model.TimeFromUnixNano(at.UnixNano()), "q-llmsm")
		require.True(t, ok, at)
		assert.Equal(t, scaleTarget{kind: "Deployment", name: "q"}, got, at)
	}
	_, ok := targets.of(model.TimeFromUnixNano(t0.UnixNano()), "r-llmsm")
	assert.False(t, ok)
}

// The replica bounds of the HPA KEDA makes of the variant's ScaledObject
// reach the variant on every cycle: the floor and ceiling the controller
// applied, read from minReplicaCount and maxReplicaCount, which the
// replayed controller applies in turn. Without them a ScaledObject held at
// min = max = 2 replays at the analyzers' ask of 1 while the controller
// recorded 2 (the first shadow run: 20 of 508 cycles matched). A minimum
// of 1 is not kept (KEDA writes 1 for 0, 1 or none); a refused bound is
// flagged, not read as none. The queries are spelled out, not taken from
// KSMQueries, so the test reads the series the capture must ask for.
func TestCapture_TheHPAsReplicaBoundsReachTheVariant(t *testing.T) {
	minQ := `kube_horizontalpodautoscaler_spec_min_replicas{namespace="` + testNS + `"}`
	maxQ := `kube_horizontalpodautoscaler_spec_max_replicas{namespace="` + testNS + `"}`
	for _, tc := range []struct {
		name             string
		min, max         float64
		fail, noHPA      bool
		wantMin, wantMax *int
		wantFlag         string
	}{
		{name: "min = max = 2", min: 2, max: 2, wantMin: intPtr(2), wantMax: intPtr(2)},
		{name: "a minimum of 1 says nothing", min: 1, max: 5, wantMax: intPtr(5)},
		{name: "refused", min: 2, max: 2, fail: true, wantFlag: "the HPAs' replica bounds could not be read"},
		// No HPA scales the variant, as in passive mode without KEDA: it
		// replays unbounded, and the capture says so.
		{name: "no HPA", min: 2, max: 2, noHPA: true,
			wantFlag: "has no ScaledObject floor or ceiling at 3 of 3 steps: kube-state-metrics shows no HPA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := loadKindSeries(t)
			srv := promtest.New()
			defer srv.Close()
			target, _ := serveKindSeries(t, srv, raw)
			hpa := raw["kube_horizontalpodautoscaler_info"][0].labels["horizontalpodautoscaler"]
			labels := map[string]string{constants.LabelNamespace: testNS, "horizontalpodautoscaler": hpa}
			srv.Set(minQ, promtest.Const(labels, tc.min))
			srv.Set(maxQ, promtest.Const(labels, tc.max))
			if tc.fail {
				srv.Fail(minQ, "forbidden")
			}
			if tc.noHPA {
				srv.Set(KSMQueries(testNS).HPAInfo)
			}
			opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0.Add(2 * 15 * time.Second),
				Step: 15 * time.Second, KubeStateMetrics: true}
			d, sum := capture(t, opts)
			require.Len(t, d.cycles, 3)
			for i, c := range d.cycles {
				require.Len(t, c.Input.VariantStates, 1)
				s := c.Input.VariantStates[0]
				require.Equal(t, target, s.VariantName)
				assert.Equal(t, tc.wantMin, s.MinReplicas, "cycle %d: the floor", i)
				assert.Equal(t, tc.wantMax, s.MaxReplicas, "cycle %d: the ceiling", i)
			}
			var bounds []string
			for _, f := range sum.Flags {
				if strings.HasSuffix(f, "the replayed controller applies no ScaledObject floor or ceiling") {
					bounds = append(bounds, f)
				}
			}
			if tc.wantFlag == "" {
				assert.Empty(t, bounds, "flags: %q", sum.Flags)
				return
			}
			require.Len(t, bounds, 1, "flags: %q", sum.Flags)
			assert.Contains(t, bounds[0], tc.wantFlag)
		})
	}
}

// A variant left with no bound is flagged with why, and the steps it had
// none at: no kube-state-metrics read, or no HPA at some steps.
func TestSetReplicaBounds_FlagsEveryUnboundedVariant(t *testing.T) {
	cycles := func() []stepCycle {
		out := make([]stepCycle, 4)
		for i := range out {
			out[i].at = t0.Add(time.Duration(i) * 15 * time.Second)
			out[i].cycle.Input.VariantStates = []domain.VariantReplicaState{{VariantName: "p"}, {VariantName: "d"}}
		}
		return out
	}
	noKSM := scalerTargets{why: "the capture read no kube-state-metrics (--kube-state-metrics), so the scale target of its ScaledObject is unknown"}
	assert.Equal(t, []string{
		"variant d has no ScaledObject floor or ceiling at 4 of 4 steps: " + noKSM.why,
		"variant p has no ScaledObject floor or ceiling at 4 of 4 steps: " + noKSM.why,
	}, setReplicaBounds(cycles(), noKSM))

	// d's HPA is seen at the first two steps only; p's at every step.
	two := 2
	at := func(i int) model.Time {
		return model.TimeFromUnixNano(t0.Add(time.Duration(i) * 15 * time.Second).UnixNano())
	}
	some := scalerTargets{at: map[model.Time]map[string]scaleTarget{}}
	for i := range 4 {
		some.at[at(i)] = map[string]scaleTarget{"p-so": {kind: "Deployment", name: "p", max: &two}}
		if i < 2 {
			some.at[at(i)]["d-so"] = scaleTarget{kind: "Deployment", name: "d", max: &two}
		}
	}
	got := setReplicaBounds(cycles(), some)
	require.Len(t, got, 1, "%q", got)
	assert.Contains(t, got[0], "variant d has no ScaledObject floor or ceiling at 2 of 4 steps: kube-state-metrics shows no HPA")

	// The bounds query refused is said once, not per variant.
	assert.Equal(t, []string{"the HPAs' replica bounds could not be read: x"},
		setReplicaBounds(cycles(), scalerTargets{why: noKSM.why, boundsWhy: "the HPAs' replica bounds could not be read: x"}))
}

// intPtr is a pointer to n.
func intPtr(n int) *int { return &n }
