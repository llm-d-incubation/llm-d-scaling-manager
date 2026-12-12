package collector

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	v1 "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	"sigs.k8s.io/gateway-api-inference-extension/apix/v1alpha2"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// gateEPPConfig is a synthetic decode EPP's configuration: a concurrency
// cap with its own in-flight producer, and a request TTL.
const gateEPPConfig = `apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
featureGates: [flowControl]
plugins:
- type: inflight-load-producer
- name: decode-cap
  type: concurrency-detector
  parameters:
    maxConcurrency: 20
flowControl:
  defaultRequestTTL: 20s
  saturationDetector:
    pluginRef: decode-cap
`

const gateNS = "team-a"

func gateScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(s))
	require.NoError(t, v1.Install(s))
	require.NoError(t, v1alpha2.Install(s))
	return s
}

// gateObjects is a pool of role decode whose endpoint picker Pod mounts its
// configuration from a ConfigMap, the volume as vol gives it.
func gateObjects(vol corev1.VolumeSource, args ...string) []client.Object {
	pool := &v1.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: "pool-d", Namespace: gateNS}}
	pool.Spec.Selector.MatchLabels = map[v1.LabelKey]v1.LabelValue{roleLabel: "decode", "app": "engine"}
	pool.Spec.EndpointPickerRef.Name = "epp-d"
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "epp-d", Namespace: gateNS},
		Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "epp-d"}}}
	if args == nil {
		args = []string{"--pool-name=pool-d", "--config-file", "/etc/epp/config.yaml"}
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "epp-d-1", Namespace: gateNS, Labels: map[string]string{"app": "epp-d"}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "epp", Image: "registry.example/router/epp:v1.0.0", Args: args,
				VolumeMounts: []corev1.VolumeMount{{Name: "cfg", MountPath: "/etc/epp"}}}},
			Volumes: []corev1.Volume{{Name: "cfg", VolumeSource: vol}},
		}}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "epp-d-config", Namespace: gateNS},
		Data: map[string]string{"config.yaml": gateEPPConfig}}
	return []client.Object{pool, svc, pod, cm}
}

func configMapVolume() corev1.VolumeSource {
	return corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "epp-d-config"}}}
}

func gateReader(t *testing.T, objs []client.Object, funcs interceptor.Funcs) client.Reader {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(gateScheme(t)).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

func TestReadPoolEPP_ReadsTheConfigMapTheFlagMounts(t *testing.T) {
	e := readPoolEPP(context.Background(), gateReader(t, gateObjects(configMapVolume()), interceptor.Funcs{}), gateNS, "pool-d")
	require.Equal(t, domain.ReadOK, e.Read.Outcome, e.Read.Words())
	assert.Equal(t, domain.RoleDecode, e.Role, "the role is the pool selector's")
	assert.Equal(t, domain.Param[string]{Value: "v1.0.0", Source: domain.ParamCluster, Note: "the image tag"}, e.Version)
	assert.Equal(t, domain.Param[float64]{Value: 20, Source: domain.ParamCluster}, e.TTLSeconds)
	require.Len(t, e.Stages, 1)
	assert.Equal(t, domain.Param[float64]{Value: 20, Source: domain.ParamCluster}, e.Stages[0].Cap)

	// Inline --config-text needs no ConfigMap.
	objs := gateObjects(configMapVolume(), "--config-text", gateEPPConfig)
	e = readPoolEPP(context.Background(), gateReader(t, objs[:3], interceptor.Funcs{}), gateNS, "pool-d")
	require.Equal(t, domain.ReadOK, e.Read.Outcome, e.Read.Words())
	assert.Equal(t, 20.0, e.TTLSeconds.Value)
}

// Forbidden, not found and unreadable are three states, each naming the
// request that stopped the read; none reads as an absent gate, and none
// carries a figure.
func TestReadPoolEPP_ForbiddenNotFoundUnreadableAreDistinct(t *testing.T) {
	forbidCM := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*corev1.ConfigMap); ok {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, key.Name, errors.New("rbac"))
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	forbidPods := interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if _, ok := list.(*corev1.PodList); ok {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("rbac"))
		}
		return c.List(ctx, list, opts...)
	}}
	broken := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*corev1.Service); ok {
			return errors.New("connection refused")
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	secret := corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "epp-d-secret"}}
	noCM := gateObjects(configMapVolume())[:3]

	for _, tc := range []struct {
		name    string
		objs    []client.Object
		funcs   interceptor.Funcs
		pool    string
		outcome domain.ReadOutcome
		words   string
	}{
		{"configmap forbidden", gateObjects(configMapVolume()), forbidCM, "pool-d", domain.ReadForbidden,
			"read forbidden: get configmaps epp-d-config in ns team-a"},
		{"pods forbidden", gateObjects(configMapVolume()), forbidPods, "pool-d", domain.ReadForbidden,
			"read forbidden: list pods in ns team-a"},
		{"configmap not found", noCM, interceptor.Funcs{}, "pool-d", domain.ReadNotFound,
			"read notfound: get configmaps epp-d-config in ns team-a"},
		{"pool not found", gateObjects(configMapVolume()), interceptor.Funcs{}, "pool-x", domain.ReadNotFound,
			"read notfound: get inferencepools pool-x in ns team-a"},
		{"service unreadable", gateObjects(configMapVolume()), broken, "pool-d", domain.ReadUnreadable,
			"read unreadable: get services epp-d in ns team-a (connection refused)"},
		{"in a secret", gateObjects(secret), interceptor.Funcs{}, "pool-d", domain.ReadUnreadable,
			"read unreadable (the configuration is in the Secret epp-d-secret: not read (no secrets verb))"},
		{"in the image", gateObjects(configMapVolume(), "--pool-name=pool-d"), interceptor.Funcs{}, "pool-d", domain.ReadUnreadable,
			"read unreadable (no --config-file or --config-text: the image's built-in configuration)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := readPoolEPP(context.Background(), gateReader(t, tc.objs, tc.funcs), gateNS, tc.pool)
			assert.Equal(t, tc.outcome, e.Read.Outcome)
			assert.Equal(t, tc.words, e.Read.Words())
			assert.False(t, e.TTLSeconds.Known(), "a failed read carries no TTL")
			assert.Empty(t, e.Stages, "a failed read carries no stage")
			// The default the consumer fills says why.
			d := domain.RouterGate{EPPs: []domain.EPPGate{e}}.WithDefaults()
			assert.Equal(t, domain.ParamDefault, d.EPPs[0].TTLSeconds.Source)
			assert.Contains(t, d.EPPs[0].TTLSeconds.SourceWords(), tc.words)
		})
	}
}

