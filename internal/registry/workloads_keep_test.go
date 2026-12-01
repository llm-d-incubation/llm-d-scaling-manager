package registry

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeClock is a settable clock shared by the registry and the source.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

// TestWorkloadSource_FailedListKeepsPastTheTTL: a list that keeps failing
// keeps the entries live past the registry TTL, up to
// WorkloadKeepOnListFailure after their last successful list; then they
// expire at the TTL. Negative control: without the refresh (the parent
// commit), the entry is gone one TTL after the last good list.
func TestWorkloadSource_FailedListKeepsPastTheTTL(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	reg := New(0)
	reg.now = clk.now
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList": {workload("lab", "a", observed, map[string]string{ModelIDAnnotation: "a/b"})},
	}}
	s := &WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"}, now: clk.now}
	s.Pass(context.Background())

	r.errs = map[string]error{"DeploymentList": apierrors.NewForbidden(
		schema.GroupResource{Group: "apps", Resource: "deployments"}, "", errors.New("no list"))}
	step := DefaultWorkloadInterval
	for elapsed := step; elapsed <= WorkloadKeepOnListFailure; elapsed += step {
		clk.t = clk.t.Add(step)
		s.Pass(context.Background())
		if _, ok := reg.Get("lab", "a"); !ok {
			t.Fatalf("lab/a dropped %s into a failing list, inside WorkloadKeepOnListFailure (%s); registry TTL %s",
				elapsed, WorkloadKeepOnListFailure, reg.TTL())
		}
	}
	// Past the bound, the source stops refreshing it: it lives one more TTL.
	clk.t = clk.t.Add(step)
	s.Pass(context.Background())
	if !s.released[key("lab", "a")] {
		t.Error("the entry past WorkloadKeepOnListFailure was not released")
	}
	clk.t = clk.t.Add(reg.TTL() + time.Second)
	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "a"); ok {
		t.Errorf("lab/a still live %s after its last successful list, past the bound plus the TTL",
			WorkloadKeepOnListFailure+reg.TTL()+step)
	}

	// A good list registers it again and keeps it again.
	r.errs = nil
	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "a"); !ok || s.released[key("lab", "a")] {
		t.Error("a successful list must register the workload again and reset the bound")
	}
}

// TestRegistryTouch refreshes a live entry only: an expired one is not
// revived, and the target read is kept.
func TestRegistryTouch(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	reg := New(time.Minute)
	reg.now = clk.now
	reg.Observe("ns", "a", map[string]string{ModelIDKey: "m"})
	reg.SetTarget("ns", "a", Target{Name: "d"})
	clk.t = clk.t.Add(50 * time.Second)
	if !reg.Touch("ns", "a") {
		t.Fatal("Touch on a live entry = false")
	}
	clk.t = clk.t.Add(50 * time.Second)
	if e, ok := reg.Get("ns", "a"); !ok || e.Target.Name != "d" || e.TargetAt.IsZero() {
		t.Errorf("after Touch: %+v, %v; want live with its target", e, ok)
	}
	clk.t = clk.t.Add(2 * time.Minute)
	if reg.Touch("ns", "a") {
		t.Error("Touch revived an expired entry")
	}
	if reg.Touch("ns", "unknown") {
		t.Error("Touch on an unknown entry = true")
	}
}

// TestWorkloadSource_SameNameTwoKinds: a Deployment and a LeaderWorkerSet of
// one name in one namespace share a registry key; the Deployment is
// registered, the LeaderWorkerSet reported, not written over it.
func TestWorkloadSource_SameNameTwoKinds(t *testing.T) {
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList":      {workload("lab", "m", observed, map[string]string{ModelIDAnnotation: "a/dep"})},
		"LeaderWorkerSetList": {workload("lab", "m", observed, map[string]string{ModelIDAnnotation: "a/lws"})},
	}}
	reg := New(0)
	s := &WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"}, LeaderWorkerSets: true}
	s.Pass(context.Background())
	e, ok := reg.Get("lab", "m")
	if !ok || e.Target.Kind != "Deployment" || e.Metadata[ModelIDKey] != "a/dep" {
		t.Fatalf("entry %+v, %v; want the Deployment", e, ok)
	}
	if s.problems[key("lab", "m")+"#LeaderWorkerSet"] == "" {
		t.Error("the LeaderWorkerSet's collision was not recorded, so it is never reported")
	}
	// The LeaderWorkerSet alone: it registers, and the collision is gone.
	r.objs["DeploymentList"] = nil
	s.Pass(context.Background())
	s.Pass(context.Background())
	if e, _ := reg.Get("lab", "m"); e.Target.Kind != "LeaderWorkerSet" {
		t.Errorf("entry kind %q, want LeaderWorkerSet once the Deployment is gone", e.Target.Kind)
	}
	if _, left := s.problems[key("lab", "m")+"#LeaderWorkerSet"]; left {
		t.Error("the collision is still recorded")
	}
}

// TestWorkloadSource_ForgetsOutOfScope: an entry whose namespace the source
// no longer scans (NamespacesFunc) or no longer manages (Manages) is
// forgotten on the next pass, not left to the registry TTL; the KEDA entry
// beside it is not this source's.
func TestWorkloadSource_ForgetsOutOfScope(t *testing.T) {
	ann := map[string]string{ModelIDAnnotation: "a/b"}
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList": {workload("lab", "a", observed, ann), workload("team", "c", observed, ann), workload("ops", "o", observed, ann)},
	}}
	reg := New(0)
	reg.Observe("team", "so-from-keda", map[string]string{ModelIDKey: "k/k"})
	scan := []string{"lab", "team", "ops"}
	managed := map[string]bool{"lab": true, "team": true, "ops": true}
	s := &WorkloadSource{Reader: r, Registry: reg,
		NamespacesFunc: func(context.Context) ([]string, error) { return scan, nil },
		Manages:        func(ns string) bool { return managed[ns] }}
	s.Pass(context.Background())
	if reg.Len() != 4 {
		t.Fatalf("%d entries, want 4", reg.Len())
	}
	scan = []string{"lab", "ops"}
	managed["ops"] = false
	s.Pass(context.Background())
	snap := reg.Snapshot()
	names := make([]string, 0, len(snap))
	for _, e := range snap {
		names = append(names, e.Namespace+"/"+e.Name)
	}
	if want := []string{"lab/a", "team/so-from-keda"}; !slices.Equal(names, want) {
		t.Errorf("entries %v, want %v", names, want)
	}
	if len(s.owned) != 1 {
		t.Errorf("owned %v, want lab/a only", s.owned)
	}
}
