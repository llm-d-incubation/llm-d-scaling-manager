package whatifsource

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	lwsv1 "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/annotations"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	promsource "github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source/prometheus"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/throughput"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/variantmeta"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/scaletarget"
)

// The flags a capture can carry (learnreplay.CaptureWindow.Flags).
const (
	// FlagRolesInferred: a --role-of selector picked Pods by name, because
	// kube-state-metrics exported no labels for them. The role is the
	// selector's, the operator's statement, and a further flag says where
	// the Pods' engine signals read another (resolveRoles).
	FlagRolesInferred = "roles inferred from Pod names: kube-state-metrics exports no labels for them"
	// FlagNoReadiness: no kube-state-metrics, so every Pod was taken as
	// Ready, with no Ready time or start time.
	FlagNoReadiness = "admitted without readiness: no kube-state-metrics, every Pod read as Ready"
	// FlagNoRoleLabel: kube-state-metrics exports no llm-d.ai/role label
	// and no --role-of named a role, so each variant's role is the one its
	// engine signals read, and both where they read none (resolveRoles).
	FlagNoRoleLabel = "no llm-d.ai/role label in kube-state-metrics and no --role-of: " +
		"roles from engine signals, both where they read none"
	// FlagKSMGaps: kube-state-metrics listed no Pod at some steps; their
	// Pods are attributed by --role-of alone and read as Ready. A format:
	// the steps without, and all the steps.
	FlagKSMGaps = "kube-state-metrics listed no Pod at %d of %d steps: those steps' Pods attributed by --role-of alone and read as Ready"
	// FlagEngineArgsUnread: a vLLM variant's engine arguments were not
	// given (no --engine-args, and for prefill no --prefill-engine-args),
	// so its engine fields are vLLM's defaults, each listed unresolved
	// (capacity.EngineParams.NoteArgsUnread). A format: the variant and its
	// role.
	FlagEngineArgsUnread = "variant %s (%s): no engine arguments given, so its engine fields are the engine's defaults, read as unresolved"
	// FlagPrefillArgsBorrowed: a prefill variant ran --engine-args, the
	// decode role's, for want of --prefill-engine-args, so its engine
	// fields are the decode role's, each listed unresolved
	// (capacity.EngineParams.NoteArgsUnread). A format: the variant.
	FlagPrefillArgsBorrowed = "variant %s (prefill): no --prefill-engine-args, so its engine fields are the decode role's --engine-args, read as unresolved"
	// FlagParamsFromFlags: the engine parameters (batch cap, ranks, ...)
	// are not in kube-state-metrics; they came from the capture's flags or
	// their defaults, which may differ from the window's workloads.
	FlagParamsFromFlags = "engine parameters from flags, which may differ from the window's workloads"
	// FlagEngineConfigDiffers: with Options.RecordEngineDetail, a variant's
	// llmsm_engine_config stated a field a TTFT reads (engineConfigCompared)
	// other than its parameters from flags, which Generate still files. A
	// format: the variant, and the fields.
	FlagEngineConfigDiffers = "variant %s: llmsm_engine_config states other %s than the flags, and Generate files the flags"
	// FlagCacheConfigDiffers: with Options.RecordEngineDetail, a variant's
	// vllm:cache_config_info stated a field (cacheConfigCompared) other than
	// its parameters from flags, which Generate still files. A format: the
	// variant, and the fields.
	FlagCacheConfigDiffers = "variant %s: vllm:cache_config_info states other %s than the flags, and Generate files the flags"
	// FlagGPUsFromFlags and FlagAcceleratorFromFlags: the GPU count or the
	// accelerator could not be read from kube-state-metrics.
	FlagGPUsFromFlags        = "GPUs per replica from flags: kube-state-metrics has no GPU request for a variant"
	FlagAcceleratorFromFlags = "accelerator from flags: kube-state-metrics has no node label for a variant"
	// FlagNoRollouts: a capture cannot see a rollout, so Generate files every
	// scale target as settled (not rolling out), and a variant rolled out in
	// the window reads as one that was not.
	FlagNoRollouts = "rollouts not seen: every scale target filed as not rolling out"
	// FlagMultiPodGroups: a variant runs multi-Pod groups (a LeaderWorkerSet,
	// or Pods a StatefulSet owns), whose replica spans several Pods, and
	// kube-state-metrics does not export the LeaderWorkerSet name and
	// group-index labels that say which Pods form a group: its GPUs per
	// replica are read from one Pod's request, not the group's. Where it
	// exports them, the group's GPUs are summed and nothing is flagged. A
	// format: how many variants.
	FlagMultiPodGroups = "multi-Pod groups in %d variants: GPUs per replica read from one Pod's request, not the group's"
	// NoteITLAbsentRanks: readings of the decode line of several
	// data-parallel ranks (a Pod's, or a replica's) whose ITL was unread
	// because one rank reported none, so the line learns nothing from them;
	// with too few readings the planner prices no decode knee. A
	// LeaderWorkerSet group whose Pods each run an engine is read engine by
	// engine (domain.EngineRows), so an engine that reported none costs its
	// own reading only. A format: the variant, how many readings, of how
	// many cycles.
	NoteITLAbsentRanks = "variant %s: ITL unread on %d readings over %d cycles: a data-parallel rank reported no ITL, " +
		"so the decode line learned nothing from them"
	// FlagGPUsOverride: --gpus-per-replica was given and replaces what
	// kube-state-metrics reads for a variant. A format: the variant, the
	// flag's count and kube-state-metrics'.
	FlagGPUsOverride = "variant %s: GPUs per replica %d from --gpus-per-replica, over %d from kube-state-metrics"
	// FlagVLLMVersionUnknown: no annotation, image tag or flag named the vLLM
	// release of some variants, which are read with an unknown release's
	// defaults. A format: how many variants, of how many.
	FlagVLLMVersionUnknown = "vLLM release unknown for %d of %d variants: give --vllm-version, or let kube-state-metrics " +
		"export the vllm-version annotation of Deployments (--metric-annotations-allowlist)"
	// FlagVLLMVersionMixed: a variant's Pods ran more than one release in
	// the window; the one most of them ran is used. A format: the variant,
	// that release, the others.
	FlagVLLMVersionMixed = "variant %s ran more than one vLLM release in the window: mostly %s, also %s; read as %s"
	// FlagVLLMVersionFlagIgnored: a flag names another release than the
	// workload shows, and the workload's is used, as the controller would. A
	// format: the variant, its release and where it was read, the flag's
	// release and the flag.
	FlagVLLMVersionFlagIgnored = "variant %s runs vLLM %s (from %s), not %s as %s states: the workload's is used"
	// FlagVLLMVersionFlagsDisagree: with no release from the workload,
	// --vllm-version and --engine-image's tag name different releases;
	// --vllm-version is used. A format: the variant, the two releases, the
	// one used.
	FlagVLLMVersionFlagsDisagree = "variant %s: --vllm-version %s and --engine-image (%s) disagree; read as %s, from --vllm-version"
)

