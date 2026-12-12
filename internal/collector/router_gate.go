package collector

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	v1 "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	"sigs.k8s.io/gateway-api-inference-extension/apix/v1alpha2"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
)

// routerGateRefresh is how long one read of the router's configuration
// through the API is kept before the next: a configuration changes at a
// rollout, and a read is six requests.
const routerGateRefresh = 5 * time.Minute

// roleLabel is the label llm-d puts on a role's Pods, and so on a role
// EPP's InferencePool selector.
const roleLabel = "llm-d.ai/role"

// gateRead is one cached read of the router's configuration.
type gateRead struct {
	at          time.Time
	epp         domain.EPPGate
	coordinator *domain.CoordinatorGate
}

// SetRouterGateReader names the reader the router's configuration is read
// through (CollectRouterGate): the controller's uncached API reader. Nil,
// the default, reads none, and the gate is what the router's metrics say.
func (c *ReplicaMetricsCollector) SetRouterGateReader(r client.Reader) {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	c.gateReader = r
}

// RecordRouterGate turns on, for the open recording cycle, the router's
// gate (CollectRouterGate): the recording's router-gate option
// (learnrec.Options.RouterGate, the capture's RecordRouterGate). Call it
// after BeginRecordingCycleWith. It does nothing outside a cycle or in a
// cycle that does not record, and BeginRecordingCycleWith and EndCycle turn
// it off again, so a cycle that never calls it issues and reads exactly
// what it did before the option existed.
func (c *ReplicaMetricsCollector) RecordRouterGate(on bool) {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	if c.cycleResults == nil {
		return
	}
	c.cycleRouterGate = c.cycleRecord && on
}

// pricesRouterGate reports whether the open cycle reads the router's gate
// in namespace for pricing: a collector with the controller's API reader,
// in a namespace whose TTFT is priced.
func (c *ReplicaMetricsCollector) pricesRouterGate(namespace string) bool {
	c.cycleMu.Lock()
	reader := c.gateReader
	c.cycleMu.Unlock()
	return reader != nil && c.readsTTFTInputs(namespace)
}

// recordsRouterGate reports whether the open cycle reads the router's gate.
func (c *ReplicaMetricsCollector) recordsRouterGate() bool {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.cycleRouterGate
}

