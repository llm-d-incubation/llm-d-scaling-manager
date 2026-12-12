package whatifsource

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/common/model"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	lwsv1 "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/annotations"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/locator"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/variantmeta"
)

// The fleet at one step: which variant each Pod is, its role, and what
// kube-state-metrics says of it (readiness, Ready time, start, revision,
// GPUs, node). A kubeconfig sees today's Pods, and a past window's are
// gone, so all of it is read from kube-state-metrics in the same
// Prometheus, or from --role-of.
//
// The collector reads a Pod through two seams, and the fleet is both: its
// PodLocator (the variant a Pod is, its labels) and the uncached reader it
// lists the namespace's Pods with (readiness, Ready time, start, revision).
// Without kube-state-metrics there is no reader, and the collector takes
// every Pod as Ready and present, as it does when it cannot list Pods.

// The kube-state-metrics series a capture reads, each in the namespace
// (%[1]s) but the node labels. kube_pod_labels carries label_* only for the
// keys --metric-labels-allowlist names.
const (
	ksmPodLabels      = `kube_pod_labels{namespace="%[1]s"}`
	ksmPodOwner       = `kube_pod_owner{namespace="%[1]s"}`
	ksmReplicaSetOwn  = `kube_replicaset_owner{namespace="%[1]s"}`
	ksmPodRunning     = `kube_pod_status_phase{namespace="%[1]s",phase="Running"}`
	ksmPodReady       = `kube_pod_status_ready{namespace="%[1]s",condition="true"}`
	ksmPodReadyTime   = `kube_pod_status_ready_time{namespace="%[1]s"}`
	ksmPodCreated     = `kube_pod_created{namespace="%[1]s"}`
	ksmPodStarted     = `kube_pod_start_time{namespace="%[1]s"}`
	ksmPodDeleted     = `kube_pod_deletion_timestamp{namespace="%[1]s"}`
	ksmPodGPUs        = `sum by (pod) (kube_pod_container_resource_requests{namespace="%[1]s",resource="nvidia_com_gpu"})`
	ksmPodNode        = `kube_pod_info{namespace="%[1]s"}`
	ksmNodeLabels     = `kube_node_labels`
	ksmDeployReplicas = `kube_deployment_spec_replicas{namespace="%[1]s"}`
	// The image each container runs, and the Deployments' annotations:
	// annotation_* only for the keys --metric-annotations-allowlist names.
	ksmPodContainers    = `kube_pod_container_info{namespace="%[1]s"}`
	ksmDeployAnnotation = `kube_deployment_annotations{namespace="%[1]s"}`
	// The HPAs KEDA makes of the ScaledObjects: the scale target each
	// scales, and the ScaledObject each is part of (label_* only for the
	// keys --metric-labels-allowlist names). The capture reads them to put
	// the controller's figures on the variants (scalerTargetsOf).
	ksmHPAInfo   = `kube_horizontalpodautoscaler_info{namespace="%[1]s"}`
	ksmHPALabels = `kube_horizontalpodautoscaler_labels{namespace="%[1]s"}`
	// The HPAs' replica bounds, which KEDA copies from the ScaledObject's
	// minReplicaCount and maxReplicaCount: the floor and ceiling the
	// controller applied to the variant (setReplicaBounds).
	ksmHPAMinReplicas = `kube_horizontalpodautoscaler_spec_min_replicas{namespace="%[1]s"}`
	ksmHPAMaxReplicas = `kube_horizontalpodautoscaler_spec_max_replicas{namespace="%[1]s"}`
)

// KSM is the kube-state-metrics queries a capture of one namespace asks.
type KSM struct {
	PodLabels, PodOwner, ReplicaSetOwner, PodRunning, PodReady, PodReadyTime string
	PodCreated, PodStarted, PodDeleted, PodGPUs, PodNode, NodeLabels         string
	DeploymentReplicas, PodContainers, DeploymentAnnotations                 string
	HPAInfo, HPALabels, HPAMinReplicas, HPAMaxReplicas                       string
}