// Options configure a capture.
type Options struct {
	// Prometheus is the API every query is asked of, as range queries only.
	Prometheus promv1.API
	Namespace  string
	// From and To bound the window; Step is the interval between cycles,
	// which the generated run takes as its optimize interval.
	From, To time.Time
	Step     time.Duration
	// KubeStateMetrics reads the fleet from kube-state-metrics in the same
	// Prometheus: Pods, owners, readiness, GPUs, nodes, replicas.
	KubeStateMetrics bool
	// RoleOf is every --role-of; when any is given it decides each Pod's
	// variant and role.
	RoleOf []RoleOf
	// Policy is the scaling policy's default entry; nil takes the defaults.
	Policy *config.ScalingPolicy
	// Engine is the inference engine the variants run, and EngineArgs the
	// engine's arguments, parsed as the engine parses a container's
	// (capacity.ParseEngineArgs). BatchCap, when positive, adds
	// --max-num-seqs (vLLM) or --max-running-requests (SGLang).
	//
	// PrefillEngineArgs, when not nil, is the prefill variants' arguments
	// in place of EngineArgs and BatchCap, which are then the decode and
	// aggregated variants' only: a P/D fleet runs each role with arguments
	// of its own (a step budget, a batch cap, parallelism).
	Engine            inferenceengine.Engine
	EngineArgs        []string
	PrefillEngineArgs []string
	BatchCap          int
	// GPUsPerReplica and Accelerator stand in for what kube-state-metrics
	// does not give. GPUsPerReplicaSet says GPUsPerReplica was stated, and
	// then it replaces what kube-state-metrics gives too (FlagGPUsOverride).
	GPUsPerReplica    int
	GPUsPerReplicaSet bool
	Accelerator       string
	// VLLMVersion and EngineImage stand in for the vLLM release where
	// kube-state-metrics gives none: VLLMVersion as the
	// scaling-manager.llmd.ai/vllm-version annotation would state it ("0.34"),
	// EngineImage as the engine container's image. The release decides the
	// defaults of the flags the engine leaves unset (see
	// docs/reference/vllm-versions.md); without either, and without
	// kube-state-metrics, it is unknown.
	VLLMVersion string
	EngineImage string
	// ModelConfig is the served model's config.json as the caller read it
	// (capacity.ReadModelConfigFile); the zero value is none. Kubernetes
	// does not carry it, so it is filed with every variant's engine
	// parameters, as the controller files the
	// scaling-manager.llmd.ai/model-config annotation's, and a window whose
	// variants serve more than one model refuses it (ErrInvalidOptions).
	ModelConfig capacity.ModelConfig
	// LMCacheNamespace is where LMCache's multi-process server runs, when
	// not in Namespace: its lmcache_mp_ series are checked there
	// (OptionalSeriesList). Empty is Namespace.
	LMCacheNamespace string
	// RecordEngineDetail adds what a TTFT built from its parts reads and a
	// capture otherwise leaves out (learnrec.SchemaTimings): vLLM's
	// prefill-time, decode-time and NIXL transfer-time histograms on every
	// row, and the engine configuration llmsm_engine_config and
	// vllm:cache_config_info state for each variant, once per change
	// (learnreplay.CaptureWindow.EngineConfigs). Five more range queries.
	// Off, a capture is written byte for byte as before.
	RecordEngineDetail bool
	// RecordRouterDetail adds the router's per-request token histograms to
	// every step's router latency (learnrec.SchemaRouterDetail): prompt,
	// cached-prompt and output tokens per model, and the prefix producers'
	// predicted cached tokens per producer, at the capture's step, over the
	// router's own window (collector.RouterDetailQueries). Four more range
	// queries, all in Namespace. Off, a capture is written byte for byte as
	// before.
	RecordRouterDetail bool
	// RecordRouterGate adds the router's gate to every step's input
	// (learnrec.SchemaRouterGate, domain.RouterGate): what the router's
	// series say of each model's EPPs, their builds and detectors
	// (collector.RouterGateQueries). A capture has no Kubernetes API, so
	// the router's configuration is not read. Eight more range queries,
	// all in Namespace. Off, a capture is written byte for byte as before.
	RecordRouterGate bool
	// Force captures a window of more than MaxStepQueries steps times
	// queries, or more than MaxSamples samples.
	Force bool
	// RangeQueryPoints bounds the steps of one range query; a longer window
	// is asked in parts and joined. Zero is Prometheus' bound
	// (maxPointsPerQuery); tests set it small to split a short window.
	RangeQueryPoints int
	// MaxSamples bounds the samples held in memory; zero is MaxSamples.
	// Tests set it small.
	MaxSamples int
}

// MaxStepQueries bounds a capture's steps times the queries it may ask,
// checked before any query: 12,500 steps, a little over two days at a 15 s
// step, with the 80 queries a capture with kube-state-metrics registers
// (67 without). It bounds the load on Prometheus, not memory, which grows
// with the series too (MaxSamples). A larger window needs Options.Force
// (--force).
const MaxStepQueries = 1_000_000

// MaxSamples bounds the samples a capture holds: every range query's
// samples stay in memory for the whole capture, one per series per step,
// at about 60 bytes each, so 20 million is a little over a gigabyte. The
// count is taken as the answers arrive, and the capture stops at the first
// answer past it. A larger capture needs Options.Force (--force).
const MaxSamples = 20_000_000

// The errors a capture fails with, by whose fault it is (IsInputError).
var (
	// ErrInvalidOptions is a capture's options that cannot be captured: no
	// namespace, a step that is not positive, a window that ends first...
	ErrInvalidOptions = errors.New("invalid capture options")
	// ErrNoRoleMap is a capture with neither --kube-state-metrics nor
	// --role-of: nothing can tell a prefill Pod from a decode one.
	ErrNoRoleMap = errors.New("cannot tell prefill from decode pods: pass --kube-state-metrics, or --role-of ROLE=SELECTOR")
	// ErrRoleOverlap is --role-of selectors that can pick the same Pod: two
	// whose inferred Pod-name prefixes nest, or a Pod two selectors match.
	ErrRoleOverlap = errors.New("--role-of selectors overlap")
	// ErrWindowTooLarge is a window of more steps times queries than
	// MaxStepQueries, or more samples than MaxSamples, without Force.
	ErrWindowTooLarge = errors.New("the window is too large")
	// ErrNothingAttributed is a window in which no Pod the role map
	// attributes had a KV-cache series: the namespace, the window or the
	// selectors are wrong.
	ErrNothingAttributed = errors.New("no Pod the role map attributes had a KV-cache series")
	// ErrQueryFailed is a range query Prometheus failed: not the caller's
	// input, but the server's limit, load or reach.
	ErrQueryFailed = errors.New("a range query failed")
	// ErrPrometheusAccess is a range query refused for its credentials: a
	// 401 (no token, or one expired or revoked) or a 403 (a token not
	// allowed to read the data source), as a Grafana data-source proxy
	// answers. It is an access error, never a series that is absent.
	ErrPrometheusAccess = errors.New("access to Prometheus refused")
	// ErrGrafanaSession marks an ErrPrometheusAccess refused to a Grafana
	// session cookie rather than a token: its message says what to do, and
	// the token's advice does not apply.
	ErrGrafanaSession = errors.New("the Grafana session was refused")
)

// IsInputError reports whether err is the caller's input at fault (the
// options, the role map, the window), rather than Prometheus: cmd/capacity-planner
// exits 2 for one and 1 for any other.
func IsInputError(err error) bool {
	for _, input := range []error{ErrInvalidOptions, ErrNoRoleMap, ErrRoleOverlap, ErrWindowTooLarge, ErrNothingAttributed} {
		if errors.Is(err, input) {
			return true
		}
	}
	return false
}

// Summary is what a capture wrote.
type Summary struct {
	// Steps is the window's steps, and Cycles the cycle lines written: one
	// per model per step at which the model had a variant.
	Steps, Cycles int
	// Rows is the replica rows the cycles hold.
	Rows int
	// Variants is the window line's variants, and Flags its caveats.
	Variants []learnreplay.CaptureVariant
	Flags    []string
	// Notes is what the cycles showed that the window line does not
	// record (NoteITLAbsentRanks).
	Notes []string
	// Optional is every optional series checked (OptionalSeriesList), as
	// the window line records it.
	Optional []learnreplay.CaptureSeries
	// EngineConfigs is how many engine configuration entries the window
	// line holds (Options.RecordEngineDetail); 0 without the option.
	EngineConfigs int
	// Controller is the controller's series
	// (ControllerSeries), each as the window line records it.
	Controller []learnreplay.CaptureSeries
	// ControllerVariants is how each name the controller published by
	// was matched to a variant, as the window line records it.
	ControllerVariants []learnreplay.CaptureScaler
	// RangeQueries is how many range queries were asked, the optional
	// series' and the controller's included, and Samples how many samples
	// their answers held.
	RangeQueries, Samples int
}

