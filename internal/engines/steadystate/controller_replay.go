package steadystate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/go-logr/logr"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/scalingpolicy"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// The controller replay drives the controller's decision chain over a
// recorded model, one cycle at a time, the way the closed-loop harness
// drives it over a plant: the cycle's recorded analyzer input ->
// collectV2ModelRequest (settle, the analyzers with their learned state, the
// capacity build, the composite) -> the cost-aware optimizer -> the sticky
// scale-down hold. It is an observer: what it orders moves nothing, so the
// fleet each cycle reads is the recorded one, which the recorded controller
// ordered.
//
// It runs with no limiter, no quota and no node inventory, so no utilization
// share and no GPU or quota shortfall: X is what the analyzers ask for under
// no ceiling, raised to the variant's minReplicas, Y the target after the
// maxReplicas ceiling and the hold. Its k8s client is a fake one holding
// nothing, so nothing is persisted and no scale target is read from the
// cluster: the capacity store holds the scale targets the recording filed
// (FileScaleTarget) and learns the rest from the rows.
//
// The variant's floor and ceiling are the recorded ones
// (domain.VariantReplicaState.MinReplicas, MaxReplicas), which the
// controller reads from the ScaledObject and a capture from its HPA. A
// recording without them replays the variant unbounded: a floor above the
// analyzers' ask then shows as a recorded X above the replayed one. Passive
// mode is the recorded controller's (domain.ControllerReading.Mode): a
// passive model gets no sticky hold, as in the controller. A recording
// without the controller's series replays every model active.
//
// What the controller's cycle does that the replay does not, since the
// recording does not carry what it needs:
//   - The scale-to-zero enforcement, the borrow release and the decision's
//     enrichment, which read scale targets and the cluster.
//   - The SLO model-input learners' feed (observeModelInputs), which reads
//     the live collector and the router.
// The hold is keyed by variant, the controller's by scale target: the same
// while one variant has one target.

// Controller replay switch packages: the keys of ControllerReplayOptions.Switches,
// the same names learnreplay's replay switches are keyed by.
const (
	ReplayPackageSaturation  = "saturation"
	ReplayPackageSLO         = "slo"
	ReplayPackageCapacity    = "capacity"
	ReplayPackageSettle      = "settle"
	ReplayPackageSteadystate = "steadystate"
)

// ControllerReplayOptions configure a controller replay.
type ControllerReplayOptions struct {
	// Switches is, per package (ReplayPackage*), the replay switches to set.
	// Nil leaves every switch at its constructor default: the controller as
	// shipped.
	Switches map[string]map[string]bool
	// Interval is the controller's optimization interval, which sets the
	// sticky hold's age and the borrow clock's gap; 0 is the default 15s.
	Interval time.Duration
	// Start is the replay's clock before its first cycle.
	Start time.Time
	// SLO is the targets a cycle whose policy sets none is replayed at, as a
	// controller configured with them (config.ScalingPolicy.WithDefaultSLO):
	// the policy's SLO set and the SLO analyzer listed, so saturation's TPOT
	// bound and decode fill read the TPOT target. A policy with an SLO of its
	// own is replayed as recorded, and so is every policy where SLO is nil.
	SLO *config.SLOPolicy
}

// ControllerReplayRole is one role's figures for a replayed cycle.
type ControllerReplayRole struct {
	// Role is the role the figures are counted under (domain.RolePrefill
	// or domain.RoleDecode).
	Role string
	// Suggested is X, Provided Y, summed over the role's variants.
	Suggested, Provided int
	// Short is the part of X minus Y each reason accounts for
	// (constants.ReplicasShortReason*), summed over the variants; nil
	// where none was held below X.
	Short map[string]int
}

// ControllerReplayCycle is what the replayed controller ordered at one
// cycle, by role (domain.RolePrefill, domain.RoleDecode; a variant of role
// both counts as decode).
type ControllerReplayCycle struct {
	At    time.Time
	Roles map[string]ControllerReplayRole
	// Variants is each variant's X and Y, keyed by variant name.
	Variants map[string]ControllerReplayRole
	// Decided says the optimizer decided the model; false where the
	// analyzers built no request (no rows, or a model they skipped), and
	// Roles is then empty.
	Decided bool
	// WarmUp says the replay started with no learned state and is learning
	// the ITL line now: a variant offers readings and has no line to price
	// them by yet, so the cycle's figures are a cold start's.
	WarmUp bool
}

