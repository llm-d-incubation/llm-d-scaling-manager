package registry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
)

// The label and annotations a workload carries to be registered with no KEDA
// call. The annotations are the role writer's too (internal/dsetwriter): one
// set of names for both sources. See docs/proposals/passive-without-keda.md.
const (
	// ObserveLabel set to "true" selects a Deployment or LeaderWorkerSet for
	// WorkloadSource. A label, so the API server filters the list.
	ObserveLabel = "scaling-manager.llmd.ai/observe"
	// ModelIDAnnotation is the model the workload serves, as the engine
	// reports it (--served-model-name). Required. An annotation, since a
	// model ID with a "/" is not a valid label value.
	ModelIDAnnotation = "scaling-manager.llmd.ai/model-id"
	// ScalingPolicyAnnotation names the scaling policy tier, as the
	// trigger's scalingPolicy does. Optional.
	ScalingPolicyAnnotation = "scaling-manager.llmd.ai/scaling-policy"
	// MinReplicasAnnotation is the fewest replicas: an integer of 0 or more,
	// default DefaultMinReplicas. A ScaledObject's minReplicaCount.
	MinReplicasAnnotation = "scaling-manager.llmd.ai/min-replicas"
	// MaxReplicasAnnotation is the most replicas: an integer of 1 or more and
	// at least the minimum, default DefaultMaxReplicas. A ScaledObject's
	// maxReplicaCount.
	MaxReplicasAnnotation = "scaling-manager.llmd.ai/max-replicas"

	// SourceWorkloadLabel is the SourceKey of an entry WorkloadSource
	// registered.
	SourceWorkloadLabel = "workload-label"

	// DefaultMinReplicas and DefaultMaxReplicas are the bounds when their
	// annotations are absent.
	DefaultMinReplicas = 1
	DefaultMaxReplicas = 10

	// DefaultWorkloadInterval is the time between two WorkloadSource passes.
	DefaultWorkloadInterval = 30 * time.Second

	// WorkloadKeepOnListFailure is how long after its last successful list
	// a workload's entry is kept live while its lists fail: the source
	// refreshes it every pass until then. After it, the entry expires at the
	// registry TTL (DefaultTTL), so a list that fails for good drops the
	// workload WorkloadKeepOnListFailure plus the TTL after it was last
	// listed.
	WorkloadKeepOnListFailure = 30 * time.Minute
)

// Bounds reads the min and max annotations: the defaults when absent, and an
// error naming the annotation when a value is not a count -- not an integer,
// a negative minimum, a maximum below 1, or a minimum above the maximum.
func Bounds(annotations map[string]string) (lo, hi int32, err error) {
	lo, err = annotationCount(annotations, MinReplicasAnnotation, DefaultMinReplicas, 0)
	if err != nil {
		return 0, 0, err
	}
	hi, err = annotationCount(annotations, MaxReplicasAnnotation, DefaultMaxReplicas, 1)
	if err != nil {
		return 0, 0, err
	}
	if lo > hi {
		return 0, 0, fmt.Errorf("%s %d is above %s %d", MinReplicasAnnotation, lo, MaxReplicasAnnotation, hi)
	}
	return lo, hi, nil
}

// annotationCount reads annotation key as a count of at least floor: def
// when absent, an error when present and not such a count.
func annotationCount(annotations map[string]string, key string, def, floor int32) (int32, error) {
	v, ok := annotations[key]
	if !ok {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil || n < int64(floor) {
		return 0, fmt.Errorf("%s is %q, not an integer of %d or more", key, v, floor)
	}
	return int32(n), nil
}

// workloadKind is one kind WorkloadSource lists.
type workloadKind struct {
	gvk        schema.GroupVersionKind
	apiVersion string
}

var (
	deploymentKind = workloadKind{
		gvk:        schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: constants.DeploymentKind},
		apiVersion: constants.DeploymentAPIVersion,
	}
	lwsKind = workloadKind{
		gvk:        schema.GroupVersionKind{Group: "leaderworkerset.x-k8s.io", Version: "v1", Kind: constants.LeaderWorkerSetKind},
		apiVersion: constants.LeaderWorkerSetAPIVersion,
	}
)