// validate is check, its errors marked ErrInvalidOptions.
func (o *Options) validate() error {
	if err := o.check(); err != nil {
		if errors.Is(err, ErrNoRoleMap) || errors.Is(err, ErrRoleOverlap) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrInvalidOptions, err)
	}
	return nil
}

func (o *Options) check() error {
	switch {
	case o.Prometheus == nil:
		return errors.New("no Prometheus")
	case o.Namespace == "":
		return errors.New("no namespace")
	case o.Step <= 0:
		return fmt.Errorf("step %v is not positive", o.Step)
	case o.Step%time.Millisecond != 0:
		return fmt.Errorf("step %v is not a whole number of milliseconds, which is what Prometheus keeps", o.Step)
	case o.From.IsZero() || o.To.IsZero():
		return errors.New("the window needs both ends")
	case o.To.Before(o.From):
		return fmt.Errorf("the window ends (%s) before it starts (%s)", o.To.Format(time.RFC3339), o.From.Format(time.RFC3339))
	case !o.KubeStateMetrics && len(o.RoleOf) == 0:
		return ErrNoRoleMap
	case o.BatchCap < 0:
		return fmt.Errorf("batch cap %d is negative", o.BatchCap)
	case o.GPUsPerReplica < 0:
		return fmt.Errorf("GPUs per replica %d is negative", o.GPUsPerReplica)
	case o.VLLMVersion != "" && !capacity.ParseVLLMVersion(o.VLLMVersion).Known():
		return fmt.Errorf("vLLM version %q is not a release such as 0.34", o.VLLMVersion)
	}
	return CheckRoleOf(o.RoleOf)
}

// CheckRoleOf refuses --role-of selectors whose inferred Pod-name prefixes
// nest: app=qwen infers "qwen-", which also begins every "qwen-prefill-"
// Pod, so the first selector would claim the second's Pods (and the
// router's, "qwen-epp-"). A Pod both selectors match by their labels is
// refused when it is read (fleet attribute).
func CheckRoleOf(roles []RoleOf) error {
	for i, a := range roles {
		for j, b := range roles {
			if i != j && a.prefix != "" && b.prefix != "" && strings.HasPrefix(b.prefix, a.prefix) {
				return fmt.Errorf("%w: %s infers the Pod-name prefix %q, which also begins %s's %q; select by labels "+
					"(--kube-state-metrics with --metric-labels-allowlist) or name prefixes that do not nest",
					ErrRoleOverlap, a, a.prefix, b, b.prefix)
			}
		}
	}
	return nil
}

// stepClock is the collector's clock: the step being collected.
type stepClock struct{ at time.Time }

func (c *stepClock) Now() time.Time                  { return c.at }
func (c *stepClock) Since(t time.Time) time.Duration { return c.at.Sub(t) }

// variantInfo is what the window says of one variant.
type variantInfo struct {
	model, role string
	// labelled is whether role was stated: kube-state-metrics' role label,
	// or a --role-of, matched on the labels or by Pod name. A stated role
	// wins over the Pods' engine signals; only a variant with none takes
	// the role they read (resolveRoles).
	labelled bool
	// gpus counts the variant's Pods by their GPU request, accels its Pods'
	// accelerators and accelMiB their GPUs' memory in MiB; empty without
	// kube-state-metrics.
	gpus     map[int]int
	accels   map[string]int
	accelMiB map[int]int
	// configs counts its Pods' Deployments' scaling-manager.llmd.ai/model-config
	// annotations; empty without kube-state-metrics, or where it does not
	// export the annotation.
	configs map[string]int
	// images counts its Pods' images whose tag names a vLLM release
	// (capacity.VLLMVersionFromImage), and versions its Deployments'
	// scaling-manager.llmd.ai/vllm-version annotations; both empty without
	// kube-state-metrics.
	images, versions map[string]int
	// multiPod is whether kube-state-metrics shows its Pods in multi-Pod
	// groups, and ungrouped whether it shows one without the labels that
	// name its group (FlagMultiPodGroups).
	multiPod, ungrouped bool
}

// windowScan is the first pass over the window: every variant whose Pods
// have a KV series, its model, and the steps at which it had one.
type windowScan struct {
	variants map[string]*variantInfo
	// live is, per step, the variants with a KV series then.
	live map[time.Time]map[string]bool
	// engines is every Pod with a KV series at some step of the window: the
	// engine Pods, which a variant's replicas are counted from. A Pod a
	// selector picks that never had one (the router's, say) is not a
	// replica.
	engines map[string]bool
	// pods is each engine Pod's variant, for the series a capture reads per
	// variant from its Pods (checkSpecTokens).
	pods map[string]string
	// inferred and noRoleLabel are the role map's caveats, and ksmGaps the
	// steps at which kube-state-metrics listed no Pod.
	inferred, noRoleLabel bool
	ksmGaps               int
	// unattributed is every Pod with a KV series the role map gave no
	// variant, by name, for the error that says how to give it one.
	unattributed map[string]*pod
	// configs is the engine configurations the window's metrics stated,
	// read only with Options.RecordEngineDetail; nil without.
	configs *engineConfigRuns
}

// roleLabelKeys are the Pod labels a --role-of selector can pick a role by,
// in the order a hint names them.
var roleLabelKeys = []string{variantmeta.RoleLabel, constants.DisaggregatedSetRoleLabelKey,
	constants.DisaggregatedSetNameLabelKey, lwsv1.SetNameLabelKey}

// unattributedHint says what the Pods with a KV series and no variant are,
// for ErrNothingAttributed: how many, their owner, the role labels
// kube-state-metrics exports for them, and a --role-of that would pick them.
func (s *windowScan) unattributedHint() string {
	if len(s.unattributed) == 0 {
		return ""
	}
	names := slices.Sorted(maps.Keys(s.unattributed))
	p := s.unattributed[names[0]]
	hint := fmt.Sprintf("; %d Pods with one have no variant, %s among them", len(names), p.name)
	if p.ownerKind != "" {
		hint += ", owned by a " + p.ownerKind
	}
	var found []string
	selector := ""
	for _, k := range roleLabelKeys {
		if v, ok := p.labels[ksmLabelName(k)]; ok && v != "" {
			found = append(found, k+"="+v)
			if _, err := ParseRoleOf(v + "=" + k + "=" + v); selector == "" && err == nil &&
				(k == variantmeta.RoleLabel || k == constants.DisaggregatedSetRoleLabelKey) {
				selector = "--role-of " + v + "=" + k + "=" + v
			}
		}
	}
	if len(found) == 0 {
		return hint + ", with no role label in kube-state-metrics: pass --role-of ROLE=SELECTOR for each role " +
			"(or export the Pods' labels with --metric-labels-allowlist)"
	}
	if selector == "" {
		selector = "--role-of ROLE=SELECTOR"
	}
	return hint + ", labelled " + strings.Join(found, ", ") + ": pass " + selector + " and one for each other role"
}