// ControllerReplay is one replayed controller for one model.
type ControllerReplay struct {
	e         *Engine
	base      *clocktesting.FakePassiveClock
	sat       *saturation.SaturationAnalyzer
	optimizer allocation.ScalingOptimizer
	// published is each variant's last target (namespace/variant), and
	// when it was ordered, for the sticky hold.
	published map[string]replayPublished
	cycles    int
	seeded    bool
	// warm says the warm-up is over; it does not return.
	warm bool
	// slo is ControllerReplayOptions.SLO.
	slo *config.SLOPolicy
}

type replayPublished struct {
	n  int
	at time.Time
}

// NewControllerReplay builds a controller with its constructor defaults and
// then opts' switches. A switch or package it does not know is an error.
func NewControllerReplay(opts ControllerReplayOptions) (*ControllerReplay, error) {
	interval := opts.Interval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	cfg := config.NewReplayConfig(interval)
	registry := source.NewSourceRegistry()
	if err := registry.Register("prometheus", emptySource{}); err != nil {
		return nil, err
	}
	k8s := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).Build()
	base := clocktesting.NewFakePassiveClock(opts.Start)
	e := newEngine(k8s, k8s, clientgoscheme.Scheme, nil, registry, cfg, allocation.NewNoOpLimiter("replay"), base)
	sat, ok := e.analyzers.saturationCaps().analyzer.(*saturation.SaturationAnalyzer)
	if !ok {
		return nil, fmt.Errorf("the engine's saturation analyzer is a %T", e.analyzers.saturationCaps().analyzer)
	}
	r := &ControllerReplay{e: e, base: base, sat: sat, optimizer: allocation.NewCostAwareOptimizer(),
		published: map[string]replayPublished{}, slo: opts.SLO}
	if err := r.setSwitches(opts.Switches); err != nil {
		return nil, err
	}
	return r, nil
}

// setSwitches sets each package's switches.
func (r *ControllerReplay) setSwitches(sw map[string]map[string]bool) error {
	for _, pkg := range slices.Sorted(maps.Keys(sw)) {
		set := sw[pkg]
		var err error
		switch pkg {
		case ReplayPackageSaturation:
			err = r.sat.SetSwitchesForReplay(set)
		case ReplayPackageSLO:
			a := r.sloAnalyzer()
			if a == nil {
				return errors.New("controller replay: the engine has no slo analyzer to set switches on")
			}
			err = a.SetSwitchesForReplay(set)
		case ReplayPackageCapacity:
			err = r.e.capacityStore.SetSwitchesForReplay(set)
		case ReplayPackageSettle:
			err = r.e.settle.SetSwitchesForReplay(set)
		case ReplayPackageSteadystate:
			err = r.e.SetSwitchesForReplay(set)
		default:
			return fmt.Errorf("controller replay: no package %q has replay switches", pkg)
		}
		if err != nil {
			return fmt.Errorf("controller replay: %w", err)
		}
	}
	return nil
}

// PlannerSizings is the slo analyzer's last planner sizing per model
// (slo.SwitchSizesThroughPlanner), keyed namespace|model; empty with the
// switch off or no slo analyzer.
func (r *ControllerReplay) PlannerSizings() map[string]slo.PlannerSizing {
	if a := r.sloAnalyzer(); a != nil {
		return a.PlannerSizings()
	}
	return nil
}

// sloAnalyzer is the engine's built-in slo analyzer.
func (r *ControllerReplay) sloAnalyzer() *slo.Analyzer {
	for _, en := range r.e.analyzers.builtins() {
		if a, ok := en.analyzer.(*slo.Analyzer); ok {
			return a
		}
	}
	return nil
}

// Restore restores learned state into the saturation analyzer, as the
// controller restores its snapshot. Restored before the first cycle, it is
// the replay's seed, and no cycle is a warm-up.
//
// at is when the controller restored it: the replay's clock moves there
// first, never back. The analyzer drops a figure learned after its clock as
// one from the future, and before its first cycle a replay's clock is
// ControllerReplayOptions.Start, the zero time where none is given: a seed
// restored there was dropped whole, every ITL line, k2 and mu of it, and the
// replay ran a seeded recording cold.
func (r *ControllerReplay) Restore(at time.Time, s saturation.LearnedState) saturation.RestoreReport {
	if at.After(r.base.Now()) {
		r.base.SetTime(at)
	}
	rep := r.sat.RestoreLearnedState(s)
	if r.cycles == 0 {
		r.seeded = true
	}
	return rep
}