// KSMQueries is the kube-state-metrics queries a capture of namespace
// asks.
func KSMQueries(namespace string) KSM {
	ns := source.EscapePromQLValue(namespace)
	in := func(q string) string { return fmt.Sprintf(q, ns) }
	return KSM{
		PodLabels: in(ksmPodLabels), PodOwner: in(ksmPodOwner), ReplicaSetOwner: in(ksmReplicaSetOwn),
		PodRunning: in(ksmPodRunning), PodReady: in(ksmPodReady), PodReadyTime: in(ksmPodReadyTime),
		PodCreated: in(ksmPodCreated), PodStarted: in(ksmPodStarted), PodDeleted: in(ksmPodDeleted),
		PodGPUs: in(ksmPodGPUs), PodNode: in(ksmPodNode), NodeLabels: ksmNodeLabels,
		DeploymentReplicas: in(ksmDeployReplicas), PodContainers: in(ksmPodContainers),
		DeploymentAnnotations: in(ksmDeployAnnotation),
		HPAInfo:               in(ksmHPAInfo), HPALabels: in(ksmHPALabels),
		HPAMinReplicas: in(ksmHPAMinReplicas), HPAMaxReplicas: in(ksmHPAMaxReplicas),
	}
}

// acceleratorNodeLabel is the node label the accelerator is read from, as
// the engine reads it from a scale target's nodeSelector, and
// acceleratorMemoryNodeLabel the one its memory is read from, in MiB a GPU,
// as the GPU inventory reads it: both are constants.VendorResources' NVIDIA
// entry, which NVIDIA GPU Feature Discovery writes, so the capture and the
// inventory cannot read different labels.
var (
	acceleratorNodeLabel       = nvidiaGPU.ProductLabel
	acceleratorMemoryNodeLabel = nvidiaGPU.MemoryLabel
)

// nvidiaGPU is constants.VendorResources' NVIDIA entry.
var nvidiaGPU = vendorGPU("NVIDIA")

// vendorGPU is constants.VendorResources' entry for vendor. The table is the
// code's own, so a vendor missing from it is a programming error.
func vendorGPU(vendor string) constants.GpuInfo {
	for _, g := range constants.VendorResources {
		if g.Vendor == vendor {
			return g
		}
	}
	panic("whatifsource: constants.VendorResources has no " + vendor + " entry")
}

// pod is one Pod at one step.
type pod struct {
	name string
	// ksm is whether kube-state-metrics listed the Pod at this step.
	ksm bool
	// labels is its kube_pod_labels label_* labels, nil when none are
	// exported.
	labels map[string]string
	// variant and role are what the role map makes it, variant "" for none,
	// and inferred whether that came from its name alone.
	variant, role string
	inferred      bool
	// overlap is every --role-of that picked it; more than one is refused
	// (ErrRoleOverlap).
	overlap []string
	// ownerKind is the kind kube-state-metrics says owns it, and deployment
	// the Deployment behind its ReplicaSet, "" for none.
	ownerKind, deployment string
	// images is the image of each of its containers, sorted.
	images []string

	running, ready, deleting bool
	created, started, since  time.Time
	revision                 string
	gpus                     int
	node                     string
}

// group is the LeaderWorkerSet group p runs in, "<set>/<index>" as the
// collector keys it, or "" outside one or where kube-state-metrics does not
// export the set-name and group-index labels.
func (p *pod) group() string {
	set, idx := p.labels[ksmLabelName(lwsv1.SetNameLabelKey)], p.labels[ksmLabelName(lwsv1.GroupIndexLabelKey)]
	if set == "" || idx == "" {
		return ""
	}
	return set + "/" + idx
}

// replicaKey is the replica p is part of: its LeaderWorkerSet group, else
// the Pod itself.
func (p *pod) replicaKey() string {
	if g := p.group(); g != "" {
		return g
	}
	return p.name
}