// CollectRouterGate is the router's gate for modelID in namespace: what its
// metrics say (the EPPs serving the model and their roles, their builds,
// the detectors each runs per stage, a v1.1.0 concurrency detector's cap),
// each parameter they do not give filled from the router's configuration
// read through the Kubernetes API (domain.RouterGate.Fill). endpoints is
// the model's serving pods per role (domain.RolePrefill, RoleDecode,
// RoleBoth), what a capacity is divided by.
//
// The API read starts from each InferencePool that serves the model
// (QueryFlowControlPoolModels): the pool's endpoint picker Service, the
// newest Pod its selector picks, that Pod's EPP container's --config-text,
// or the ConfigMap key its --config-file is mounted from. A configuration
// in a Secret is not read (the controller has no secrets verb, by design),
// nor one baked into the image: each is unreadable. A request the API
// refuses is forbidden, an object the chain names and the API does not
// hold is not found: each its own state, never read as an absent gate.
// Each pool's read is kept routerGateRefresh.
//
// The controller, which holds the API reader (SetRouterGateReader), reads
// it in every namespace whose TTFT it prices (ReadTTFTInputsIn): the slo
// analyzer prices flow control on it (domain.RouterGate.FlowControlRead).
// A collector without a reader, a capture's, reads it only in a cycle that
// records it (RecordRouterGate). Elsewhere it reads nothing and returns
// nil. It returns nil too where neither the metrics nor the API say
// anything of the model's router. The gate carries no defaults: a consumer
// fills them (domain.RouterGate.WithDefaults).
func (c *ReplicaMetricsCollector) CollectRouterGate(ctx context.Context, modelID, namespace string,
	endpoints map[string]int) *domain.RouterGate {
	priced := c.pricesRouterGate(namespace)
	if !priced && !c.recordsRouterGate() {
		return nil
	}
	logger := ctrl.LoggerFrom(ctx)
	queryType := constants.QueryTypeLearnerRecording
	if priced {
		queryType = constants.QueryTypeTTFTInputs
	}
	recording := func(string) string { return queryType }
	results, issued, err := c.refreshSharedIssued(ctx, registration.RouterGateQueries, map[string]string{source.ParamNamespace: namespace})
	if err != nil {
		reason := countRefreshFailure(issued, err, recording)
		logger.V(logging.DEBUG).Info("Router gate series unavailable",
			"modelID", modelID, "namespace", namespace, "reason", reason, "error", err)
		results = nil
	} else {
		countFailedIssued(issued, results, recording)
	}
	metric := metricGate(results, modelID, endpoints)
	cluster := c.clusterGate(ctx, namespace, poolsServing(results[registration.QueryFlowControlPoolModels], modelID),
		metric.Layout.Value == domain.RouterLayoutCoordinated || metric.Layout.Value == domain.RouterLayoutCoordinatedOneEPP)
	g := metric.Fill(cluster)
	// A TTL the configuration leaves unset is its version's default, the
	// version read from the series or the image (never assumed here).
	for i := range g.EPPs {
		g.EPPs[i].ResolveVersionDefaults(domain.ParamCluster)
	}
	if !g.Layout.Known() && len(g.EPPs) == 0 && g.Coordinator == nil && len(g.Notes) == 0 {
		return nil
	}
	return &g
}