// A v1alpha2 pool is read where the API holds no v1 one.
func TestReadPoolEPP_FallsBackToV1alpha2(t *testing.T) {
	objs := gateObjects(configMapVolume())
	alpha := &v1alpha2.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: "pool-d", Namespace: gateNS}}
	alpha.Spec.Selector = map[v1alpha2.LabelKey]v1alpha2.LabelValue{roleLabel: "decode"}
	alpha.Spec.ExtensionRef.Name = "epp-d"
	objs[0] = alpha
	e := readPoolEPP(context.Background(), gateReader(t, objs, interceptor.Funcs{}), gateNS, "pool-d")
	require.Equal(t, domain.ReadOK, e.Read.Outcome, e.Read.Words())
	assert.Equal(t, domain.RoleDecode, e.Role)
}

func TestReadCoordinator(t *testing.T) {
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "coord", Namespace: gateNS}}
	dep.Spec.Template.Spec = corev1.PodSpec{
		Containers: []corev1.Container{{Name: "c", Image: "registry.example/router/coordinator:v1.1.0",
			Args: []string{"--config=/cfg/c.yaml"}, VolumeMounts: []corev1.VolumeMount{{Name: "cfg", MountPath: "/cfg"}}}},
		Volumes: []corev1.Volume{{Name: "cfg", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "coord-cfg"},
			Items:                []corev1.KeyToPath{{Key: "pipeline", Path: "c.yaml"}}}}}},
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "coord-cfg", Namespace: gateNS},
		Data: map[string]string{"pipeline": "pipeline:\n  steps:\n  - type: prefill\n  - type: decode\n"}}
	c := readCoordinator(context.Background(), gateReader(t, []client.Object{dep, cm}, interceptor.Funcs{}), gateNS)
	require.NotNil(t, c)
	assert.Equal(t, domain.ReadOK, c.Read.Outcome, c.Read.Words())
	assert.Equal(t, []string{"prefill", "decode"}, c.Steps)
	assert.Equal(t, "v1.1.0", c.Version.Value)

	forbid := interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
		return apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "", errors.New("rbac"))
	}}
	c = readCoordinator(context.Background(), gateReader(t, nil, forbid), gateNS)
	assert.Equal(t, "read forbidden: list deployments in ns team-a", c.Read.Words())
	c = readCoordinator(context.Background(), gateReader(t, nil, interceptor.Funcs{}), gateNS)
	assert.Equal(t, domain.ReadNotFound, c.Read.Outcome)
}