// WorkloadSource registers labelled Deployments and LeaderWorkerSets in the
// registry, as KEDA's calls register ScaledObjects. It is the second
// registration source, run only when KEDA is absent, when every model is
// passive (config.ResolvePassive): nothing reads the decisions it leads to
// but the metrics. docs/proposals/passive-without-keda.md.
//
// Each pass lists, per namespace and kind, the workloads labelled
// ObserveLabel=true, metadata only and uncached: no informer, no watch. A
// workload with a usable ModelIDAnnotation becomes one entry, named after
// it, with SourceKey SourceWorkloadLabel (so the Enricher, which reads
// ScaledObjects, leaves it alone) and the workload as its target. The entry
// key is namespace/name, as for a ScaledObject, so a Deployment and a
// LeaderWorkerSet of one name in one namespace cannot both be registered:
// the Deployment is, and the LeaderWorkerSet is reported.
//
// An entry whose workload is no longer listed is forgotten on the next
// successful list of its namespace, and one whose namespace is no longer
// scanned on the next pass. A failed list keeps the entries of its
// namespace for WorkloadKeepOnListFailure after their last successful list,
// then lets them expire at the registry TTL.
type WorkloadSource struct {
	// Reader lists the workloads. It must be uncached (the manager's
	// GetAPIReader): a cached list would start an informer on every
	// Deployment in reach.
	Reader   client.Reader
	Registry *Registry
	// Namespaces to scan. Empty scans none unless AllNamespaces is set.
	Namespaces []string
	// AllNamespaces scans every namespace, for a cluster-scoped install.
	AllNamespaces bool
	// NamespacesFunc, when set, returns the namespaces to scan on each pass
	// in place of Namespaces and AllNamespaces. An error skips the pass.
	NamespacesFunc func(ctx context.Context) ([]string, error)
	// Manages, when set, reports whether the controller manages a namespace
	// (the live watchNamespaces setting): a workload elsewhere is not
	// registered, as KEDA's calls about it are not admitted.
	Manages func(namespace string) bool
	// LeaderWorkerSets lists LeaderWorkerSets too; set when their CRD is
	// served.
	LeaderWorkerSets bool
	// Interval between passes; zero is DefaultWorkloadInterval.
	Interval time.Duration

	mu sync.Mutex
	// owned is every entry this source registered, keyed namespace/name, with
	// its namespace: what a later pass may forget.
	owned map[string]string
	// problems is the annotation problem last logged for each workload.
	problems map[string]string
	// listFailed is the last list failure logged per namespace and kind.
	listFailed map[string]string
	// listedAt is when each owned entry was last registered by a
	// successful list; released is the owned entries a failing list no
	// longer keeps, logged once.
	listedAt map[string]time.Time
	released map[string]bool
	// now is the clock; time.Now when nil.
	now func() time.Time
}

func (s *WorkloadSource) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// NeedLeaderElection makes the source run on the leader only, where the
// engines that read the registry run.
func (s *WorkloadSource) NeedLeaderElection() bool { return true }