// fleet is the fleet at one step.
type fleet struct {
	namespace string
	ksm       bool
	roleOf    []RoleOf
	// pods is the Pods kube-state-metrics listed, by name; empty without it.
	pods map[string]*pod
	// named is the Pods only a series named, attributed on first use.
	named map[string]*pod
	// replicas is each Deployment's spec replicas, and nodeAccel each
	// node's accelerator.
	replicas  map[string]int
	nodeAccel map[string]string
	// nodeAccelMiB is each node's GPU memory in MiB (acceleratorMemoryNodeLabel).
	nodeAccelMiB map[string]int
	// modelConfig is the scaling-manager.llmd.ai/model-config annotation of
	// each Deployment that kube-state-metrics exports it for: the served
	// model's config.json, as the controller reads it from the scale target.
	modelConfig map[string]string
	// vllmVersion is the scaling-manager.llmd.ai/vllm-version annotation of
	// each Deployment that kube-state-metrics exports it for.
	vllmVersion map[string]string
	// groupGPUs is the GPUs every Pod of each LeaderWorkerSet group
	// requests, summed (pod.group).
	groupGPUs map[string]int
}

// replicaGPUs is the GPUs of the replica p is part of: its group's, summed
// over every Pod kube-state-metrics lists in it, else its own. Summed over
// every Pod, not the engine Pods only: under Ray the workers report nothing
// and still hold the group's GPUs.
func (f *fleet) replicaGPUs(p *pod) int {
	if g := p.group(); g != "" {
		return f.groupGPUs[g]
	}
	return p.gpus
}

// ksmCarry is how far back a Pod's kube-state-metrics series is carried
// over a step that does not hold it: a minute, one scrape at the intervals
// kube-state-metrics is commonly scraped at, so a missed scrape is bridged
// and a Pod gone for longer is gone.
const ksmCarry = time.Minute

