package steadystate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	promsource "github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source/prometheus"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/throughput"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
)

// fakeSwitchHooks are two hooks that know the names given, and record what
// each was handed.
func fakeSwitchHooks(t *testing.T, sat, s []string, got map[string]map[string]bool, fail string) map[string]switchHook {
	t.Helper()
	hook := func(pkg string, names []string) switchHook {
		return switchHook{
			known: containsFunc(names),
			set: func(set map[string]bool) error {
				got[pkg] = set
				if pkg == fail {
					return errors.New("refused")
				}
				return nil
			},
		}
	}
	return map[string]switchHook{"saturation": hook("saturation", sat), "slo": hook("slo", s)}
}

// Unset, no hook is called at all, so the analyzers are exactly as their
// constructors left them.
func TestApplyAnalyzerSwitches_NoNamesCallsNoHook(t *testing.T) {
	for _, names := range [][]string{nil, {}} {
		got := map[string]map[string]bool{}
		on, rejected := applyAnalyzerSwitches(names, fakeSwitchHooks(t, []string{"a"}, []string{"b"}, got, ""))
		assert.Empty(t, on)
		assert.Empty(t, rejected)
		assert.Empty(t, got, "a hook was called with no switches listed")
	}
}

// Each listed name reaches the hook that knows it, on; a name no hook knows
// is refused and reaches none.
func TestApplyAnalyzerSwitches_EachNameReachesItsHook(t *testing.T) {
	got := map[string]map[string]bool{}
	on, rejected := applyAnalyzerSwitches([]string{"b", "x", "a"},
		fakeSwitchHooks(t, []string{"a"}, []string{"b"}, got, ""))
	assert.Equal(t, []string{"a", "b"}, on)
	assert.Equal(t, []string{"x"}, rejected)
	assert.Equal(t, map[string]map[string]bool{"saturation": {"a": true}, "slo": {"b": true}}, got)
}

// A hook that fails turns its names into refusals; the other hook's names
// still apply.
func TestApplyAnalyzerSwitches_AFailedHookRefusesItsNames(t *testing.T) {
	got := map[string]map[string]bool{}
	on, rejected := applyAnalyzerSwitches([]string{"a", "b"},
		fakeSwitchHooks(t, []string{"a"}, []string{"b"}, got, "slo"))
	assert.Equal(t, []string{"a"}, on)
	assert.Equal(t, []string{"b"}, rejected)
}

// switchesEngine is an engine built with LLMSM_ANALYZER_SWITCHES set to names.
func switchesEngine(t *testing.T, names []string) *Engine {
	t.Helper()
	c := fake.NewClientBuilder().Build()
	sources := source.NewSourceRegistry()
	require.NoError(t, sources.Register("prometheus",
		promsource.NewPrometheusSource(context.Background(), nil, promsource.DefaultPrometheusSourceConfig())))
	cfg := config.NewTestConfig()
	config.SetAnalyzerSwitchesForTest(cfg, names)
	cfg.UpdateScalingPolicyConfig(map[string]config.ScalingPolicy{config.GlobalDefaultsKey: {}})
	return NewEngine(c, c, c.Scheme(), nil, sources, cfg, allocation.NewNoOpLimiter("test"))
}

// sloOf is the slo analyzer e runs.
func sloOf(t *testing.T, e *Engine) *slo.Analyzer {
	t.Helper()
	a, ok := e.sloAnalyzer.(*slo.Analyzer)
	require.True(t, ok, "the engine's slo analyzer is a %T", e.sloAnalyzer)
	return a
}

// satOf is the saturation analyzer e runs.
func satOf(t *testing.T, e *Engine) *saturation.SaturationAnalyzer {
	t.Helper()
	for _, b := range e.analyzers.builtins() {
		if b.name == domain.SaturationAnalyzerName {
			a, ok := b.analyzer.(*saturation.SaturationAnalyzer)
			require.True(t, ok, "the engine's saturation analyzer is a %T", b.analyzer)
			return a
		}
	}
	t.Fatal("the engine runs no saturation analyzer")
	return nil
}

