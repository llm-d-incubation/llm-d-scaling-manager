package registry

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
)

// workloadReader is a client.Reader over metadata-only workloads, keyed by
// list kind. It honours the namespace and label selector, as the API server
// does, and counts the lists it serves.
type workloadReader struct {
	objs  map[string][]metav1.PartialObjectMetadata
	errs  map[string]error
	lists []string
}

func (r *workloadReader) Get(context.Context, types.NamespacedName, client.Object, ...client.GetOption) error {
	return errors.New("Get is not used")
}

func (r *workloadReader) List(_ context.Context, list client.ObjectList, opts ...client.ListOption) error {
	pl, ok := list.(*metav1.PartialObjectMetadataList)
	if !ok {
		return errors.New("WorkloadSource must list metadata only")
	}
	kind := pl.GroupVersionKind().Kind
	r.lists = append(r.lists, kind)
	if err := r.errs[kind]; err != nil {
		return err
	}
	o := &client.ListOptions{}
	o.ApplyOptions(opts)
	if o.LabelSelector == nil || o.LabelSelector.String() != ObserveLabel+"=true" {
		return errors.New("WorkloadSource must select by " + ObserveLabel + "=true, got " + o.LabelSelector.String())
	}
	for _, w := range r.objs[kind] {
		if o.Namespace != "" && w.Namespace != o.Namespace {
			continue
		}
		if !o.LabelSelector.Matches(labels.Set(w.Labels)) {
			continue
		}
		pl.Items = append(pl.Items, w)
	}
	return nil
}

func workload(ns, name string, labels, annotations map[string]string) metav1.PartialObjectMetadata {
	return metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{
		Namespace: ns, Name: name, Labels: labels, Annotations: annotations}}
}

var observed = map[string]string{ObserveLabel: "true", "app": "llm"}

func TestWorkloadSource_RegistersLabelledWorkloads(t *testing.T) {
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList": {
			workload("lab", "llama-decode", observed, map[string]string{
				ModelIDAnnotation: "meta/llama", ScalingPolicyAnnotation: "batch",
				MinReplicasAnnotation: "2", MaxReplicasAnnotation: "6"}),
			workload("lab", "unlabelled", map[string]string{"app": "llm"}, map[string]string{ModelIDAnnotation: "x/y"}),
			workload("other", "elsewhere", observed, map[string]string{ModelIDAnnotation: "x/y"}),
		},
		"LeaderWorkerSetList": {
			workload("lab", "glm", observed, map[string]string{ModelIDAnnotation: "z/glm"}),
		},
	}}
	reg := New(0)
	s := &WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"}, LeaderWorkerSets: true}
	s.Pass(context.Background())

	snap := reg.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("registered %d entries, want 2 (the labelled ones in lab): %+v", len(snap), snap)
	}
	glm, llama := snap[0], snap[1]
	if llama.Name != "llama-decode" || glm.Name != "glm" {
		t.Fatalf("entries %q, %q; want glm, llama-decode", glm.Name, llama.Name)
	}
	if llama.Metadata[ModelIDKey] != "meta/llama" || llama.Metadata[ScalingPolicyKey] != "batch" ||
		llama.Metadata[SourceKey] != SourceWorkloadLabel {
		t.Errorf("llama metadata = %v", llama.Metadata)
	}
	tg := llama.Target
	if tg.Kind != constants.DeploymentKind || tg.APIVersion != constants.DeploymentAPIVersion || tg.Name != "llama-decode" ||
		*tg.MinReplicas != 2 || *tg.MaxReplicas != 6 || tg.Labels["app"] != "llm" || llama.TargetAt.IsZero() {
		t.Errorf("llama target = %+v", tg)
	}
	if glm.Target.Kind != constants.LeaderWorkerSetKind || glm.Target.APIVersion != constants.LeaderWorkerSetAPIVersion ||
		*glm.Target.MinReplicas != DefaultMinReplicas || *glm.Target.MaxReplicas != DefaultMaxReplicas {
		t.Errorf("glm target = %+v, want an LWS with the default bounds", glm.Target)
	}
	if _, ok := glm.Metadata[ScalingPolicyKey]; ok {
		t.Errorf("glm names no tier, metadata = %v", glm.Metadata)
	}
	parsed, err := ParseMeta(llama.Metadata)
	if err != nil || parsed.ModelID != "meta/llama" || parsed.ScalingPolicy != "batch" {
		t.Errorf("ParseMeta = %+v, %v: the engines must read the entry as a trigger's", parsed, err)
	}
}