// fleetAt reads the fleet at the step api is set to.
func fleetAt(ctx context.Context, api *windowAPI, namespace string, ksm bool, roleOf []RoleOf) (*fleet, error) {
	f := &fleet{namespace: namespace, ksm: ksm, roleOf: roleOf, pods: map[string]*pod{},
		named: map[string]*pod{}, replicas: map[string]int{}, nodeAccel: map[string]string{}, nodeAccelMiB: map[string]int{},
		modelConfig: map[string]string{},
		vllmVersion: map[string]string{}, groupGPUs: map[string]int{}}
	if !ksm {
		return f, nil
	}
	k := KSMQueries(namespace)
	var err error
	ask := func(q string) model.Vector {
		if err != nil {
			return nil
		}
		v, _, _, qerr := api.Query(ctx, q, time.Time{})
		if qerr != nil {
			err = fmt.Errorf("kube-state-metrics: %w", qerr)
			return nil
		}
		vec, _ := v.(model.Vector)
		return vec
	}
	// A Pod's series are read carried over a missed scrape (ksmCarry): a
	// sample absent at one step is its last within reach, never a 0. Read
	// at the step alone, a worker whose Ready sample one scrape missed read
	// not Ready, and its whole group not serving, and one whose labels it
	// missed fell out of its group: the serving count moved by a group at a
	// time on a fleet that never changed. A Ready that reads 0 at the step
	// is still not Ready.
	carried := func(q string) model.Vector {
		if err != nil {
			return nil
		}
		vec, qerr := api.queryCarried(ctx, q, ksmCarry)
		if qerr != nil {
			err = fmt.Errorf("kube-state-metrics: %w", qerr)
			return nil
		}
		return vec
	}
	labelsV, ownerV, rsV := carried(k.PodLabels), carried(k.PodOwner), ask(k.ReplicaSetOwner)
	runningV, readyV, readyTimeV := carried(k.PodRunning), carried(k.PodReady), carried(k.PodReadyTime)
	createdV, startedV, deletedV := carried(k.PodCreated), carried(k.PodStarted), carried(k.PodDeleted)
	gpusV, nodeV, nodeLabelsV, replicasV := carried(k.PodGPUs), carried(k.PodNode), ask(k.NodeLabels), ask(k.DeploymentReplicas)
	containersV, annotationsV := ask(k.PodContainers), ask(k.DeploymentAnnotations)
	if err != nil {
		return nil, err
	}

	get := func(name string) *pod {
		p := f.pods[name]
		if p == nil {
			p = &pod{name: name, ksm: true}
			f.pods[name] = p
		}
		return p
	}
	// The Pods: kube_pod_info lists every Pod kube-state-metrics knows.
	for _, s := range nodeV {
		if name := string(s.Metric["pod"]); name != "" {
			get(name).node = string(s.Metric["node"])
		}
	}
	for _, s := range labelsV {
		name := string(s.Metric["pod"])
		if name == "" {
			continue
		}
		p := get(name)
		for k, v := range s.Metric {
			if strings.HasPrefix(string(k), "label_") {
				if p.labels == nil {
					p.labels = map[string]string{}
				}
				p.labels[string(k)] = string(v)
			}
		}
	}
	rsOwner := map[string]string{}
	for _, s := range rsV {
		if s.Metric["owner_kind"] == "Deployment" {
			rsOwner[string(s.Metric["replicaset"])] = string(s.Metric["owner_name"])
		}
	}
	owner := map[string]string{}
	for _, s := range ownerV {
		name := string(s.Metric["pod"])
		if name == "" || f.pods[name] == nil {
			continue
		}
		f.pods[name].ownerKind = string(s.Metric["owner_kind"])
		if s.Metric["owner_kind"] != "ReplicaSet" {
			continue
		}
		rs := string(s.Metric["owner_name"])
		if d := rsOwner[rs]; d != "" {
			owner[name] = d
			f.pods[name].deployment = d
			// A Deployment's ReplicaSet is named <deployment>-<pod-template-hash>.
			f.pods[name].revision = strings.TrimPrefix(rs, d+"-")
		}
	}
	each := func(v model.Vector, set func(p *pod, value float64)) {
		for _, s := range v {
			if p := f.pods[string(s.Metric["pod"])]; p != nil && finite(float64(s.Value)) {
				set(p, float64(s.Value))
			}
		}
	}
	each(runningV, func(p *pod, v float64) { p.running = v == 1 })
	each(readyV, func(p *pod, v float64) { p.ready = v == 1 })
	each(readyTimeV, func(p *pod, v float64) { p.since = unixTime(v) })
	each(createdV, func(p *pod, v float64) { p.created = unixTime(v) })
	each(startedV, func(p *pod, v float64) { p.started = unixTime(v) })
	each(deletedV, func(p *pod, v float64) { p.deleting = v > 0 })
	each(gpusV, func(p *pod, v float64) { p.gpus = int(math.Round(v)) })
	for _, p := range f.pods {
		if g := p.group(); g != "" && !p.deleting {
			f.groupGPUs[g] += p.gpus
		}
	}
	gpuLabel := model.LabelName(ksmLabelName(acceleratorNodeLabel))
	memLabel := model.LabelName(ksmLabelName(acceleratorMemoryNodeLabel))
	for _, s := range nodeLabelsV {
		if accel := string(s.Metric[gpuLabel]); accel != "" {
			f.nodeAccel[string(s.Metric["node"])] = accel
		}
		if mib, err := strconv.Atoi(string(s.Metric[memLabel])); err == nil && mib > 0 {
			f.nodeAccelMiB[string(s.Metric["node"])] = mib
		}
	}
	for _, s := range replicasV {
		if d := string(s.Metric["deployment"]); d != "" && finite(float64(s.Value)) {
			f.replicas[d] = int(math.Round(float64(s.Value)))
		}
	}
	for _, s := range containersV {
		p := f.pods[string(s.Metric["pod"])]
		// image_spec is the image the spec names; image, which older
		// kube-state-metrics export alone, the one the runtime reports.
		image := string(s.Metric["image_spec"])
		if image == "" {
			image = string(s.Metric["image"])
		}
		if p != nil && image != "" && !slices.Contains(p.images, image) {
			p.images = append(p.images, image)
			slices.Sort(p.images)
		}
	}
	versionLabel := model.LabelName(ksmAnnotationName(annotations.VLLMVersion))
	configLabel := model.LabelName(ksmAnnotationName(annotations.ModelConfig))
	for _, s := range annotationsV {
		if d, v := string(s.Metric["deployment"]), string(s.Metric[versionLabel]); d != "" && v != "" {
			f.vllmVersion[d] = v
		}
		if d, v := string(s.Metric["deployment"]), string(s.Metric[configLabel]); d != "" && v != "" {
			f.modelConfig[d] = v
		}
	}
	for name, p := range f.pods {
		f.attribute(p, owner[name])
	}
	for _, name := range slices.Sorted(maps.Keys(f.pods)) {
		if p := f.pods[name]; len(p.overlap) > 1 {
			return nil, overlapErr(p)
		}
	}
	return f, nil
}