// Start runs a pass every Interval until ctx is done.
func (s *WorkloadSource) Start(ctx context.Context) error {
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultWorkloadInterval
	}
	logger := log.FromContext(ctx).WithName("workload-source")
	logger.Info("KEDA is not installed: Deployments and LeaderWorkerSets labelled "+ObserveLabel+"=true are registered and observed, every model passive",
		"namespaces", s.Namespaces, "allNamespaces", s.AllNamespaces, "leaderWorkerSets", s.LeaderWorkerSets, "interval", interval)
	ctx = log.IntoContext(ctx, logger)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.Pass(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Pass lists the labelled workloads once, registers them, and forgets the
// entries of workloads no longer listed.
func (s *WorkloadSource) Pass(ctx context.Context) {
	if s.Reader == nil || s.Registry == nil {
		return
	}
	namespaces := s.Namespaces
	if s.AllNamespaces {
		namespaces = []string{metav1.NamespaceAll}
	}
	if s.NamespacesFunc != nil {
		var err error
		if namespaces, err = s.NamespacesFunc(ctx); err != nil {
			log.FromContext(ctx).Error(err, "Cannot tell which namespaces to register workloads in; skipping this pass")
			return
		}
	}
	kinds := []workloadKind{deploymentKind}
	if s.LeaderWorkerSets {
		kinds = append(kinds, lwsKind)
	}
	for _, ns := range namespaces {
		if ctx.Err() != nil {
			return
		}
		// seen is what the pass registered; present is everything it
		// listed, registered or not, by problem key; kindOf is the kind
		// each listed name was first listed as.
		seen, present, kindOf := map[string]bool{}, map[string]bool{}, map[string]string{}
		listed := true
		for _, k := range kinds {
			items, err := s.list(ctx, ns, k)
			s.listFailure(ctx, ns, k, err)
			if err != nil {
				listed = false
				continue
			}
			for i := range items {
				if s.Manages != nil && !s.Manages(items[i].Namespace) {
					continue
				}
				id := key(items[i].Namespace, items[i].Name)
				if first, dup := kindOf[id]; dup {
					// The registry is keyed namespace/name: the second kind
					// would overwrite the first.
					pk := id + "#" + k.gvk.Kind
					present[pk] = true
					s.reportProblem(ctx, pk, &items[i], k, fmt.Errorf("a %s of the same name is registered, and the entry is keyed by "+
						"namespace and name: rename one, or remove %s from one", first, ObserveLabel))
					continue
				}
				kindOf[id] = k.gvk.Kind
				present[id] = true
				if s.register(ctx, &items[i], k) {
					seen[id] = true
				}
			}
		}
		if listed {
			s.forgetUnseen(ns, seen, present)
		} else {
			s.keepUnseen(ctx, ns, seen)
		}
	}
	s.forgetOutOfScope(namespaces)
}

// keepUnseen refreshes, while a list of ns ("" for every namespace) fails,
// the entries this source registered there that the pass did not register,
// up to WorkloadKeepOnListFailure after their last successful list; past
// it, each is logged once and left to expire at the registry TTL.
func (s *WorkloadSource) keepUnseen(ctx context.Context, ns string, seen map[string]bool) {
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, entryNS := range s.owned {
		if (ns != metav1.NamespaceAll && entryNS != ns) || seen[k] {
			continue
		}
		if now.Sub(s.listedAt[k]) <= WorkloadKeepOnListFailure {
			s.Registry.Touch(entryNS, k[len(entryNS)+1:])
			continue
		}
		if !s.released[k] {
			if s.released == nil {
				s.released = map[string]bool{}
			}
			s.released[k] = true
			log.FromContext(ctx).Info("WARNING: the labelled workloads have not been listed for "+WorkloadKeepOnListFailure.String()+
				"; this entry is no longer kept, and expires at the registry TTL", "namespace", entryNS, "name", k[len(entryNS)+1:],
				"lastListed", s.listedAt[k], "ttl", s.Registry.TTL())
		}
	}
}

// forgetOutOfScope forgets the entries this source registered in a
// namespace the pass no longer scans: one dropped from Namespaces or
// NamespacesFunc, or one Manages no longer admits.
func (s *WorkloadSource) forgetOutOfScope(namespaces []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, entryNS := range s.owned {
		inScope := slices.Contains(namespaces, entryNS) || slices.Contains(namespaces, metav1.NamespaceAll)
		if inScope && (s.Manages == nil || s.Manages(entryNS)) {
			continue
		}
		s.Registry.Forget(entryNS, k[len(entryNS)+1:])
		s.drop(k)
	}
}

// drop removes what the source holds about owned entry k. Callers hold mu.
func (s *WorkloadSource) drop(k string) {
	delete(s.owned, k)
	delete(s.listedAt, k)
	delete(s.released, k)
}

// list returns the labelled workloads of one kind in ns ("" for every
// namespace). A kind whose CRD is not served lists nothing.
func (s *WorkloadSource) list(ctx context.Context, ns string, k workloadKind) ([]metav1.PartialObjectMetadata, error) {
	list := &metav1.PartialObjectMetadataList{}
	list.SetGroupVersionKind(k.gvk.GroupVersion().WithKind(k.gvk.Kind + "List"))
	err := s.Reader.List(ctx, list, client.InNamespace(ns), client.MatchingLabels{ObserveLabel: "true"})
	if meta.IsNoMatchError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// register records one workload, and reports whether it is registered.
func (s *WorkloadSource) register(ctx context.Context, w *metav1.PartialObjectMetadata, k workloadKind) bool {
	ann := w.GetAnnotations()
	model := ann[ModelIDAnnotation]
	var problem error
	lo, hi, err := Bounds(ann)
	switch {
	case model == "":
		problem = errors.New("no " + ModelIDAnnotation + " annotation: the workload cannot be attributed to a model")
	case err != nil:
		problem = err
	}
	s.reportProblem(ctx, key(w.Namespace, w.Name), w, k, problem)
	if problem != nil {
		return false
	}
	md := map[string]string{ModelIDKey: model, SourceKey: SourceWorkloadLabel}
	if p := ann[ScalingPolicyAnnotation]; p != "" {
		md[ScalingPolicyKey] = p
	}
	s.Registry.Observe(w.Namespace, w.Name, md)
	s.Registry.SetTarget(w.Namespace, w.Name, Target{
		APIVersion:  k.apiVersion,
		Kind:        k.gvk.Kind,
		Name:        w.Name,
		MinReplicas: &lo,
		MaxReplicas: &hi,
		Labels:      w.GetLabels(),
	})
	s.mu.Lock()
	if s.owned == nil {
		s.owned = map[string]string{}
	}
	id := key(w.Namespace, w.Name)
	s.owned[id] = w.Namespace
	if s.listedAt == nil {
		s.listedAt = map[string]time.Time{}
	}
	s.listedAt[id] = s.clock()
	delete(s.released, id)
	s.mu.Unlock()
	return true
}

// forgetUnseen forgets every entry this source registered in ns ("" for
// every namespace) that the pass did not register, and the problems of
// workloads it did not list at all.
func (s *WorkloadSource) forgetUnseen(ns string, seen, present map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inScope := func(k string) bool { return ns == metav1.NamespaceAll || strings.HasPrefix(k, ns+"/") }
	for k, entryNS := range s.owned {
		if !inScope(k) || seen[k] {
			continue
		}
		s.Registry.Forget(entryNS, k[len(entryNS)+1:])
		s.drop(k)
	}
	for k := range s.problems {
		if inScope(k) && !present[k] {
			delete(s.problems, k)
		}
	}
}

// reportProblem logs a workload's problem, kept under key id, once per change,
// and once more when it is gone.
func (s *WorkloadSource) reportProblem(ctx context.Context, id string, w *metav1.PartialObjectMetadata, k workloadKind, problem error) {
	text := ""
	if problem != nil {
		text = problem.Error()
	}
	s.mu.Lock()
	if s.problems == nil {
		s.problems = map[string]string{}
	}
	prev, had := s.problems[id]
	if text == "" {
		delete(s.problems, id)
	} else {
		s.problems[id] = text
	}
	s.mu.Unlock()
	if prev == text {
		return
	}
	logger := log.FromContext(ctx)
	if text == "" {
		if had {
			logger.Info("The labelled workload's annotations are usable again; it is registered",
				"namespace", w.Namespace, "kind", k.gvk.Kind, "name", w.Name)
		}
		return
	}
	logger.Info("WARNING: a workload labelled "+ObserveLabel+"=true is not registered: "+text,
		"namespace", w.Namespace, "kind", k.gvk.Kind, "name", w.Name)
}

// listFailure logs a failed list once per namespace, kind and reason, not
// every pass. A nil err clears it.
func (s *WorkloadSource) listFailure(ctx context.Context, ns string, k workloadKind, err error) {
	id := ns + "/" + k.gvk.Kind
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listFailed == nil {
		s.listFailed = map[string]string{}
	}
	if err == nil {
		delete(s.listFailed, id)
		return
	}
	if prev, logged := s.listFailed[id]; logged && prev == err.Error() {
		return
	}
	s.listFailed[id] = err.Error()
	log.FromContext(ctx).Error(err, "Cannot list the labelled workloads; their entries are kept, for up to "+WorkloadKeepOnListFailure.String()+" after their last successful list",
		"namespace", ns, "kind", k.gvk.Kind)
}