// switchValues is every switch the key reaches, by name, as e's analyzers
// hold it.
func switchValues(t *testing.T, e *Engine) map[string]bool {
	t.Helper()
	on := satOf(t, e).SwitchValues()
	for name, v := range sloOf(t, e).SwitchValues() {
		on[name] = v
	}
	return on
}

// A switch on from its constructor, listed off, reads off in the analyzer
// the engine runs, not only on the label; unset, it reads on.
func TestNewEngine_AnOffEntryReachesTheAnalyzer(t *testing.T) {
	name := saturation.SwitchITLBaselineFromFloor
	assert.True(t, satOf(t, switchesEngine(t, nil)).SwitchValues()[name], "constructor default")
	e := switchesEngine(t, []string{name + "=false"})
	assert.False(t, satOf(t, e).SwitchValues()[name])
	assert.Equal(t, []string{name + "=false"}, e.analyzerSwitchesSet)
}

// The engine applies the setting to the analyzers it runs: two slo switches
// off from the constructor read on, and with the key unset they read off.
func TestNewEngine_AnalyzerSwitchesReachTheAnalyzers(t *testing.T) {
	off := switchesEngine(t, nil)
	assert.False(t, sloOf(t, off).ReadsModelInputs(), "constructor default")
	assert.False(t, sloOf(t, off).ReadsRouterProcessing(), "constructor default")
	assert.Empty(t, off.analyzerSwitchesSet)
	assert.Zero(t, off.analyzerSwitchesRejected)

	on := switchesEngine(t, []string{slo.SwitchV2RemainderSpread, slo.SwitchV2Inputs})
	assert.True(t, sloOf(t, on).ReadsModelInputs())
	assert.True(t, sloOf(t, on).ReadsRouterProcessing())
	assert.Equal(t, []string{slo.SwitchV2Inputs, slo.SwitchV2RemainderSpread}, on.analyzerSwitchesSet)
}

// An unknown name is refused, counted on llmsm_config_rejected_entries under
// the settings ConfigMap's name, and costs no other name; the names turned
// on are on llmsm_config_info. Unset, neither carries anything new.
func TestNewEngine_AnalyzerSwitchesArePublished(t *testing.T) {
	registry := prometheus.NewRegistry()
	require.NoError(t, metrics.InitMetrics(registry))

	switchesEngine(t, nil).recordDefaultConfigMetrics()
	assert.Empty(t, gaugeValues(t, registry, constants.LLMSMConfigRejectedEntries, "configmap"))
	assert.Equal(t, map[string]float64{"": 1},
		gaugeValues(t, registry, constants.LLMSMConfigInfo, constants.LabelAnalyzerSwitches))

	e := switchesEngine(t, []string{"no-such-switch", slo.SwitchV2Inputs})
	assert.True(t, sloOf(t, e).ReadsModelInputs(), "an unknown name costs the others nothing")
	assert.Equal(t, 1, e.analyzerSwitchesRejected)
	e.recordDefaultConfigMetrics()
	assert.Equal(t, map[string]float64{config.SettingsConfigMapName(): 1},
		gaugeValues(t, registry, constants.LLMSMConfigRejectedEntries, "configmap"))
	assert.Equal(t, map[string]float64{slo.SwitchV2Inputs: 1},
		gaugeValues(t, registry, constants.LLMSMConfigInfo, constants.LabelAnalyzerSwitches))
}

// name=false reaches the hook as off, and name=true as on: a switch the
// constructor turns on can be listed off, as the planner's recipe needs.
func TestApplyAnalyzerSwitches_AnEntryCanSetASwitchOff(t *testing.T) {
	got := map[string]map[string]bool{}
	set, rejected := applyAnalyzerSwitches([]string{"a=false", "b=true"},
		fakeSwitchHooks(t, []string{"a"}, []string{"b"}, got, ""))
	assert.Empty(t, rejected)
	assert.Equal(t, []string{"a=false", "b"}, set)
	assert.Equal(t, map[string]map[string]bool{"saturation": {"a": false}, "slo": {"b": true}}, got)
}