// overlapErr is a Pod more than one --role-of picked.
func overlapErr(p *pod) error {
	return fmt.Errorf("%w: Pod %s is picked by %s; narrow the selectors so each Pod has one",
		ErrRoleOverlap, p.name, strings.Join(p.overlap, " and "))
}

// inGroup reports whether kube-state-metrics shows p in a multi-Pod group:
// a LeaderWorkerSet's labels, where they are exported, or a StatefulSet
// owner, which is how a LeaderWorkerSet runs its groups.
func (p *pod) inGroup() bool {
	if p.ownerKind == "StatefulSet" || p.ownerKind == "LeaderWorkerSet" {
		return true
	}
	for _, k := range []string{lwsv1.WorkerIndexLabelKey, lwsv1.SetNameLabelKey} {
		if _, ok := p.labels[ksmLabelName(k)]; ok {
			return true
		}
	}
	return false
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// unixTime is a kube-state-metrics timestamp series' value, in seconds.
func unixTime(v float64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	sec, frac := math.Modf(v)
	return time.Unix(int64(sec), int64(math.Round(frac*1e9))).UTC()
}

// attribute sets p's variant and role: the --role-of that picks it, else
// the workload kube-state-metrics shows it in, named as the controller names
// the scale target (workloadOf). Every --role-of that picks it is noted in
// p.overlap; more than one is refused by the caller.
func (f *fleet) attribute(p *pod, deployment string) {
	for _, r := range f.roleOf {
		if ok, inferred := r.matches(p.name, p.labels); ok {
			if len(p.overlap) == 0 {
				p.variant, p.role, p.inferred = r.Variant, r.Role, inferred
			}
			p.overlap = append(p.overlap, r.String())
		}
	}
	if len(f.roleOf) > 0 {
		return
	}
	p.variant, p.role = workloadOf(p, deployment)
}

// workloadOf is the variant and role of a Pod kube-state-metrics shows, as
// the controller resolves its scale target (locator.resolveScaleTarget):
//
//   - a Deployment's Pod is the Deployment;
//   - a DisaggregatedSet's Pod is the role's scaler, <set>-<role>, named
//     from its disaggregatedset.x-k8s.io/name and /role labels (not for a
//     subrole, which the controller does not resolve either);
//   - a LeaderWorkerSet's Pod is the LWS, from its
//     leaderworkerset.sigs.k8s.io/name label.
//
// The role is the llm-d.ai/role label, else the DisaggregatedSet's role.
// Variant "" for a Pod in none of them.
func workloadOf(p *pod, deployment string) (variant, role string) {
	role = p.labels[ksmLabelName(variantmeta.RoleLabel)]
	dsRole := p.labels[ksmLabelName(constants.DisaggregatedSetRoleLabelKey)]
	if role == "" {
		role = dsRole
	}
	switch set := p.labels[ksmLabelName(constants.DisaggregatedSetNameLabelKey)]; {
	case deployment != "":
		return deployment, role
	case set != "" && dsRole != "" && p.labels[ksmLabelName(constants.DisaggregatedSetSubRoleLabelKey)] == "":
		return set + "-" + dsRole, role
	case p.labels[ksmLabelName(lwsv1.SetNameLabelKey)] != "":
		return p.labels[ksmLabelName(lwsv1.SetNameLabelKey)], role
	}
	return "", role
}

// lookup is the Pod named name: kube-state-metrics' when it listed it, else
// one attributed from the role map alone.
func (f *fleet) lookup(name string) *pod {
	if p := f.pods[name]; p != nil {
		return p
	}
	if f.ksm && len(f.pods) > 0 {
		// kube-state-metrics lists the namespace's Pods; one it does not
		// list is gone, and the collector drops its series (podIsGone).
		// At a step where it lists none, its series are missing, not the
		// Pods: they are attributed by --role-of alone, and read as Ready
		// (List).
		return nil
	}
	p := f.named[name]
	if p == nil {
		p = &pod{name: name}
		f.attribute(p, "")
		f.named[name] = p
	}
	return p
}

// Locate implements locator.PodLocator: the variant the role map makes the
// Pod, as the scaler the engine names a variant by.
func (f *fleet) Locate(_ context.Context, namespace, podName string) (*locator.ManagedScaler, error) {
	p := f.lookup(podName)
	if p == nil || p.variant == "" {
		return nil, nil
	}
	return &locator.ManagedScaler{Namespace: namespace, Name: p.variant}, nil
}

// ResolveScaleTarget implements locator.PodLocator; the collector does not
// call it, and a capture has no scale target to resolve.
func (f *fleet) ResolveScaleTarget(context.Context, string, string) (autoscalingv2.CrossVersionObjectReference, bool, error) {
	return autoscalingv2.CrossVersionObjectReference{}, false, nil
}

// readLabels are the Pod labels the collector reads (GetPodLabels): the LWS
// set, group and worker index it merges a group's engines by, and the FMA
// component and pairing.
var readLabels = []string{lwsv1.SetNameLabelKey, lwsv1.GroupIndexLabelKey, lwsv1.WorkerIndexLabelKey,
	constants.ComponentLabelKey, constants.DualPodsPairLabelKey, variantmeta.RoleLabel}

// GetPodLabels implements locator.PodLocator: the labels the collector reads,
// where kube-state-metrics exports them; nil otherwise.
func (f *fleet) GetPodLabels(_ context.Context, _, podName string) map[string]string {
	p := f.lookup(podName)
	if p == nil || len(p.labels) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, k := range readLabels {
		if v, ok := p.labels[ksmLabelName(k)]; ok {
			out[k] = v
		}
	}
	return out
}

// errNoPods is a step at which kube-state-metrics lists no Pod: its series
// are missing, not the Pods, and the collector fails open on a listing it
// cannot read.
var errNoPods = errors.New("whatifsource: kube-state-metrics lists no Pod in the namespace at this step")

// List implements client.Reader for a PodList of the namespace: the Pods
// kube-state-metrics listed at this step, as the collector reads them.
func (f *fleet) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	pods, ok := list.(*corev1.PodList)
	if !ok {
		return fmt.Errorf("whatifsource: a capture lists Pods only, not %T", list)
	}
	if len(f.pods) == 0 {
		return errNoPods
	}
	pods.Items = pods.Items[:0]
	for _, p := range f.pods {
		pods.Items = append(pods.Items, p.object(f.namespace))
	}
	return nil
}