// Capture captures the window opts names and writes it to w, gzipped: the
// start line, the window line and one cycle line per model per step
// (learnreplay.CaptureWindow, learnreplay.CaptureCycle), which
// learnreplay.Replay in Generate mode plays through the analyzers.
//
// Every row is built by the collector itself
// (collector.ReplicaMetricsCollector), from its own query templates, as of
// each step: each template's PromQL is asked once as a range query over the
// window (windowAPI) and each step reads the samples evaluated at it. Every
// query is a range query: a capture reads, and writes nothing.
//
// Every query is required: one that fails stops the capture, naming the
// query, at once. A failed query leaves its field absent at every step of
// the window, and a capture cannot tell that from a field the window did
// not have, so a capture that went on would hand Generate inputs a
// controller never read, with nothing to say so. The usual failure is a
// limit (query.max-samples, a timeout) on a histogram over many steps; a
// shorter window or a longer step fits under it.
func Capture(ctx context.Context, opts Options, w io.Writer) (*Summary, error) {
	// Prometheus keeps milliseconds: a start finer than that is asked at
	// the millisecond below it and every step would read off the grid.
	opts.From, opts.To = opts.From.Truncate(time.Millisecond), opts.To.Truncate(time.Millisecond)
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if opts.Engine != inferenceengine.EngineSGLang {
		opts.Engine = inferenceengine.EngineVLLM
	}
	if opts.GPUsPerReplica == 0 {
		opts.GPUsPerReplica = 1
	}
	ctx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	api := newWindowAPI(opts.Prometheus, opts.From, opts.To, opts.Step, opts.RangeQueryPoints, abort)
	api.maxSamples = opts.MaxSamples
	if api.maxSamples <= 0 {
		api.maxSamples = MaxSamples
	}
	if opts.Force {
		api.maxSamples = 0
	}
	src := promsource.NewPrometheusSource(ctx, api, promsource.PrometheusSourceConfig{DefaultTTL: time.Second})
	defer src.Close()
	registry := source.NewSourceRegistry()
	if err := registry.Register("prometheus", src); err != nil {
		return nil, err
	}
	registerQueries(registry)

	steps := windowSteps(opts.From, opts.To, opts.Step)
	queries := len(src.QueryList().List())
	if opts.RecordEngineDetail {
		// The engine configuration's two series (engine_config.go).
		queries += 2
	} else {
		// Registered, and not asked without the option.
		queries -= len(collector.TimingQueries())
	}
	if !opts.RecordRouterDetail {
		// Registered, and not asked without the option.
		queries -= len(collector.RouterDetailQueries())
	}
	if !opts.RecordRouterGate {
		// Registered, and not asked without the option.
		queries -= len(collector.RouterGateQueries())
	}
	if opts.KubeStateMetrics {
		queries += reflect.TypeFor[KSM]().NumField()
	}
	if n := len(steps) * queries; n > MaxStepQueries && !opts.Force {
		return nil, fmt.Errorf("%w: %d steps times %d queries is %d, over the %d a capture asks without --force; "+
			"shorten the window or lengthen the step", ErrWindowTooLarge, len(steps), queries, n, MaxStepQueries)
	}
	scan, err := scanWindow(ctx, api, src, opts, steps)
	if err != nil {
		return nil, captureErr(api, err)
	}
	variants, flags := windowVariants(scan, opts)
	if len(variants) == 0 {
		return nil, fmt.Errorf("%w, in namespace %s from %s to %s%s", ErrNothingAttributed,
			opts.Namespace, opts.From.Format(time.RFC3339), opts.To.Format(time.RFC3339), scan.unattributedHint())
	}
	if err := fileModelConfig(variants, opts.ModelConfig); err != nil {
		return nil, err
	}
	start, err := captureStart(opts)
	if err != nil {
		return nil, err
	}
	// The optional series are checked, never required: one the window does
	// not hold, or whose query fails, is recorded so and the capture goes on.
	optional, optQueries, optSamples, err := checkOptional(ctx, opts, api.maxSamples)
	if err != nil {
		return nil, captureErr(api, err)
	}
	// The controller's series, read the same way: absent or
	// unreadable is recorded so, and the cycles carry no figure for it.
	controller, ctlQueries, ctlSamples, err := checkController(ctx, opts, api.maxSamples)
	if err != nil {
		return nil, captureErr(api, err)
	}
	optQueries, optSamples = optQueries+ctlQueries, optSamples+ctlSamples
	// Each variant's speculative decoding, from its own spec-decode
	// counters: the stand-in its parameters are parsed from states none
	// unless --engine-args does (spec_tokens.go).
	spec, specFlags, specQueries, specSamples, err := checkSpecTokens(ctx, opts, scan.pods, api.maxSamples)
	if err != nil {
		return nil, captureErr(api, err)
	}
	optQueries, optSamples = optQueries+specQueries, optSamples+specSamples

	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	sum := &Summary{Steps: len(steps), Optional: optional, Controller: controller.series}
	byKey := map[string]learnreplay.CaptureVariant{}
	models := map[string][]string{}
	for _, v := range variants {
		byKey[v.Name] = v
		models[v.ModelID] = append(models[v.ModelID], v.Name)
	}
	clk := &stepClock{}
	// absentITL counts, per variant, the readings of the decode line, a
	// row as the line reads it (domain.EngineRows), that read no ITL because
	// one of their ranks had none (itlAbsentRank).
	absentITL := map[string]int{}
	// The cycles are held until the window is read: the window line, written
	// first, carries each variant's role, and an unlabelled variant's role is
	// read from its Pods' engine signals over every cycle (resolveRoles).
	// What is held is the capture itself, uncompressed: every cycle's rows,
	// one per engine Pod per step. The step count is bounded by
	// MaxStepQueries unless --force, so a capture holds at most
	// MaxStepQueries / queries steps of the fleet's Pods; the signals are
	// tallied as the cycles arrive, so the rows are not held twice.
	var captured []stepCycle
	tally := domain.RoleTally{}
	for _, at := range steps {
		if ctx.Err() != nil {
			return nil, captureErr(api, context.Cause(ctx))
		}
		api.setStep(at)
		clk.at = at
		cycles, err := captureStep(ctx, api, src, opts, clk, scan, byKey, models)
		if err == nil {
			// The collector reads a failed query as an absent field, and
			// goes on: the failure is the window's.
			err = api.failure()
		}
		if err != nil {
			return nil, fmt.Errorf("step %s: %w", at.Format(time.RFC3339), captureErr(api, err))
		}
		for _, c := range cycles {
			captured = append(captured, stepCycle{at: at, cycle: c})
			tally.Observe(c.Input.ReplicaMetrics...)
			sum.Cycles++
			sum.Rows += len(c.Input.ReplicaMetrics)
			for _, r := range domain.EngineRows(c.Input.ReplicaMetrics) {
				if itlAbsentRank(r) {
					absentITL[r.VariantName]++
				}
			}
		}
	}
	for _, v := range slices.Sorted(maps.Keys(absentITL)) {
		sum.Notes = append(sum.Notes, fmt.Sprintf(NoteITLAbsentRanks, v, absentITL[v], sum.Cycles))
	}
	if notes, changed := scan.resolveRoles(tally); changed || len(notes) > 0 {
		if changed {
			variants, flags = windowVariants(scan, opts)
			setCycleRoles(captured, variants)
		}
		flags = append(flags, notes...)
	}
	flags = append(flags, specFlags...)
	flags = append(flags, applySpecTokens(variants, spec)...)
	var configs []learnreplay.CaptureEngineConfig
	if scan.configs != nil {
		configs = scan.configs.runs()
		sum.EngineConfigs = len(configs)
		flags = append(flags, engineConfigFlags(configs, variants)...)
	}
	for _, why := range setReplicaBounds(captured, controller.targets) {
		flags = append(flags, why+"; the replayed controller applies no ScaledObject floor or ceiling")
	}
	sum.Variants, sum.Flags = variants, flags
	sum.ControllerVariants = setControllerReadings(captured, controller, variants)

	window := learnreplay.CaptureWindow{
		Namespace: opts.Namespace, From: opts.From, To: opts.To, Step: opts.Step,
		Roles: roleSource(opts), Flags: flags, Variants: variants, Optional: optional,
		EngineConfigs: configs,
		Controller:    controller.series, ControllerVariants: sum.ControllerVariants,
	}
	rec := learnrec.New(gz, 0)
	rec.Record(learnrec.KindStart, opts.From, start)
	rec.Record(learnreplay.KindCaptureWindow, opts.From, window)
	for _, c := range captured {
		rec.Record(learnreplay.KindCaptureCycle, c.at, c.cycle)
	}
	if err := rec.Err(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	sum.RangeQueries, sum.Samples = api.ranges()+optQueries, api.held()+optSamples
	return sum, nil
}

// windowSteps is from, from + step, ... up to to.
func windowSteps(from, to time.Time, step time.Duration) []time.Time {
	var out []time.Time
	for at := from; !at.After(to); at = at.Add(step) {
		out = append(out, at)
	}
	return out
}

// registerQueries registers every query a capture asks besides
// kube-state-metrics': the ones the engine registers
// (steadystate.NewEngine) and the one cmd/main registers whatever the
// analyzers. The metrics they read are listed for operators in
// docs/guides/capacity-planner/metrics.md, which a test keeps in step.
func registerQueries(registry *source.SourceRegistry) {
	registration.RegisterSaturationQueries(registry)
	registration.RegisterQueueingModelQueries(registry)
	registration.RegisterSLOQueries(registry)
	registration.RegisterFlowControlPoolQueries(registry)
	registration.RegisterContainerResourceQueries(registry)
	registration.RegisterAlwaysOnQueries(registry)
}

// captureErr is the error a capture fails with: the window's failed query
// when one failed, whatever err its abort caused downstream (a cancelled
// context, say); err otherwise.
func captureErr(api *windowAPI, err error) error {
	failed := api.failure()
	switch {
	case failed == nil:
		return err
	case errors.Is(failed, ErrWindowTooLarge):
		return failed
	case errors.Is(failed, ErrGrafanaSession):
		return fmt.Errorf("%w: %w", ErrQueryFailed, failed)
	case errors.Is(failed, ErrPrometheusAccess):
		return fmt.Errorf("%w: %w (the bearer token is missing, expired or not allowed to read this data source: "+
			"a Grafana data source needs a service-account token with the Viewer role on it)", ErrQueryFailed, failed)
	}
	return fmt.Errorf("%w: %w (every query a capture asks is required: shorten the window, lengthen the step, "+
		"or raise the server's limit)", ErrQueryFailed, failed)
}

// roleSource names where the role map came from.
func roleSource(opts Options) string {
	var parts []string
	if opts.KubeStateMetrics {
		parts = append(parts, "kube-state-metrics")
	}
	if len(opts.RoleOf) > 0 {
		parts = append(parts, "role-of")
	}
	return strings.Join(parts, "+")
}

// kvQuery is the collector's KV-cache query for the namespace: the series
// that define the fleet (collector extractPodMetrics).
func kvQuery(src source.MetricsSource, opts Options) (string, error) {
	name := registration.EngineQuery(opts.Engine, registration.QueryKvCacheUsage)
	return src.QueryList().Build(name, map[string]string{source.ParamNamespace: source.EscapePromQLValue(opts.Namespace)})
}

// scanWindow finds every variant over the window: the Pods with a KV
// series, attributed by the role map, and their models.
func scanWindow(ctx context.Context, api *windowAPI, src source.MetricsSource, opts Options, steps []time.Time) (*windowScan, error) {
	q, err := kvQuery(src, opts)
	if err != nil {
		return nil, err
	}
	scan := &windowScan{variants: map[string]*variantInfo{}, live: map[time.Time]map[string]bool{},
		engines: map[string]bool{}, pods: map[string]string{}, unattributed: map[string]*pod{}}
	if opts.RecordEngineDetail {
		scan.configs = newEngineConfigRuns()
	}
	sawRoleLabel := false
	for _, at := range steps {
		api.setStep(at)
		f, err := fleetAt(ctx, api, opts.Namespace, opts.KubeStateMetrics, opts.RoleOf)
		if err != nil {
			return nil, err
		}
		val, _, _, err := api.Query(ctx, q, at)
		if err != nil {
			return nil, err
		}
		vec, _ := val.(model.Vector)
		live := map[string]bool{}
		for _, s := range vec {
			name := string(s.Metric["pod"])
			if name == "" {
				name = string(s.Metric["pod_name"])
			}
			p := f.lookup(name)
			if p != nil && len(p.overlap) > 1 {
				return nil, overlapErr(p)
			}
			modelID := string(s.Metric["model_name"])
			if p != nil && p.variant == "" && modelID != "" {
				scan.unattributed[name] = p
			}
			if p == nil || p.variant == "" || modelID == "" {
				continue
			}
			live[p.variant] = true
			scan.engines[name] = true
			scan.pods[name] = p.variant
			v := scan.variants[p.variant]
			if v == nil {
				v = &variantInfo{model: modelID, role: p.role, gpus: map[int]int{}, accels: map[string]int{},
					accelMiB: map[int]int{}, configs: map[string]int{}, images: map[string]int{}, versions: map[string]int{}}
				scan.variants[p.variant] = v
			}
			scan.inferred = scan.inferred || p.inferred
			v.labelled = v.labelled || p.role != ""
			if p.ksm {
				v.multiPod = v.multiPod || p.inGroup()
				v.ungrouped = v.ungrouped || (p.inGroup() && p.group() == "")
				if gpus := f.replicaGPUs(p); gpus > 0 {
					v.gpus[gpus]++
				}
				if a := f.nodeAccel[p.node]; a != "" {
					v.accels[a]++
				}
				if mib := f.nodeAccelMiB[p.node]; mib > 0 {
					v.accelMiB[mib]++
				}
				if c := f.modelConfig[p.deployment]; c != "" {
					v.configs[c]++
				}
				if image := engineImageOf(p.images); image != "" {
					v.images[image]++
				}
				if a := f.vllmVersion[p.deployment]; capacity.ParseVLLMVersion(a).Known() {
					v.versions[a]++
				}
			}
			if p.role != "" && len(opts.RoleOf) == 0 {
				sawRoleLabel = true
			}
		}
		scan.live[at] = live
		if scan.configs != nil {
			seen, err := engineConfigsAt(ctx, api, f, opts, scan.variants, at)
			if err != nil {
				return nil, err
			}
			scan.configs.observe(at, seen)
		}
		if opts.KubeStateMetrics && len(f.pods) == 0 {
			scan.ksmGaps++
		}
	}
	scan.noRoleLabel = opts.KubeStateMetrics && len(opts.RoleOf) == 0 && !sawRoleLabel
	return scan, nil
}

// mostCommon is the key counts holds most often, the least on a tie; ok is
// false for none.
func mostCommon[K int | string](counts map[K]int) (best K, ok bool) {
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		if !ok || counts[k] > counts[best] {
			best, ok = k, true
		}
	}
	return best, ok
}