// metricGate is the gate the router's series give: the layout, an EPP per
// role with its build and its detectors' names per stage, and a v1.1.0
// concurrency detector's cap per endpoint. Every value is
// domain.ParamMetric. Nothing for a nil or failed result.
func metricGate(results map[string]*source.MetricResult, modelID string, endpoints map[string]int) domain.RouterGate {
	var g domain.RouterGate
	jobs := map[string]bool{}
	for _, v := range finiteValues(results[registration.QueryRouterEPPModels]) {
		if eppSeriesModel(v.Labels) == modelID && v.Labels["job"] != "" {
			jobs[v.Labels["job"]] = true
		}
	}
	prefill := map[string]bool{}
	for _, v := range finiteValues(results[registration.QueryRouterPrefillEPPs]) {
		prefill[v.Labels["job"]] = true
	}
	coordinated := len(finiteValues(results[registration.QueryRouterCoordinatorServes])) > 0
	disagg := map[string]bool{}
	for _, v := range finiteValues(results[registration.QueryRouterDisagg]) {
		disagg[v.Labels["job"]] = true
	}
	roleOf := func(job string) string {
		switch {
		case prefill[job]:
			return domain.RolePrefill
		case coordinated && len(prefill) > 0:
			return domain.RoleDecode
		}
		return domain.RouterRoleSingle
	}
	metric := func(v string) domain.Param[string] { return domain.Param[string]{Value: v, Source: domain.ParamMetric} }
	anyDisagg, roleEPPs := false, false
	for _, job := range slices.Sorted(maps.Keys(jobs)) {
		anyDisagg = anyDisagg || disagg[job]
		roleEPPs = roleEPPs || prefill[job]
	}
	switch {
	case coordinated && roleEPPs:
		g.Layout = metric(domain.RouterLayoutCoordinated)
	case coordinated:
		g.Layout = metric(domain.RouterLayoutCoordinatedOneEPP)
	case len(jobs) > 0 && anyDisagg:
		g.Layout = metric(domain.RouterLayoutSingleSidecar)
	case len(jobs) > 0:
		g.Layout = metric(domain.RouterLayoutSingle)
	}

	builds := map[string][]string{}
	for _, v := range finiteValues(results[registration.QueryRouterEPPInfo]) {
		if b := v.Labels["build_ref"]; b != "" && !slices.Contains(builds[v.Labels["job"]], b) {
			builds[v.Labels["job"]] = append(builds[v.Labels["job"]], b)
		}
	}
	capacity := map[[3]string]float64{}
	for _, v := range finiteValues(results[registration.QueryRouterDetectorCapacity]) {
		capacity[[3]string{v.Labels["job"], v.Labels["detector"], v.Labels["stage"]}] = v.Value
	}
	type detector struct{ name, stage string }
	detectors := map[string][]detector{}
	for _, v := range finiteValues(results[registration.QueryRouterDetectors]) {
		detectors[v.Labels["job"]] = append(detectors[v.Labels["job"]], detector{v.Labels["detector"], v.Labels["stage"]})
	}
	for _, job := range slices.Sorted(maps.Keys(jobs)) {
		role := roleOf(job)
		e := g.EPP(role)
		if e == nil {
			g.EPPs = append(g.EPPs, domain.EPPGate{Role: role})
			e = &g.EPPs[len(g.EPPs)-1]
		} else {
			g.Notes = append(g.Notes, fmt.Sprintf("several EPPs serve the model as %s: the first by job name is read", role))
			continue
		}
		if b := builds[job]; len(b) > 0 {
			sort.Strings(b)
			e.Version = domain.Param[string]{Value: b[len(b)-1], Source: domain.ParamMetric}
			if len(b) > 1 {
				e.Version.Note = "replicas report builds " + strings.Join(b, ", ")
			}
		}
		ds := detectors[job]
		sort.Slice(ds, func(i, j int) bool {
			if ds[i].stage != ds[j].stage {
				return ds[i].stage < ds[j].stage
			}
			return ds[i].name < ds[j].name
		})
		for _, d := range ds {
			s := domain.GateStage{Stage: d.stage, Name: d.name}
			if total, ok := capacity[[3]string{job, d.name, d.stage}]; ok {
				// Only a concurrency detector exports a capacity.
				s.Detector = domain.Param[string]{Value: domain.DetectorConcurrency, Source: domain.ParamMetric,
					Note: "it exports flow_control_detector_capacity"}
				if n := stageEndpoints(endpoints, role, d.stage); n > 0 && total > 0 {
					s.Cap = domain.Param[float64]{Value: total / float64(n), Source: domain.ParamMetric,
						Note: fmt.Sprintf("flow_control_detector_capacity %g over %d endpoints", total, n)}
				}
			}
			e.Stages = append(e.Stages, s)
		}
	}
	if coordinated {
		cg := &domain.CoordinatorGate{}
		var refs []string
		for _, v := range finiteValues(results[registration.QueryRouterCoordinatorInfo]) {
			if b := v.Labels["build_ref"]; b != "" {
				refs = append(refs, b)
			}
		}
		if len(refs) > 0 {
			sort.Strings(refs)
			cg.Version = domain.Param[string]{Value: refs[len(refs)-1], Source: domain.ParamMetric}
		}
		g.Coordinator = cg
	}
	return g
}

// stageEndpoints is how many endpoints a detector on stage of an EPP of
// role evaluates: the stage's role's serving pods, or the EPP's role's on
// a stage not split; every serving pod for a single EPP on no stage.
func stageEndpoints(endpoints map[string]int, role, stage string) int {
	switch {
	case stage == domain.RolePrefill || stage == domain.RoleDecode:
		return endpoints[stage]
	case role == domain.RolePrefill || role == domain.RoleDecode:
		return endpoints[role]
	}
	return endpoints[domain.RolePrefill] + endpoints[domain.RoleDecode] + endpoints[domain.RoleBoth]
}