// Get implements client.Reader: nothing is read one object at a time.
func (f *fleet) Get(_ context.Context, key client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	return apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, key.Name)
}

// object is the Pod as the collector reads it (pod_serving_state.go): its
// phase, Ready condition and its transition time, creation and start times,
// deletion, and revision label.
func (p *pod) object(namespace string) corev1.Pod {
	o := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: p.name, Namespace: namespace}}
	if p.revision != "" {
		o.Labels = map[string]string{"pod-template-hash": p.revision}
	}
	// Its LeaderWorkerSet group, which the collector reads a group's Ready
	// time over.
	for _, k := range []string{lwsv1.SetNameLabelKey, lwsv1.GroupIndexLabelKey} {
		if v := p.labels[ksmLabelName(k)]; v != "" {
			if o.Labels == nil {
				o.Labels = map[string]string{}
			}
			o.Labels[k] = v
		}
	}
	if !p.created.IsZero() {
		o.CreationTimestamp = metav1.NewTime(p.created)
	}
	if p.deleting {
		now := metav1.NewTime(p.created)
		o.DeletionTimestamp = &now
	}
	if p.running {
		o.Status.Phase = corev1.PodRunning
	}
	if !p.started.IsZero() {
		t := metav1.NewTime(p.started)
		o.Status.StartTime = &t
	}
	cond := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionFalse}
	if p.ready {
		cond.Status = corev1.ConditionTrue
		cond.LastTransitionTime = metav1.NewTime(p.since)
	}
	o.Status.Conditions = []corev1.PodCondition{cond}
	return o
}