// stepCycle is one captured cycle and the step it was captured at.
type stepCycle struct {
	at    time.Time
	cycle learnreplay.CaptureCycle
}

// resolveRoles reads each variant's role from its Pods' engine signals in
// tally, every cycle's (domain.RoleTally.Read), as the controller does with
// its switch on (domain.ResolveRole): a variant with a stated role (a label
// or a --role-of) keeps it, and a note says where the signals read another;
// one with none takes the role the signals read, and a note names the
// evidence, Pod by Pod. changed is whether any variant's role changed.
func (scan *windowScan) resolveRoles(tally domain.RoleTally) (notes []string, changed bool) {
	labels := map[string]domain.RoleLabel{}
	for name, info := range scan.variants {
		if info.labelled {
			labels[name] = domain.RoleLabel{ModelID: info.model, Role: info.role}
		}
	}
	readings := tally.Read(labels)
	for _, name := range slices.Sorted(maps.Keys(scan.variants)) {
		info := scan.variants[name]
		role, note := domain.ResolveRole(name, info.role, info.labelled, readings[name])
		if note != "" {
			notes = append(notes, note)
		}
		if role != info.role {
			info.role, changed = role, true
		}
	}
	return notes, changed
}

// setCycleRoles sets each cycle's variant states' roles to the window
// line's variants'.
func setCycleRoles(cycles []stepCycle, variants []learnreplay.CaptureVariant) {
	roles := make(map[string]string, len(variants))
	for _, v := range variants {
		roles[v.Name] = v.Role
	}
	for _, c := range cycles {
		for i := range c.cycle.Input.VariantStates {
			vs := &c.cycle.Input.VariantStates[i]
			if role, ok := roles[vs.VariantName]; ok {
				vs.Role = role
			}
		}
	}
}