// A value other than true or false (1 included), and a name listed both
// on and off are refused, and reach no hook; the other entries apply.
func TestApplyAnalyzerSwitches_ABadEntryIsRefused(t *testing.T) {
	got := map[string]map[string]bool{}
	set, rejected := applyAnalyzerSwitches([]string{"a=maybe", "a=1", "b", "b=false", "c"},
		fakeSwitchHooks(t, []string{"a"}, []string{"b", "c"}, got, ""))
	assert.Equal(t, []string{"a=1", "a=maybe", "b (listed both on and off)"}, rejected)
	assert.Equal(t, []string{"c"}, set)
	assert.Equal(t, map[string]map[string]bool{"slo": {"c": true}}, got)
}

// Every name the key accepts can be listed at once, and every one reaches
// the real hooks: none is refused, none is lost.
func TestNewEngine_EveryAcceptedSwitchApplies(t *testing.T) {
	names := AnalyzerSwitchNames()
	require.NotEmpty(t, names)
	e := switchesEngine(t, names)
	assert.Zero(t, e.analyzerSwitchesRejected)
	assert.Equal(t, names, e.analyzerSwitchesSet)
	got := switchValues(t, e)
	assert.Len(t, got, len(names))
	for _, name := range names {
		assert.True(t, got[name], name)
	}
}

// A switch of an analyzer the key does not reach (throughput) is refused,
// not set on the analyzers it does reach.
func TestNewEngine_ASwitchOfAnotherAnalyzerIsRefused(t *testing.T) {
	var other string
	for _, name := range throughput.ReplaySwitchNames() {
		if !slices.Contains(AnalyzerSwitchNames(), name) {
			other = name
			break
		}
	}
	require.NotEmpty(t, other, "premise: a throughput switch neither saturation nor slo knows")
	e := switchesEngine(t, []string{other})
	assert.Equal(t, 1, e.analyzerSwitchesRejected)
	assert.Empty(t, e.analyzerSwitchesSet)
}

// A name and its value split by a space (a = false, a =false, a= false)
// would read the name alone as on, the opposite of what was written: the
// whole list is refused and no hook is called.
func TestApplyAnalyzerSwitches_ASplitValueRefusesTheList(t *testing.T) {
	for _, entries := range [][]string{
		config.ParseAnalyzerSwitches("a = false,b"),
		config.ParseAnalyzerSwitches("a =false b"),
		config.ParseAnalyzerSwitches("a= false, b"),
	} {
		got := map[string]map[string]bool{}
		set, rejected := applyAnalyzerSwitches(entries, fakeSwitchHooks(t, []string{"a"}, []string{"b"}, got, ""))
		assert.Empty(t, set, "%v", entries)
		assert.Len(t, rejected, len(entries), "%v", entries)
		assert.Empty(t, got, "%v: a hook was called", entries)
	}
}

// Every accepted name can also be listed off at once through the real hooks.
func TestNewEngine_EveryAcceptedSwitchCanBeListedOff(t *testing.T) {
	names := AnalyzerSwitchNames()
	entries, want := make([]string, 0, len(names)), make([]string, 0, len(names))
	for _, name := range names {
		entries = append(entries, name+"=false")
		want = append(want, name+"=false")
	}
	slices.Sort(want)
	e := switchesEngine(t, entries)
	assert.Zero(t, e.analyzerSwitchesRejected)
	assert.Equal(t, want, e.analyzerSwitchesSet)
	got := switchValues(t, e)
	assert.Len(t, got, len(names))
	for _, name := range names {
		assert.False(t, got[name], name)
	}
}