// clusterGate is the gate the router's configuration in the cluster gives,
// one EPP per pool's role, and the coordinator's where coordinated, each
// read kept routerGateRefresh. Nothing without a reader. With a reader and
// no pool to start from, it says so in a note.
func (c *ReplicaMetricsCollector) clusterGate(ctx context.Context, namespace string, pools []string, coordinated bool) domain.RouterGate {
	c.cycleMu.Lock()
	reader := c.gateReader
	c.cycleMu.Unlock()
	var g domain.RouterGate
	if reader == nil {
		return g
	}
	if len(pools) == 0 {
		g.Notes = append(g.Notes, "no InferencePool joined to the model (flow control off, or a pool shared by models): the configuration was not read")
	}
	for _, pool := range pools {
		e := c.cachedRead(namespace+"/"+pool, func() gateRead { return gateRead{epp: readPoolEPP(ctx, reader, namespace, pool)} }).epp
		if prev := g.EPP(e.Role); prev != nil {
			g.Notes = append(g.Notes, fmt.Sprintf("several InferencePools serve the model as %s: the first by name is read", e.Role))
			continue
		}
		g.EPPs = append(g.EPPs, e)
	}
	if coordinated {
		r := c.cachedRead(namespace, func() gateRead { return gateRead{coordinator: readCoordinator(ctx, reader, namespace)} })
		if r.coordinator != nil {
			cg := *r.coordinator
			g.Coordinator = &cg
		}
	}
	return g
}

// cachedRead is the read under key, read again once it is
// routerGateRefresh old.
func (c *ReplicaMetricsCollector) cachedRead(key string, read func() gateRead) gateRead {
	now := c.now()
	c.cycleMu.Lock()
	r, ok := c.gateReads[key]
	c.cycleMu.Unlock()
	if ok && now.Sub(r.at) < routerGateRefresh {
		return r
	}
	r = read()
	r.at = now
	c.cycleMu.Lock()
	if c.gateReads == nil {
		c.gateReads = map[string]gateRead{}
	}
	c.gateReads[key] = r
	c.cycleMu.Unlock()
	return r
}

// readFailed is the ConfigRead of a request that failed: forbidden, not
// found, or unreadable for any other answer, naming the request.
func readFailed(err error, verb, resource, namespace, name string) domain.ConfigRead {
	r := domain.ConfigRead{Verb: verb, Resource: resource, Namespace: namespace, Name: name}
	switch {
	case apierrors.IsForbidden(err):
		r.Outcome = domain.ReadForbidden
	case apierrors.IsNotFound(err):
		r.Outcome = domain.ReadNotFound
	default:
		r.Outcome, r.Detail = domain.ReadUnreadable, err.Error()
	}
	return r
}