// windowVariants is the window line's variants, in name order, and the
// capture's caveats.
func windowVariants(scan *windowScan, opts Options) ([]learnreplay.CaptureVariant, []string) {
	var flags []string
	gpusFromFlags, accelFromFlags := false, false
	multiPod, unknownRelease := 0, 0
	out := make([]learnreplay.CaptureVariant, 0, len(scan.variants))
	for _, name := range slices.Sorted(maps.Keys(scan.variants)) {
		info := scan.variants[name]
		if info.multiPod && info.ungrouped {
			multiPod++
		}
		gpus, ok := mostCommon(info.gpus)
		switch {
		case !ok:
			gpus, gpusFromFlags = opts.GPUsPerReplica, opts.KubeStateMetrics
		case opts.GPUsPerReplicaSet && gpus != opts.GPUsPerReplica:
			flags = append(flags, fmt.Sprintf(FlagGPUsOverride, name, opts.GPUsPerReplica, gpus))
			gpus = opts.GPUsPerReplica
		}
		accel, ok := mostCommon(info.accels)
		if !ok {
			accel, accelFromFlags = opts.Accelerator, opts.KubeStateMetrics
		}
		rel, relFlags := releaseOf(name, info, opts)
		flags = append(flags, relFlags...)
		// The model config the controller reads (the annotation), read as
		// the controller reads it, off the stand-in's annotations.
		config, _ := mostCommon(info.configs)
		st := scaleTargetOf(opts, name, info.model, info.role, gpus, accel, rel, config)
		params := capacity.ParseEngineArgsOn(inferenceengine.Detect(st), st, accel)
		if params.Engine == inferenceengine.EngineVLLM {
			switch {
			case !opts.argsGiven(info.role):
				var stated []string
				if opts.BatchCap > 0 {
					stated = append(stated, "max_num_seqs")
				}
				params.NoteArgsUnread(stated...)
				flags = append(flags, fmt.Sprintf(FlagEngineArgsUnread, name, info.role))
			case opts.argsBorrowed(info.role):
				// The decode role's arguments, batch cap and all, stand in
				// for a prefill engine nobody described.
				params.NoteArgsUnread()
				flags = append(flags, fmt.Sprintf(FlagPrefillArgsBorrowed, name))
			}
		}
		if params.VLLMVersion.Known() {
			params.VLLMVersionFrom = rel.from
		} else if params.Engine == inferenceengine.EngineVLLM {
			unknownRelease++
		}
		mib, _ := mostCommon(info.accelMiB)
		out = append(out, learnreplay.CaptureVariant{
			ModelID: info.model, Name: name, Role: info.role, Accelerator: accel, GpuCount: gpus,
			AcceleratorMiB: mib, Params: params,
		})
	}
	if scan.inferred {
		flags = append(flags, FlagRolesInferred)
	}
	if !opts.KubeStateMetrics {
		flags = append(flags, FlagNoReadiness)
	}
	if scan.noRoleLabel {
		flags = append(flags, FlagNoRoleLabel)
	}
	if scan.ksmGaps > 0 {
		flags = append(flags, fmt.Sprintf(FlagKSMGaps, scan.ksmGaps, len(scan.live)))
	}
	flags = append(flags, FlagParamsFromFlags)
	if gpusFromFlags {
		flags = append(flags, FlagGPUsFromFlags)
	}
	if accelFromFlags {
		flags = append(flags, FlagAcceleratorFromFlags)
	}
	if multiPod > 0 {
		flags = append(flags, fmt.Sprintf(FlagMultiPodGroups, multiPod))
	}
	if unknownRelease > 0 {
		flags = append(flags, fmt.Sprintf(FlagVLLMVersionUnknown, unknownRelease, len(out)))
	}
	flags = append(flags, FlagNoRollouts)
	return out, flags
}

// Where a capture's flags gave a variant's vLLM release
// (capacity.EngineParams.VLLMVersionFrom); a release kube-state-metrics gave
// is capacity.VLLMVersionFromAnnotation or capacity.VLLMVersionFromImageTag.
const (
	VLLMVersionFromFlag        = "--vllm-version"
	VLLMVersionFromEngineImage = "--engine-image"
)

// release is the image and the vllm-version annotation a variant's stand-in
// Deployment carries, and where the release they name came from ("" when
// they name none).
type release struct {
	image, annotation, from string
}

// releaseOf is the release of a variant's engine: what kube-state-metrics
// shows its workload running, read as the controller reads it (the
// annotation, then the image tag), else what the flags state
// (--vllm-version, then --engine-image's tag). Where the window's Pods ran
// more than one, the one most of them did. SGLang has no release to read.
//
// The flags it returns say what was passed over in silence otherwise: a
// variant that ran more than one release in the window
// (FlagVLLMVersionMixed), and a flag that names another release than the
// workload shows (FlagVLLMVersionFlagIgnored).
func releaseOf(name string, info *variantInfo, opts Options) (release, []string) {
	image := opts.EngineImage
	if opts.Engine == inferenceengine.EngineSGLang {
		// No release to read, but the image is the engine's, fingerprinted
		// as the controller fingerprints it.
		if live, ok := mostCommon(info.images); ok {
			image = live
		}
		return release{image: image}, nil
	}
	versions := releasesOf(info.versions, capacity.ParseVLLMVersion)
	tagged := releasesOf(info.images, capacity.VLLMVersionFromImage)
	var rel release
	var seen map[capacity.VLLMVersion]int
	var used capacity.VLLMVersion
	switch {
	case len(versions) > 0:
		used, seen = mostCommonRelease(versions), versions
		rel = release{annotation: used.String(), from: capacity.VLLMVersionFromAnnotation}
		if live, ok := mostCommon(info.images); ok {
			image = live
		}
		rel.image = image
	case len(tagged) > 0:
		used, seen = mostCommonRelease(tagged), tagged
		// The image most Pods ran of the release most Pods ran.
		rel = release{image: mostCommonNaming(info.images, used), from: capacity.VLLMVersionFromImageTag}
	default:
		if live, ok := mostCommon(info.images); ok {
			image = live
		}
		return flagsRelease(name, image, opts)
	}
	var flags []string
	if len(seen) > 1 {
		var also []string
		for _, v := range slices.SortedFunc(maps.Keys(seen), compareReleases) {
			if v != used {
				also = append(also, v.String())
			}
		}
		flags = append(flags, fmt.Sprintf(FlagVLLMVersionMixed, name, used.String(), strings.Join(also, ", "), used.String()))
	}
	for _, f := range []struct {
		flag    string
		release capacity.VLLMVersion
	}{
		{VLLMVersionFromFlag, capacity.ParseVLLMVersion(opts.VLLMVersion)},
		{VLLMVersionFromEngineImage, capacity.VLLMVersionFromImage(opts.EngineImage)},
	} {
		if f.release.Known() && f.release != used {
			flags = append(flags, fmt.Sprintf(FlagVLLMVersionFlagIgnored, name, used.String(), rel.from,
				f.release.String(), f.flag))
		}
	}
	return rel, flags
}

// engineImageOf is the image of a Pod's engine container, as far as
// kube-state-metrics, which exports no launch command, can tell: the one
// image whose vllm-openai tag names a release, else the Pod's only image;
// "" when neither picks one. So a single-container Pod on an llm-d image is
// fingerprinted by that image, as the controller fingerprints it, and a Pod
// whose sidecars hide the engine is read as naming no image.
func engineImageOf(images []string) string {
	var tagged []string
	for _, image := range images {
		if capacity.VLLMVersionFromImage(image).Known() {
			tagged = append(tagged, image)
		}
	}
	switch {
	case len(tagged) == 1:
		return tagged[0]
	case len(tagged) == 0 && len(images) == 1:
		return images[0]
	}
	return ""
}

