package steadystate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// rbacFrom reads one RBAC object from config/base/rbac, as the overlays
// install it.
func rbacFrom[T any](t *testing.T, file string) *T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "base", "rbac", file))
	require.NoError(t, err)
	var obj T
	require.NoError(t, yaml.Unmarshal(raw, &obj))
	return &obj
}

// TestModelWindowStore_OnAnAPIServer runs the store against a real API
// server, as the least-privileged identity the install makes: a service
// account bound only to the manager role (which reads and lists ConfigMaps)
// and to config/base/rbac/model-window-role.yaml, both read from the files
// the overlays render. It creates each model's ConfigMap, updates one, and a
// second controller restores them; a model dropped from memory loses its
// ConfigMap at the sweep. The sweep lists metadata alone, under the manager
// role's list. The Role writes no ConfigMap but the slots: the account may
// not update or delete another ConfigMap in its namespace. The negative
// control is the same account without the window Role: the API server
// forbids the write and nothing is created.
func TestModelWindowStore_OnAnAPIServer(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set: this test needs envtest (make setup-envtest)")
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	require.NoError(t, err)
	defer func() { _ = env.Stop() }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin, err := client.New(cfg, client.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)
	ns := config.SystemNamespace()
	require.NoError(t, admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))

	manager := rbacFrom[rbacv1.ClusterRole](t, "manager-clusterrole.yaml")
	require.NoError(t, admin.Create(ctx, manager))
	window := rbacFrom[rbacv1.Role](t, "model-window-role.yaml")
	window.Namespace = ns
	require.NoError(t, admin.Create(ctx, window))

	// identity is a service account bound to the manager role, and to the
	// window Role when withWindow is set, and a client acting as it.
	identity := func(name string, withWindow bool) client.Client {
		require.NoError(t, admin.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}))
		subjects := []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: ns}}
		require.NoError(t, admin.Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name + "-manager", Namespace: ns},
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: manager.Name},
			Subjects: subjects}))
		if withWindow {
			require.NoError(t, admin.Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name + "-window", Namespace: ns},
				RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: window.Name},
				Subjects: subjects}))
		}
		as := rest.CopyConfig(cfg)
		as.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + ns + ":" + name}
		c, err := client.New(as, client.Options{Scheme: scheme.Scheme})
		require.NoError(t, err)
		// The authorizer learns a binding from its informer: wait until the
		// manager role's list is granted.
		require.Eventually(t, func() bool {
			return c.List(ctx, &corev1.ConfigMapList{}, client.InNamespace(ns)) == nil
		}, 30*time.Second, 100*time.Millisecond)
		return c
	}

	t0 := time.Now().UTC().Truncate(time.Second)

	// Negative control first, on an empty namespace: without the Role, the
	// API server enforces RBAC and the write is forbidden.
	bare := identity("no-window-role", false)
	err = bare.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "probe", Namespace: ns}})
	require.True(t, apierrors.IsForbidden(err), "RBAC is enforced: %v", err)
	e := windowEngine(t, bare, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)})
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	assert.Empty(t, windowConfigMaps(t, admin), "nothing written without the Role")

	c := identity("controller-manager", true)
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e = windowEngine(t, c, spy)
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	cms := windowConfigMaps(t, admin)
	require.Len(t, cms, 2, "created, one per model")
	slotA, _ := windowOf(t, cms, "ns|a")
	require.NotEmpty(t, slotA)
	before := cms[slotA].ResourceVersion

	a := spy.out["ns|a"]
	a.Steps, a.Through = 4, t0
	spy.out["ns|a"] = a
	e.writeModelWindows(ctx, t0.Add(time.Minute))
	cm := windowConfigMaps(t, admin)[slotA]
	assert.NotEqual(t, before, cm.ResourceVersion, "updated")
	h, doc, why := modelWindowHolder(&cm)
	require.Empty(t, why)
	assert.Equal(t, "ns|a", h)
	assert.Equal(t, 4, doc.Window.Steps)

	next := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true}
	windowEngine(t, c, next).restoreModelWindows(ctx, t0.Add(2*time.Minute))
	assert.Equal(t, spy.out, next.in, "restored by the next controller")

	delete(spy.out, "ns|org/b-1")
	e.writeModelWindows(ctx, t0.Add(2*time.Minute))
	assert.Len(t, windowConfigMaps(t, admin), 2, "not before the sweep")
	e.writeModelWindows(ctx, t0.Add(learnedStateRefresh))
	cms = windowConfigMaps(t, admin)
	assert.Len(t, cms, 1, "the dropped model's ConfigMap is deleted")
	assert.Contains(t, cms, slotA)
	for op, text := range e.modelWindowStore.lastErr {
		t.Errorf("a store call failed: %s: %s", op, text)
	}

	// The Role writes the slots alone: another ConfigMap in the namespace
	// can be created, as create cannot be limited by name, but not updated
	// or deleted.
	other := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "scaling-manager-saturation-scaling-config", Namespace: ns},
		Data: map[string]string{"k": "v"}}
	require.NoError(t, c.Create(ctx, other))
	other.Data["k"] = "changed"
	assert.True(t, apierrors.IsForbidden(c.Update(ctx, other)), "update of another ConfigMap is forbidden")
	assert.True(t, apierrors.IsForbidden(c.Delete(ctx, other)), "delete of another ConfigMap is forbidden")
}