func TestWorkloadSource_LWSOnlyWhenServed(t *testing.T) {
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"LeaderWorkerSetList": {workload("lab", "glm", observed, map[string]string{ModelIDAnnotation: "z/glm"})},
	}}
	reg := New(0)
	(&WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"}}).Pass(context.Background())
	if reg.Len() != 0 || len(r.lists) != 1 || r.lists[0] != "DeploymentList" {
		t.Errorf("without LeaderWorkerSets: %d entries, lists %v; want none and Deployments only", reg.Len(), r.lists)
	}
	// An LWS CRD that is not served lists nothing, and is no failure.
	r.errs = map[string]error{"LeaderWorkerSetList": &meta.NoKindMatchError{
		GroupKind: schema.GroupKind{Group: "leaderworkerset.x-k8s.io", Kind: "LeaderWorkerSet"}}}
	r.objs["DeploymentList"] = []metav1.PartialObjectMetadata{workload("lab", "d", observed, map[string]string{ModelIDAnnotation: "a/b"})}
	(&WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"}, LeaderWorkerSets: true}).Pass(context.Background())
	if _, ok := reg.Get("lab", "d"); !ok {
		t.Error("a missing LWS CRD must not stop the Deployments from registering")
	}
}

func TestWorkloadSource_RefusesUnusableAnnotations(t *testing.T) {
	cases := map[string]map[string]string{
		"no model":          {},
		"min not a number":  {ModelIDAnnotation: "a/b", MinReplicasAnnotation: "one"},
		"negative min":      {ModelIDAnnotation: "a/b", MinReplicasAnnotation: "-1"},
		"max of zero":       {ModelIDAnnotation: "a/b", MaxReplicasAnnotation: "0"},
		"min above the max": {ModelIDAnnotation: "a/b", MinReplicasAnnotation: "4", MaxReplicasAnnotation: "3"},
	}
	for name, ann := range cases {
		t.Run(name, func(t *testing.T) {
			r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
				"DeploymentList": {workload("lab", "d", observed, ann)}}}
			reg := New(0)
			s := &WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"}}
			s.Pass(context.Background())
			if reg.Len() != 0 {
				t.Errorf("registered %v", reg.Snapshot())
			}
			if s.problems[key("lab", "d")] == "" {
				t.Error("the problem was not recorded, so it is never reported")
			}
		})
	}
}

func TestWorkloadSource_ForgetsWhatIsNoLongerListed(t *testing.T) {
	ann := map[string]string{ModelIDAnnotation: "a/b"}
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList": {workload("lab", "a", observed, ann), workload("lab", "b", observed, ann), workload("team", "c", observed, ann)},
	}}
	reg := New(0)
	// A KEDA entry in the same namespace is not this source's to forget.
	reg.Observe("lab", "so-from-keda", map[string]string{ModelIDKey: "k/k"})
	s := &WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab", "team"}}
	s.Pass(context.Background())
	if reg.Len() != 4 {
		t.Fatalf("%d entries after the first pass, want 4", reg.Len())
	}

	// b unlabelled, a's model annotation removed: both go; c and the KEDA
	// entry stay.
	r.objs["DeploymentList"] = []metav1.PartialObjectMetadata{
		workload("lab", "a", observed, map[string]string{}),
		workload("lab", "b", map[string]string{}, ann),
		workload("team", "c", observed, ann),
	}
	s.Pass(context.Background())
	for _, gone := range []string{"a", "b"} {
		if _, ok := reg.Get("lab", gone); ok {
			t.Errorf("lab/%s is still registered", gone)
		}
	}
	if _, ok := reg.Get("team", "c"); !ok {
		t.Error("team/c was forgotten")
	}
	if _, ok := reg.Get("lab", "so-from-keda"); !ok {
		t.Error("a KEDA entry was forgotten by the workload source")
	}

	// A failed list keeps what the namespace had.
	r.objs["DeploymentList"] = nil
	r.errs = map[string]error{"DeploymentList": apierrors.NewForbidden(
		schema.GroupResource{Group: "apps", Resource: "deployments"}, "", errors.New("no list"))}
	s.Pass(context.Background())
	if _, ok := reg.Get("team", "c"); !ok {
		t.Error("a failed list forgot team/c")
	}
	// The next successful list that does not show it forgets it.
	r.errs = nil
	s.Pass(context.Background())
	if _, ok := reg.Get("team", "c"); ok {
		t.Error("team/c is still registered after a list without it")
	}
}

func TestWorkloadSource_AllNamespacesAndNamespacesFunc(t *testing.T) {
	ann := map[string]string{ModelIDAnnotation: "a/b"}
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList": {workload("lab", "a", observed, ann), workload("team", "c", observed, ann)},
	}}
	reg := New(0)
	(&WorkloadSource{Reader: r, Registry: reg, AllNamespaces: true}).Pass(context.Background())
	if reg.Len() != 2 {
		t.Errorf("AllNamespaces registered %d, want 2", reg.Len())
	}

	reg = New(0)
	(&WorkloadSource{Reader: r, Registry: reg, AllNamespaces: true,
		NamespacesFunc: func(context.Context) ([]string, error) { return []string{"team"}, nil }}).Pass(context.Background())
	if _, ok := reg.Get("team", "c"); !ok || reg.Len() != 1 {
		t.Errorf("NamespacesFunc must replace AllNamespaces: %v", reg.Snapshot())
	}

	reg = New(0)
	(&WorkloadSource{Reader: r, Registry: reg,
		NamespacesFunc: func(context.Context) ([]string, error) { return nil, errors.New("down") }}).Pass(context.Background())
	if reg.Len() != 0 {
		t.Errorf("a failed NamespacesFunc must skip the pass: %v", reg.Snapshot())
	}
}

// TestWorkloadEntriesAreNotEnriched: the Enricher reads ScaledObjects; a
// workload-label entry has none, and a NotFound would forget it.
func TestWorkloadEntriesAreNotEnriched(t *testing.T) {
	reg := New(0)
	reg.Observe("lab", "d", map[string]string{ModelIDKey: "a/b", SourceKey: SourceWorkloadLabel})
	e := NewEnricher(notFoundReader{}, reg, 0)
	e.Refresh(context.Background())
	if _, ok := reg.Get("lab", "d"); !ok {
		t.Error("the enricher forgot a workload-label entry")
	}
}

// notFoundReader answers every Get NotFound, as for a ScaledObject that
// does not exist.
type notFoundReader struct{ client.Reader }

func (notFoundReader) Get(context.Context, types.NamespacedName, client.Object, ...client.GetOption) error {
	return apierrors.NewNotFound(schema.GroupResource{Group: "keda.sh", Resource: "scaledobjects"}, "d")
}