// flagsRelease is the release the flags state where the workload shows none:
// --vllm-version, else --engine-image's tag. Two flags that name different
// releases are flagged (FlagVLLMVersionFlagsDisagree): --vllm-version wins,
// as the annotation it stands for wins over a tag.
func flagsRelease(name, image string, opts Options) (release, []string) {
	stated := capacity.ParseVLLMVersion(opts.VLLMVersion)
	tag := capacity.VLLMVersionFromImage(opts.EngineImage)
	switch {
	case stated.Known():
		rel := release{image: image, annotation: opts.VLLMVersion, from: VLLMVersionFromFlag}
		if tag.Known() && tag != stated {
			return rel, []string{fmt.Sprintf(FlagVLLMVersionFlagsDisagree, name, stated.String(), tag.String(), stated.String())}
		}
		return rel, nil
	case capacity.VLLMVersionFromImage(image).Known():
		return release{image: image, from: VLLMVersionFromEngineImage}, nil
	}
	return release{image: image}, nil
}

// mostCommonRelease is the release counts holds most often, the newest on
// a tie.
func mostCommonRelease(counts map[capacity.VLLMVersion]int) capacity.VLLMVersion {
	var best capacity.VLLMVersion
	for _, v := range slices.SortedFunc(maps.Keys(counts), compareReleases) {
		if !best.Known() || counts[v] > counts[best] {
			best = v
		}
	}
	return best
}

// mostCommonNaming is the image counts holds most often among those whose
// tag names release v, the first in order on a tie.
func mostCommonNaming(counts map[string]int, v capacity.VLLMVersion) string {
	naming := map[string]int{}
	for image, n := range counts {
		if capacity.VLLMVersionFromImage(image) == v {
			naming[image] = n
		}
	}
	image, _ := mostCommon(naming)
	return image
}

// releasesOf is how many of counts' entries name each release, as read reads
// it; an entry that names none is left out.
func releasesOf(counts map[string]int, read func(string) capacity.VLLMVersion) map[capacity.VLLMVersion]int {
	out := map[capacity.VLLMVersion]int{}
	for s, n := range counts {
		if v := read(s); v.Known() {
			out[v] += n
		}
	}
	return out
}

// compareReleases orders releases newest first.
func compareReleases(a, b capacity.VLLMVersion) int {
	if a.Major != b.Major {
		return b.Major - a.Major
	}
	return b.Minor - a.Minor
}

// argsFor is the engine arguments a variant of role runs where they are
// the role's own (Options.PrefillEngineArgs), ok false where the role takes
// EngineArgs and BatchCap.
func (o Options) argsFor(role string) ([]string, bool) {
	if domain.CanonicalRole(role) == domain.RolePrefill && o.PrefillEngineArgs != nil {
		return o.PrefillEngineArgs, true
	}
	return nil, false
}

// argsGiven says a variant of role runs arguments the operator stated: its
// role's own (Options.PrefillEngineArgs, even empty, the engine's defaults
// stated), or EngineArgs where those are not empty. Without them every
// engine field is vLLM's default standing in for one nobody read.
func (o Options) argsGiven(role string) bool {
	if _, ok := o.argsFor(role); ok {
		return true
	}
	return len(o.EngineArgs) > 0
}

// argsBorrowed says a variant of role runs the decode role's arguments
// for want of its own: a prefill variant with EngineArgs given and no
// PrefillEngineArgs. A prefill engine is seldom run as decode is (a lab
// P/D fleet ran prefill at a step budget of 65536 tokens where decode ran
// 8192), so what those arguments set is a guess, not a reading.
func (o Options) argsBorrowed(role string) bool {
	return domain.CanonicalRole(role) == domain.RolePrefill && o.PrefillEngineArgs == nil && len(o.EngineArgs) > 0
}

// scaleTargetOf is a Deployment that stands for a variant's workload: the
// engine and its arguments (the role's, Options.argsFor), the GPUs, the
// accelerator, the release and the model config annotation (modelConfig,
// "" for none). The
// engine parameters are parsed from it as the engine parses a real one, and
// the collector detects the engine from it.
func scaleTargetOf(opts Options, variant, modelID, role string, gpus int, accel string, rel release,
	modelConfig string) scaletarget.ScaleTargetAccessor {
	// The image is never pulled: this Deployment is never applied. The
	// engine is detected from the launch command and the release read from
	// the image tag or the annotation, as from a real one. With no image
	// known the stand-in names none rather than invent one.
	c := corev1.Container{Name: "vllm", Image: rel.image, Command: []string{"vllm", "serve", modelID}}
	batchFlag := "--max-num-seqs"
	if opts.Engine == inferenceengine.EngineSGLang {
		c = corev1.Container{Name: "sglang", Image: rel.image,
			Command: []string{"python3", "-m", "sglang.launch_server", "--model-path", modelID}}
		batchFlag = "--max-running-requests"
	}
	if args, ok := opts.argsFor(role); ok {
		c.Args = slices.Clone(args)
	} else {
		c.Args = slices.Clone(opts.EngineArgs)
		if opts.BatchCap > 0 {
			c.Args = append(c.Args, batchFlag+"="+strconv.Itoa(opts.BatchCap))
		}
	}
	if gpus > 0 {
		c.Resources.Requests = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse(strconv.Itoa(gpus))}
	}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: variant, Namespace: opts.Namespace},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{c},
		}}},
	}
	if accel != "" {
		d.Spec.Template.Spec.NodeSelector = map[string]string{acceleratorNodeLabel: accel}
	}
	if rel.annotation != "" || modelConfig != "" {
		d.Annotations = map[string]string{}
	}
	if rel.annotation != "" {
		d.Annotations[annotations.VLLMVersion] = rel.annotation
	}
	if modelConfig != "" {
		d.Annotations[annotations.ModelConfig] = modelConfig
	}
	return scaletarget.NewDeploymentAccessor(d)
}

// routerSource stands for the router the controller's slo analyzer judges
// with, for the start line's Judging: the engine's always has one.
type routerSource struct{}

func (routerSource) CollectRouterLatency(context.Context, string, string) *domain.RouterLatency {
	return nil
}

// captureStart is the start line: the analyzers as a controller with the
// policy and an optimize interval of the step would build them
// (steadystate.NewEngine and recordLearners).
func captureStart(opts Options) (learnrec.Start, error) {
	store := capacity.NewStore()
	sat, replaced := saturation.NewSaturationAnalyzer(store).WithHorizons(capacity.DefaultHorizons())
	if len(replaced) > 0 {
		return learnrec.Start{}, fmt.Errorf("default horizons replaced: %v", replaced)
	}
	sat = sat.WithOptimizationInterval(opts.Step)
	h := sat.Horizons()
	start := learnrec.Start{Commit: learnrec.Commit(), Saturation: learnrec.SaturationStart{
		EpisodeGap: h.EpisodeGap, VariantTimeout: h.VariantTimeout, BucketRetention: h.BucketRetention,
		BorrowTickGap: sat.BorrowTickGap(),
	}}
	// Each option that adds content names the schema that reads it; neither
	// names none.
	start.Schema = learnrec.Options{Timings: opts.RecordEngineDetail, RouterDetail: opts.RecordRouterDetail,
		RouterGate: opts.RecordRouterGate}.SchemaFor()
	s := slo.New(routerSource{}, store).WithOptimizationInterval(opts.Step).
		WithStateTimeout(h.VariantTimeout).WithSlopeHoldFor(h.BucketRetention)
	start.SLO = &learnrec.SLOStart{StateTimeout: s.StateTimeout(), SlopeHoldFor: s.SlopeHoldFor(), Judging: s.Judging()}
	// cmd/main registers the throughput analyzer when the policy lists it.
	if policyFor(opts, "", opts.Namespace).AnalyzerEnabled(throughput.AnalyzerName) {
		tp := throughput.NewThroughputAnalyzer().WithSlopeHoldFor(h.BucketRetention).
			WithOptimizationInterval(opts.Step).WithSettleView(settle.NewTracker()).WithCapacityStore(store)
		start.Throughput = true
		c := tp.StartConfig()
		start.ThroughputConfig = &c
	}
	return start, nil
}

// policyFor is the merged policy a model reads: the policy's default
// entry, or none, resolved as the engine resolves it.
func policyFor(opts Options, modelID, namespace string) config.ScalingPolicy {
	entries := map[string]config.ScalingPolicy{}
	if opts.Policy != nil {
		entries[config.GlobalDefaultsKey] = *opts.Policy
	}
	return config.ResolveScalingPolicy(entries, modelID, namespace)
}

