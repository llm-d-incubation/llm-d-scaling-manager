package registry_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/passive"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/registry"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/crd"
)

// TestNoKEDAOnAnAPIServer runs the passive-without-KEDA path against a real
// API server that serves no KEDA and no LeaderWorkerSet CRD
// (docs/proposals/passive-without-keda.md): the detection reads absent from
// the API server's own 404, the workload source registers a labelled
// Deployment through an uncached metadata list and is not stopped by the
// LWS kind it cannot map, the model resolves passive (refused, as nothing
// configures it), and unlabelling the Deployment forgets it.
func TestNoKEDAOnAnAPIServer(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set: this test needs envtest (make setup-envtest)")
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	require.NoError(t, err)
	defer func() { _ = env.Stop() }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	present, err := crd.DetectKEDA(cfg)
	require.NoError(t, err)
	require.False(t, present, "an API server with no KEDA CRD must read absent")

	c, err := client.New(cfg, client.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)
	const ns = "no-keda"
	require.NoError(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	deploy := func(name string, labels map[string]string) *appsv1.Deployment {
		sel := map[string]string{"app": name}
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels,
				Annotations: map[string]string{registry.ModelIDAnnotation: "org/" + name, registry.MaxReplicasAnnotation: "4"}},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: sel},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: sel},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "registry.k8s.io/pause:3.10"}}},
				},
			},
		}
	}
	observed := deploy("observed", map[string]string{registry.ObserveLabel: "true"})
	require.NoError(t, c.Create(ctx, observed))
	require.NoError(t, c.Create(ctx, deploy("ignored", nil)))

	reg := registry.New(0)
	src := &registry.WorkloadSource{Reader: c, Registry: reg, Namespaces: []string{ns}, LeaderWorkerSets: true}
	src.Pass(ctx)

	snap := reg.Snapshot()
	require.Len(t, snap, 1, "only the labelled Deployment registers: %+v", snap)
	e := snap[0]
	require.Equal(t, "observed", e.Name)
	require.Equal(t, constants.DeploymentKind, e.Target.Kind)
	require.Equal(t, "observed", e.Target.Name)
	require.Equal(t, int32(4), *e.Target.MaxReplicas)
	require.Equal(t, registry.SourceWorkloadLabel, e.Metadata[registry.SourceKey])

	conf := config.NewTestConfig()
	conf.SetKEDAAbsent(true)
	res := (&passive.Resolver{Config: conf, Registry: reg}).Resolve(ns, "org/observed", e.Name)
	require.True(t, res.Found)
	require.Equal(t, passive.Hold, res.Mode)
	require.Equal(t, config.PassiveSourceNoKEDA, res.Source)

	live := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(observed), live))
	delete(live.Labels, registry.ObserveLabel)
	require.NoError(t, c.Update(ctx, live))
	src.Pass(ctx)
	_, ok := reg.Get(ns, "observed")
	require.False(t, ok, "an unlabelled Deployment must be forgotten")
}