// FileScaleTarget files a scale target the recorded controller filed in its
// capacity store at at: the engine parameters its analyzers price with. The
// replay's k8s client holds no scale target, so without these the store has
// no engine parameters, and every analyzer that reads the batch cap, the step
// budget or the ranks from them prices the variant as one whose scale target
// it could not read (decode at the planner's fill, for one, is then not
// priced, and the k1/k2 path stands). Filed before the cycle's Step, as the
// controller files them before it analyzes.
func (r *ControllerReplay) FileScaleTarget(at time.Time, d capacity.FileScaleTargetEvent) {
	r.e.capacityStore.FileScaleTarget(d.Namespace, d.ModelID, d.Variant, d.Accelerator, d.GpuCount, d.Params, d.RollingOut, at)
}

// Step replays one cycle at its recorded time at: in is the saturation
// analyzer's recorded input for the cycle (domain.AnalyzerInput, its Config
// the cycle's *config.ScalingPolicy).
func (r *ControllerReplay) Step(ctx context.Context, at time.Time, in domain.AnalyzerInput) (ControllerReplayCycle, error) {
	policy, ok := in.Config.(*config.ScalingPolicy)
	if !ok || policy == nil {
		return ControllerReplayCycle{}, fmt.Errorf("controller replay: the cycle at %s carries no scaling policy", at.Format(time.RFC3339))
	}
	run := policy.WithDefaultSLO(r.slo)
	policy = &run
	ctx = ctrl.LoggerInto(ctx, logr.Discard())
	r.base.SetTime(at)
	r.cycles++
	e := r.e
	e.Config.UpdateScalingPolicyConfigForNamespace(in.Namespace, map[string]config.ScalingPolicy{config.GlobalDefaultsKey: *policy})
	meta := in.VariantMetadata
	if len(meta) == 0 {
		meta = metadataOfStates(in)
	}
	release := e.clock.Pin()
	defer release()
	req, err := e.collectV2ModelRequest(ctx, in.ModelID, in.Namespace, in.ReplicaMetrics, *policy,
		in.VariantStates, meta, nil, nil, in.SchedulerQueue, in.ArrivalRate)
	if err != nil {
		return ControllerReplayCycle{}, fmt.Errorf("controller replay: %w", err)
	}
	out := ControllerReplayCycle{At: at, Roles: map[string]ControllerReplayRole{}, Variants: map[string]ControllerReplayRole{}}
	if req != nil {
		req.Passive = recordedPassive(in.VariantStates)
		reqs := []allocation.ModelScalingRequest{*req}
		decisions := r.optimizer.Optimize(ctx, reqs, nil)
		plan := planReplicaGaps(ctx, reqs, decisions, nil, nil)
		for _, d := range decisions {
			k := utils.GetNamespacedKey(d.Namespace, d.VariantName)
			// Not for a passive model, as the controller's cycle skips it.
			if last, have := r.published[k]; have && !req.Passive && e.Config.StickyScaleDownEnabled() {
				d, _ = scalingpolicy.HoldPublishedScaleDown(d, last.n, last.at, have, e.stickyAge(), at)
			}
			r.published[k] = replayPublished{n: d.TargetReplicas, at: at}
			g := plan.gap(&d, d.TargetReplicas)
			role := domain.RoleDecode
			if normalizeRole(d.Role) == domain.RolePrefill {
				role = domain.RolePrefill
			}
			v := ControllerReplayRole{Role: role, Suggested: g.Suggested, Provided: g.Provided}
			for _, s := range g.Short {
				if v.Short == nil {
					v.Short = map[string]int{}
				}
				v.Short[s.Reason] += s.Replicas
			}
			out.Variants[d.VariantName] = v
			out.Roles[role] = addRole(out.Roles[role], v)
			out.Decided = true
		}
	}
	out.WarmUp = r.warmUp(in.Namespace, in.ModelID)
	return out, nil
}

// recordedPassive says the recorded controller held the cycle's model
// passive: some variant's Y was published in mode passive
// (domain.ControllerReading.Mode). The controller resolves passive mode per
// model, so one variant passive is the model passive.
func recordedPassive(states []domain.VariantReplicaState) bool {
	for _, vs := range states {
		if vs.Controller != nil && vs.Controller.Mode == constants.ReplicasModePassive {
			return true
		}
	}
	return false
}