// captureStep collects every model's cycle at the step api is set to.
func captureStep(ctx context.Context, api *windowAPI, src source.MetricsSource, opts Options, clk *stepClock,
	scan *windowScan, variants map[string]learnreplay.CaptureVariant, models map[string][]string) ([]learnreplay.CaptureCycle, error) {
	f, err := fleetAt(ctx, api, opts.Namespace, opts.KubeStateMetrics, opts.RoleOf)
	if err != nil {
		return nil, err
	}
	var reader client.Reader
	if opts.KubeStateMetrics {
		reader = f
	}
	c := collector.NewReplicaMetricsCollector(src, nil, reader, nil, f)
	c.SetClock(clk)
	// Every query a recording reads, the TTFT model's inputs included, as a
	// controller recording its learners collects them.
	c.BeginRecordingCycleWith(true, opts.RecordEngineDetail)
	c.RecordRouterDetail(opts.RecordRouterDetail)
	c.RecordRouterGate(opts.RecordRouterGate)
	defer c.EndCycle()

	live := scan.live[clk.at]
	var out []learnreplay.CaptureCycle
	for _, modelID := range slices.Sorted(maps.Keys(models)) {
		var active, parked []string
		for _, name := range models[modelID] {
			if n, ok := f.replicas[name]; ok {
				if n > 0 {
					active = append(active, name)
				} else {
					parked = append(parked, name)
				}
				continue
			}
			if live[name] {
				active = append(active, name)
			} else if !opts.KubeStateMetrics {
				// Seen in the window and not now: parked, as far as a
				// capture without kube-state-metrics can tell.
				parked = append(parked, name)
			}
		}
		if len(active) == 0 && len(parked) == 0 {
			continue
		}
		cycle := learnreplay.CaptureCycle{Parked: parked}
		in := domain.AnalyzerInput{ModelID: modelID, Namespace: opts.Namespace}
		if len(active) > 0 {
			if err := collectModel(ctx, c, f, opts, scan.engines, modelID, active, variants, &in); err != nil {
				return nil, fmt.Errorf("model %s: %w", modelID, err)
			}
		}
		cycle.Input = learnrec.InputOf(in)
		out = append(out, cycle)
	}
	return out, nil
}

// collectModel fills in with one model's cycle input, as the engine
// collects it (prepareModelData, buildAnalyzerInput): the rows, the
// variants' states, the policy, the scheduler queue, the arrival rate, the
// router latency and the flow-control pools.
func collectModel(ctx context.Context, c *collector.ReplicaMetricsCollector, f *fleet, opts Options, engines map[string]bool,
	modelID string, active []string, variants map[string]learnreplay.CaptureVariant, in *domain.AnalyzerInput) error {
	targets := make(map[string]scaletarget.ScaleTargetAccessor, len(active))
	for _, name := range active {
		v := variants[name]
		// The collector reads only the engine off a stand-in
		// (inferenceengine.Detect), which the image can decide.
		targets[utils.GetNamespacedKey(opts.Namespace, name)] = scaleTargetOf(opts, name, modelID, v.Role, v.GpuCount, v.Accelerator,
			release{image: v.Params.Image}, "")
	}
	rows, err := c.CollectReplicaMetrics(ctx, modelID, opts.Namespace, targets, nil, nil)
	if err != nil {
		return err
	}
	// The collector's rows come in map order; a capture's are in variant
	// and Pod order, so the same window captures to the same bytes.
	slices.SortFunc(rows, func(a, b domain.ReplicaMetrics) int {
		if c := strings.Compare(a.VariantName, b.VariantName); c != 0 {
			return c
		}
		return strings.Compare(a.PodName, b.PodName)
	})
	policy := policyFor(opts, modelID, opts.Namespace)
	in.ReplicaMetrics = rows
	in.Config = &policy
	in.VariantStates = variantStates(f, opts, engines, active, variants, rows)
	if len(rows) > 0 {
		in.SchedulerQueue = c.CollectSchedulerQueueMetrics(ctx, modelID, opts.Namespace)
		in.ArrivalRate = c.CollectModelArrivalRate(ctx, modelID, opts.Namespace)
		in.RouterLatency = c.CollectRouterLatency(ctx, modelID, opts.Namespace)
		in.FlowControlPools = c.CollectFlowControlPools(ctx, modelID, opts.Namespace)
		in.RouterGate = c.CollectRouterGate(ctx, modelID, opts.Namespace, collector.ServingPodsByRole(rows,
			func(v string) string { return variants[v].Role }))
	}
	return nil
}

// variantStates is each active variant's state, in name order: its replicas
// from kube-state-metrics (current, desired, not Ready) or, without it, its
// rows; its GPUs per replica, role and accelerator from the window line.
// Only engine Pods count as replicas: those with a KV series at some step
// of the window (windowScan.engines). A Pod that never had one, as the
// router's Pod a name prefix also picks, is not a replica. A
// LeaderWorkerSet group is one replica however many of its Pods are
// engines (pod.replicaKey).
func variantStates(f *fleet, opts Options, engines map[string]bool, active []string,
	variants map[string]learnreplay.CaptureVariant, rows []domain.ReplicaMetrics) []domain.VariantReplicaState {
	out := make([]domain.VariantReplicaState, 0, len(active))
	for _, name := range slices.Sorted(slices.Values(active)) {
		v := variants[name]
		vs := domain.VariantReplicaState{VariantName: name, GPUsPerReplica: v.GpuCount, Role: v.Role,
			AcceleratorName: v.Accelerator}
		if opts.KubeStateMetrics && len(f.pods) > 0 {
			// A replica is a LeaderWorkerSet group, not a Pod: counted once
			// when any of its Pods is an engine, and pending while any of
			// its Pods is not Ready, as the group serves only when all do.
			// Counting Pods read a 4-Pod group as 4 replicas, 3 of them
			// pending against the one row the collector makes of the group.
			engine, notReady := map[string]bool{}, map[string]bool{}
			for _, p := range f.pods {
				if p.variant != name || p.deleting {
					continue
				}
				k := p.replicaKey()
				engine[k] = engine[k] || engines[p.name]
				notReady[k] = notReady[k] || !p.ready
			}
			for k, isEngine := range engine {
				if !isEngine {
					continue
				}
				vs.CurrentReplicas++
				if notReady[k] {
					vs.PendingReplicas++
				}
			}
		} else {
			for _, r := range rows {
				if r.VariantName == name {
					vs.CurrentReplicas++
				}
			}
		}
		vs.DesiredReplicas = vs.CurrentReplicas
		if n, ok := f.replicas[name]; ok {
			vs.DesiredReplicas = n
		}
		out = append(out, vs)
	}
	return out
}

// itlAbsentRank reports a replica of several ranks whose ITL reads Absent
// while some rank measured one: the merge keeps the measuring ranks' mean in
// AvgITL but marks the replica unread, because a missing rank would hide its
// own (collector mergePodInstances), and the decode line takes no reading
// from it.
func itlAbsentRank(r domain.ReplicaMetrics) bool {
	return r.Ranks() > 1 && r.ITLState() == domain.ITLAbsent && r.AvgITL > 0
}

// fileModelConfig files m with every variant's engine parameters. One
// config describes one model, so variants of more than one model refuse it:
// which of them it describes is not something to guess.
func fileModelConfig(variants []learnreplay.CaptureVariant, m capacity.ModelConfig) error {
	if m.Source == "" {
		return nil
	}
	models := map[string]bool{}
	for _, v := range variants {
		models[v.ModelID] = true
	}
	if len(models) > 1 {
		return fmt.Errorf("%w: the model config %s describes one model, and the window serves %d (%s): capture one model's "+
			"variants with --role-of", ErrInvalidOptions, m.Source, len(models), strings.Join(slices.Sorted(maps.Keys(models)), ", "))
	}
	for i := range variants {
		variants[i].Params.ModelConfig = m
	}
	return nil
}