// readPoolEPP reads the configuration of the EPP pool's endpoint picker
// runs, as an EPPGate of the pool's role, source domain.ParamCluster, its
// Read saying where the chain stopped.
func readPoolEPP(ctx context.Context, reader client.Reader, namespace, pool string) domain.EPPGate {
	e := domain.EPPGate{Role: domain.RouterRoleSingle}
	svcName, selector, read := readPool(ctx, reader, namespace, pool)
	if role := selector[roleLabel]; role == domain.RolePrefill || role == domain.RoleDecode {
		e.Role = role
	}
	if read.Outcome != domain.ReadOK {
		e.Read = read
		return e
	}
	var svc corev1.Service
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: svcName}, &svc); err != nil {
		e.Read = readFailed(err, "get", "services", namespace, svcName)
		return e
	}
	if len(svc.Spec.Selector) == 0 {
		e.Read = domain.ConfigRead{Outcome: domain.ReadUnreadable, Verb: "get", Resource: "services", Namespace: namespace,
			Name: svcName, Detail: "the endpoint picker Service selects no Pods"}
		return e
	}
	var pods corev1.PodList
	if err := reader.List(ctx, &pods, client.InNamespace(namespace), client.MatchingLabelsSelector{
		Selector: labels.SelectorFromSet(svc.Spec.Selector)}); err != nil {
		e.Read = readFailed(err, "list", "pods", namespace, "")
		return e
	}
	pod := newestPod(pods.Items)
	if pod == nil {
		e.Read = domain.ConfigRead{Outcome: domain.ReadNotFound, Verb: "list", Resource: "pods", Namespace: namespace,
			Detail: "no Pod matches the endpoint picker Service " + svcName}
		return e
	}
	ctr := eppContainer(pod.Spec.Containers)
	if ctr == nil {
		e.Read = domain.ConfigRead{Outcome: domain.ReadUnreadable, Verb: "get", Resource: "pods", Namespace: namespace,
			Name: pod.Name, Detail: "the Pod has no container"}
		return e
	}
	if tag := imageTag(ctr.Image); tag != "" {
		e.Version = domain.Param[string]{Value: tag, Source: domain.ParamCluster, Note: "the image tag"}
	}
	data, read := configOf(ctx, reader, pod, ctr, "--config-text", "--config-file")
	if read.Outcome != domain.ReadOK {
		e.Read = read
		return e
	}
	parsed, err := config.ParseEPPConfig(data, e.Role, domain.ParamCluster)
	if err != nil {
		e.Read = domain.ConfigRead{Outcome: domain.ReadUnreadable, Namespace: namespace, Detail: err.Error()}
		return e
	}
	parsed.Version, parsed.Read = e.Version, read
	return parsed
}

// readPool is pool's endpoint picker Service and its selector, from the v1
// InferencePool or, where the API has no v1 kind or no such v1 object, the
// v1alpha2 one.
func readPool(ctx context.Context, reader client.Reader, namespace, pool string) (string, map[string]string, domain.ConfigRead) {
	key := client.ObjectKey{Namespace: namespace, Name: pool}
	var ip v1.InferencePool
	err := reader.Get(ctx, key, &ip)
	if err == nil {
		sel := make(map[string]string, len(ip.Spec.Selector.MatchLabels))
		for k, v := range ip.Spec.Selector.MatchLabels {
			sel[string(k)] = string(v)
		}
		return string(ip.Spec.EndpointPickerRef.Name), sel, domain.ConfigRead{Outcome: domain.ReadOK}
	}
	if !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) && !runtime.IsNotRegisteredError(err) {
		return "", nil, readFailed(err, "get", "inferencepools", namespace, pool)
	}
	var alpha v1alpha2.InferencePool
	if err2 := reader.Get(ctx, key, &alpha); err2 != nil {
		if apierrors.IsNotFound(err) && (meta.IsNoMatchError(err2) || runtime.IsNotRegisteredError(err2)) {
			err2 = err
		}
		return "", nil, readFailed(err2, "get", "inferencepools", namespace, pool)
	}
	sel := make(map[string]string, len(alpha.Spec.Selector))
	for k, v := range alpha.Spec.Selector {
		sel[string(k)] = string(v)
	}
	return string(alpha.Spec.ExtensionRef.Name), sel, domain.ConfigRead{Outcome: domain.ReadOK}
}

// newestPod is the Pod created last, live ones first; nil for none.
func newestPod(pods []corev1.Pod) *corev1.Pod {
	var best *corev1.Pod
	for i := range pods {
		p := &pods[i]
		switch {
		case best == nil:
			best = p
		case (p.DeletionTimestamp == nil) != (best.DeletionTimestamp == nil):
			if p.DeletionTimestamp == nil {
				best = p
			}
		case p.CreationTimestamp.After(best.CreationTimestamp.Time),
			p.CreationTimestamp.Equal(&best.CreationTimestamp) && p.Name > best.Name:
			best = p
		}
	}
	return best
}

// eppContainer is the container that takes the router's configuration
// flag, else the first.
func eppContainer(ctrs []corev1.Container) *corev1.Container {
	for i := range ctrs {
		for _, flag := range []string{"--config-file", "--config-text", "--config"} {
			if _, ok := flagValue(append(slices.Clone(ctrs[i].Command), ctrs[i].Args...), flag); ok {
				return &ctrs[i]
			}
		}
	}
	if len(ctrs) == 0 {
		return nil
	}
	return &ctrs[0]
}