// metadataOfStates is discovery's metadata as far as a cycle's variant
// states carry it, for a recording that holds none (the saturation
// analyzer's input is recorded without it): every field the states share
// with it, at domain.DefaultVariantCost, since a variant's own cost is not
// recorded. Without metadata the optimizer decides nothing.
func metadataOfStates(in domain.AnalyzerInput) []domain.VariantMetadata {
	out := make([]domain.VariantMetadata, 0, len(in.VariantStates))
	for _, vs := range in.VariantStates {
		role := vs.Role
		if role == "" {
			role = domain.RoleBoth
		}
		out = append(out, domain.VariantMetadata{VariantName: vs.VariantName, ModelID: in.ModelID, Namespace: in.Namespace,
			Role: role, Cost: domain.DefaultVariantCost, AcceleratorName: vs.AcceleratorName, Engine: vs.Engine,
			GPUsPerReplica: vs.GPUsPerReplica, CurrentReplicas: vs.CurrentReplicas, DesiredReplicas: vs.DesiredReplicas,
			PendingReplicas: vs.PendingReplicas, PendingAges: vs.PendingAges, StuckReplicas: vs.StuckReplicas,
			HeldReplicas: vs.HeldReplicas, HeldKnown: vs.HeldKnown, FilledReplicas: vs.FilledReplicas, PodGPUs: vs.PodGPUs,
			Tolerations: vs.Tolerations, TopologyKey: vs.TopologyKey, Placements: vs.Placements,
			ReplicaRequests: vs.ReplicaRequests, PriorityClass: vs.PriorityClass, MinReplicas: vs.MinReplicas,
			MaxReplicas: vs.MaxReplicas})
	}
	return out
}

// addRole is a with b's figures added.
func addRole(a, b ControllerReplayRole) ControllerReplayRole {
	a.Suggested += b.Suggested
	a.Provided += b.Provided
	for k, n := range b.Short {
		if a.Short == nil {
			a.Short = map[string]int{}
		}
		a.Short[k] += n
	}
	return a
}

// warmUp says the cycle just replayed is a cold start's: no seed, and the
// saturation analyzer's ITL line is being learned. That is a variant whose
// ITL report has readings offered this cycle and no line to price them by
// yet: a controller that had learned the line would hold one. A cycle whose
// variants offer nothing (no traffic, or a KV fill below the ITL band) has
// nothing to learn and is no warm-up, and neither is a model with no ITL
// report at all. Once every variant's line prices it, the warm-up is over
// for good: it ends on the cycle the line is usable.
func (r *ControllerReplay) warmUp(namespace, modelID string) bool {
	if r.seeded || r.warm {
		return false
	}
	lines, learning, unpriced := 0, false, false
	for _, rep := range r.sat.LearnerReports()[namespace+"|"+modelID] {
		if rep.Learner != learn.ITL {
			continue
		}
		lines++
		if rep.PricingKey != "" {
			continue
		}
		unpriced = true
		if rep.Writes > 0 {
			learning = true
		}
	}
	if lines > 0 && !unpriced {
		r.warm = true
	}
	return learning
}

// emptySource is the replay's metrics source: it holds nothing, so every
// query the engine makes outside the recorded input reads as absent.
type emptySource struct{}

func (emptySource) QueryList() *source.QueryList { return source.NewQueryList() }

func (emptySource) Refresh(context.Context, source.RefreshSpec) (map[string]*source.MetricResult, error) {
	return map[string]*source.MetricResult{}, nil
}

func (emptySource) Get(string, map[string]string) *source.CachedValue { return nil }

// SetPlannerFitter sets the fitter the slo analyzer asks under
// slo.SwitchSizesOnPlannerFit; false with no slo analyzer.
func (r *ControllerReplay) SetPlannerFitter(f slo.PlannerFitter) bool {
	a := r.sloAnalyzer()
	if a == nil {
		return false
	}
	a.SetPlannerFitter(f)
	return true
}

// SizesOnPlannerFit reports whether the slo analyzer runs
// slo.SwitchSizesOnPlannerFit: the replay then needs a fitter
// (SetPlannerFitter) to size anything on it.
func (r *ControllerReplay) SizesOnPlannerFit() bool {
	a := r.sloAnalyzer()
	return a != nil && a.SizesOnPlannerFit()
}