// gateResults is the router's series for a decode EPP serving model-a with
// a v1.1.0 concurrency detector that exports its capacity.
func gateResults(capacity float64) map[string]*source.MetricResult {
	job := func(v float64, kv ...string) source.MetricValue {
		l := map[string]string{"job": "epp-d"}
		for i := 0; i+1 < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		return source.MetricValue{Labels: l, Value: v}
	}
	r := map[string]*source.MetricResult{
		registration.QueryFlowControlPoolModels: {Values: []source.MetricValue{poolSeries("pool-d", 0, seriesModelLabel, "model-a")}},
		registration.QueryRouterEPPModels: {Values: []source.MetricValue{job(1, seriesModelLabel, "model-a"),
			{Labels: map[string]string{"job": "epp-p", seriesModelLabel: "model-a"}, Value: 1}}},
		registration.QueryRouterPrefillEPPs:       {Values: []source.MetricValue{{Labels: map[string]string{"job": "epp-p"}, Value: 1}}},
		registration.QueryRouterCoordinatorServes: {Values: []source.MetricValue{{Labels: map[string]string{}, Value: 1}}},
		registration.QueryRouterEPPInfo:           {Values: []source.MetricValue{job(1, "build_ref", "v1.1.0")}},
		registration.QueryRouterDetectors:         {Values: []source.MetricValue{job(1, "detector", "decode-cap", "stage", "")}},
	}
	if capacity > 0 {
		r[registration.QueryRouterDetectorCapacity] = &source.MetricResult{Values: []source.MetricValue{job(capacity, "detector", "decode-cap", "stage", "")}}
	}
	return r
}

func collectGate(t *testing.T, results map[string]*source.MetricResult, reader client.Reader) *domain.RouterGate {
	t.Helper()
	src := &mockMetricsSource{refreshFunc: func(context.Context, source.RefreshSpec) (map[string]*source.MetricResult, error) {
		return results, nil
	}}
	c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	if reader != nil {
		c.SetRouterGateReader(reader)
	}
	c.BeginRecordingCycle(true)
	defer c.EndCycle()
	c.RecordRouterGate(true)
	return c.CollectRouterGate(context.Background(), "model-a", gateNS, map[string]int{domain.RoleDecode: 2, domain.RolePrefill: 1})
}

// The metrics come first: a capacity the router exports beats the cluster's
// configuration, which fills what the metrics do not give (the TTL).
func TestCollectRouterGate_MetricsFirstThenCluster(t *testing.T) {
	reader := gateReader(t, gateObjects(configMapVolume()), interceptor.Funcs{})
	g := collectGate(t, gateResults(50), reader)
	require.NotNil(t, g)
	assert.Equal(t, domain.RouterLayoutCoordinated, g.Layout.Value)
	e := g.EPP(domain.RoleDecode)
	require.NotNil(t, e)
	require.Len(t, e.Stages, 1)
	assert.Equal(t, domain.ParamMetric, e.Stages[0].Cap.Source)
	assert.Equal(t, 25.0, e.Stages[0].Cap.Value, "50 over the 2 decode endpoints")
	assert.Equal(t, domain.Param[float64]{Value: 20, Source: domain.ParamCluster}, e.TTLSeconds)
	assert.Equal(t, domain.ParamMetric, e.Version.Source)
	capE, ttl := g.DecodeQueueFeed()
	assert.Equal(t, [2]float64{25, 20}, [2]float64{capE, ttl})

	// No exported capacity (v1.0.0): the cluster's cap.
	g = collectGate(t, gateResults(0), reader)
	capE, ttl = g.DecodeQueueFeed()
	assert.Equal(t, [2]float64{20, 20}, [2]float64{capE, ttl})
	assert.Equal(t, domain.ParamCluster, g.EPP(domain.RoleDecode).Stages[0].Cap.Source)

	// No reader: what the metrics say, no TTL.
	g = collectGate(t, gateResults(0), nil)
	capE, ttl = g.DecodeQueueFeed()
	assert.Equal(t, [2]float64{0, 0}, [2]float64{capE, ttl})
}

// Off, nothing is issued or read.
func TestCollectRouterGate_OffReadsNothing(t *testing.T) {
	calls := 0
	src := &mockMetricsSource{refreshFunc: func(context.Context, source.RefreshSpec) (map[string]*source.MetricResult, error) {
		calls++
		return gateResults(50), nil
	}}
	reads := 0
	reader := gateReader(t, gateObjects(configMapVolume()), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			reads++
			return c.Get(ctx, key, obj, opts...)
		}})
	c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	c.SetRouterGateReader(reader)
	c.BeginRecordingCycle(true)
	assert.Nil(t, c.CollectRouterGate(context.Background(), "model-a", gateNS, nil), "the option not turned on")
	c.RecordRouterGate(true)
	c.EndCycle()
	c.BeginRecordingCycle(true)
	assert.Nil(t, c.CollectRouterGate(context.Background(), "model-a", gateNS, nil), "a new cycle turns it off again")
	c.EndCycle()
	c.BeginRecordingCycle(false)
	c.RecordRouterGate(true)
	assert.Nil(t, c.CollectRouterGate(context.Background(), "model-a", gateNS, nil), "a cycle that does not record")
	c.EndCycle()
	assert.Zero(t, calls)
	assert.Zero(t, reads)
}