// flagValue is the value of flag in args, written --flag=v, --flag v,
// -flag=v or -flag v.
func flagValue(args []string, flag string) (string, bool) {
	short := strings.TrimPrefix(flag, "-")
	for i, a := range args {
		for _, f := range []string{flag, short} {
			if v, ok := strings.CutPrefix(a, f+"="); ok {
				return v, true
			}
			if a == f && i+1 < len(args) {
				return args[i+1], true
			}
		}
	}
	return "", false
}

// imageTag is an image reference's tag, "" for none or a digest alone.
func imageTag(image string) string {
	image, _, _ = strings.Cut(image, "@")
	slash := strings.LastIndex(image, "/")
	if colon := strings.LastIndex(image, ":"); colon > slash {
		return image[colon+1:]
	}
	return ""
}

// configOf is the configuration ctr runs: inline (textFlag), or the file
// fileFlag names, from the ConfigMap key mounted at its path. A file in a
// Secret, on a volume of another kind, or under no volume (in the image)
// is unreadable; neither flag set is the image's built-in configuration,
// unreadable too.
func configOf(ctx context.Context, reader client.Reader, pod *corev1.Pod, ctr *corev1.Container, textFlag, fileFlag string) ([]byte, domain.ConfigRead) {
	args := append(slices.Clone(ctr.Command), ctr.Args...)
	ns := pod.Namespace
	unreadable := func(detail string) ([]byte, domain.ConfigRead) {
		return nil, domain.ConfigRead{Outcome: domain.ReadUnreadable, Namespace: ns, Name: pod.Name, Detail: detail}
	}
	if textFlag != "" {
		if text, ok := flagValue(args, textFlag); ok {
			return []byte(text), domain.ConfigRead{Outcome: domain.ReadOK}
		}
	}
	file, ok := flagValue(args, fileFlag)
	if !ok {
		return unreadable("no " + fileFlag + " or " + textFlag + ": the image's built-in configuration")
	}
	var mount *corev1.VolumeMount
	for i := range ctr.VolumeMounts {
		m := &ctr.VolumeMounts[i]
		under := m.MountPath == file || strings.HasPrefix(file, strings.TrimSuffix(m.MountPath, "/")+"/")
		if under && (mount == nil || len(m.MountPath) > len(mount.MountPath)) {
			mount = m
		}
	}
	if mount == nil {
		return unreadable(file + " is on no volume: the configuration is in the image")
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(file, mount.MountPath), "/")
	if mount.SubPath != "" {
		rel = path.Join(mount.SubPath, rel)
	}
	vol := slices.IndexFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == mount.Name })
	if vol < 0 {
		return unreadable("the volume " + mount.Name + " is not in the Pod")
	}
	v := pod.Spec.Volumes[vol]
	var cmName string
	var items []corev1.KeyToPath
	switch {
	case v.ConfigMap != nil:
		cmName, items = v.ConfigMap.Name, v.ConfigMap.Items
	case v.Secret != nil:
		return unreadable("the configuration is in the Secret " + v.Secret.SecretName + ": not read (no secrets verb)")
	case v.Projected != nil:
		for _, s := range v.Projected.Sources {
			if s.ConfigMap != nil && (len(s.ConfigMap.Items) == 0 || slices.ContainsFunc(s.ConfigMap.Items, func(k corev1.KeyToPath) bool { return k.Path == rel })) {
				cmName, items = s.ConfigMap.Name, s.ConfigMap.Items
				break
			}
		}
		if cmName == "" {
			return unreadable("the configuration is in a projected volume with no ConfigMap for " + rel)
		}
	default:
		return unreadable("the configuration's volume " + v.Name + " is not a ConfigMap")
	}
	key := rel
	for _, it := range items {
		if it.Path == rel {
			key = it.Key
		}
	}
	var cm corev1.ConfigMap
	if err := reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: cmName}, &cm); err != nil {
		return nil, readFailed(err, "get", "configmaps", ns, cmName)
	}
	data, ok := cm.Data[key]
	if !ok {
		return nil, domain.ConfigRead{Outcome: domain.ReadNotFound, Verb: "get", Resource: "configmaps", Namespace: ns,
			Name: cmName, Detail: "no key " + key}
	}
	return []byte(data), domain.ConfigRead{Outcome: domain.ReadOK}
}

// coordinatorImage is the name the coordinator's image carries
// (llm-d-router's Dockerfile.coordinator).
const coordinatorImage = "coordinator"

// readCoordinator reads the coordinator's configuration in namespace: the
// Deployment whose container runs the coordinator image with --config.
// Nil where no such Deployment is found; a refused list is forbidden.
func readCoordinator(ctx context.Context, reader client.Reader, namespace string) *domain.CoordinatorGate {
	var deps appsv1.DeploymentList
	if err := reader.List(ctx, &deps, client.InNamespace(namespace)); err != nil {
		return &domain.CoordinatorGate{Read: readFailed(err, "list", "deployments", namespace, "")}
	}
	slices.SortFunc(deps.Items, func(a, b appsv1.Deployment) int { return strings.Compare(a.Name, b.Name) })
	for i := range deps.Items {
		d := &deps.Items[i]
		for j := range d.Spec.Template.Spec.Containers {
			ctr := &d.Spec.Template.Spec.Containers[j]
			if !strings.Contains(path.Base(strings.SplitN(ctr.Image, ":", 2)[0]), coordinatorImage) {
				continue
			}
			out := &domain.CoordinatorGate{}
			if tag := imageTag(ctr.Image); tag != "" {
				out.Version = domain.Param[string]{Value: tag, Source: domain.ParamCluster, Note: "the image tag"}
			}
			pod := &corev1.Pod{}
			pod.Namespace, pod.Name, pod.Spec = namespace, d.Name, d.Spec.Template.Spec
			data, read := configOf(ctx, reader, pod, ctr, "", "--config")
			if read.Outcome != domain.ReadOK {
				out.Read = read
				return out
			}
			parsed, err := config.ParseCoordinatorConfig(data)
			if err != nil {
				out.Read = domain.ConfigRead{Outcome: domain.ReadUnreadable, Namespace: namespace, Name: d.Name, Detail: err.Error()}
				return out
			}
			parsed.Version = out.Version
			return &parsed
		}
	}
	return &domain.CoordinatorGate{Read: domain.ConfigRead{Outcome: domain.ReadNotFound, Verb: "list", Resource: "deployments",
		Namespace: namespace, Detail: "no Deployment runs the coordinator image"}}
}

// ServingPodsByRole is how many of rows are Ready engine pods of their own
// variant (no warm-pool bridge), per canonical role (domain.RolePrefill,
// RoleDecode, RoleBoth), roleOf naming each variant's role: the endpoints a
// router's detector evaluates (CollectRouterGate).
func ServingPodsByRole(rows []domain.ReplicaMetrics, roleOf func(variant string) string) map[string]int {
	out := map[string]int{}
	for _, rm := range rows {
		if rm.Ready && !rm.FromWarmPool {
			out[domain.CanonicalRole(roleOf(rm.VariantName))]++
		}
	}
	return out
}

// RouterGateQueries is the queries CollectRouterGate issues that nothing
// else does: what a capture counts against its query bound only when it
// asks them (the pool join is the flow-control pools' too).
func RouterGateQueries() []string {
	return slices.DeleteFunc(slices.Clone(registration.RouterGateQueries),
		func(q string) bool { return q == registration.QueryFlowControlPoolModels })
}