func TestRouterGateQueries_LeavesThePoolJoinToFlowControl(t *testing.T) {
	q := RouterGateQueries()
	assert.NotContains(t, q, registration.QueryFlowControlPoolModels)
	assert.Contains(t, q, registration.QueryRouterDetectors)
	assert.Len(t, q, len(registration.RouterGateQueries)-1)
}

func TestServingPodsByRole(t *testing.T) {
	rows := []domain.ReplicaMetrics{
		{VariantName: "d", Ready: true}, {VariantName: "d", Ready: true}, {VariantName: "d"},
		{VariantName: "p", Ready: true}, {VariantName: "d", Ready: true, FromWarmPool: true},
	}
	roles := map[string]string{"d": domain.RoleDecode, "p": domain.RolePrefill}
	assert.Equal(t, map[string]int{domain.RoleDecode: 2, domain.RolePrefill: 1},
		ServingPodsByRole(rows, func(v string) string { return roles[v] }))
}

// A TTL the configuration leaves unset is the default of the version read:
// the series' build first, else the image's tag.
func TestCollectRouterGate_UnsetTTLFollowsTheVersionRead(t *testing.T) {
	for _, tc := range []struct {
		image, build string
		ttl          float64
	}{
		{"registry.example/router/epp:v1.0.0", "", 60},
		{"registry.example/router/epp:v0.9.0", "", 0},
		{"registry.example/router/epp:v0.9.0", "v1.1.0", 60},
	} {
		objs := gateObjects(configMapVolume())
		objs[2].(*corev1.Pod).Spec.Containers[0].Image = tc.image
		objs[3].(*corev1.ConfigMap).Data["config.yaml"] = strings.Replace(gateEPPConfig, "  defaultRequestTTL: 20s\n", "", 1)
		results := gateResults(0)
		if tc.build == "" {
			delete(results, registration.QueryRouterEPPInfo)
		} else {
			results[registration.QueryRouterEPPInfo].Values[0].Labels["build_ref"] = tc.build
		}
		g := collectGate(t, results, gateReader(t, objs, interceptor.Funcs{}))
		e := g.EPP(domain.RoleDecode)
		require.NotNil(t, e, tc.image)
		assert.Equal(t, domain.ParamCluster, e.TTLSeconds.Source, tc.image)
		assert.Equal(t, tc.ttl, e.TTLSeconds.Value, "%s %s: %s", tc.image, tc.build, e.TTLSeconds.Note)
	}
}

// The controller reads the gate wherever it prices TTFT, recording or not:
// its collector holds the API reader. A collector without one, a capture's
// (the planner's), reads nothing there: the planner never reads the
// cluster for the gate.
func TestCollectRouterGate_ThePricedNamespaceIsReadOnlyWithTheReader(t *testing.T) {
	calls, reads := 0, 0
	src := &mockMetricsSource{refreshFunc: func(context.Context, source.RefreshSpec) (map[string]*source.MetricResult, error) {
		calls++
		return gateResults(0), nil
	}}
	reader := gateReader(t, gateObjects(configMapVolume()), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			reads++
			return c.Get(ctx, key, obj, opts...)
		}})
	endpoints := map[string]int{domain.RoleDecode: 2, domain.RolePrefill: 1}

	capture := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	capture.BeginRecordingCycle(false)
	capture.ReadTTFTInputsIn(map[string]bool{gateNS: true})
	assert.Nil(t, capture.CollectRouterGate(context.Background(), "model-a", gateNS, endpoints), "no reader: nothing read")
	capture.EndCycle()
	assert.Zero(t, calls+reads)

	ctl := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	ctl.SetRouterGateReader(reader)
	ctl.BeginRecordingCycle(false)
	ctl.ReadTTFTInputsIn(map[string]bool{"other": true})
	assert.Nil(t, ctl.CollectRouterGate(context.Background(), "model-a", gateNS, endpoints), "a namespace not priced")
	ctl.ReadTTFTInputsIn(map[string]bool{gateNS: true})
	g := ctl.CollectRouterGate(context.Background(), "model-a", gateNS, endpoints)
	ctl.EndCycle()
	require.NotNil(t, g, "a priced namespace is read, recording or not")
	assert.Equal(t, domain.ParamCluster, g.EPP(domain.RoleDecode).TTLSeconds.Source)
	assert.NotZero(t, reads)
}
