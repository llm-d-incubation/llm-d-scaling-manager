package steadystate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// This file is the one production path that calls the analyzers' replay
// switch hooks (SetSwitchesForReplay, ReplaySwitchNames). A test in
// learnreplay holds that no other file does
// (TestSwitchHooks_NoProductionPathCallsThem), and that every name accepted
// here has a row in the switch registry (TestGoldens_EverySwitchHasARow,
// TestControllerAnalyzerSwitches_EveryNameHasARow).

// AnalyzerSwitchNames is every switch name LLMSM_ANALYZER_SWITCHES accepts
// (config.AnalyzerSwitchesKey), sorted: the replay switches of the
// saturation and slo analyzers.
func AnalyzerSwitchNames() []string {
	names := append(saturation.ReplaySwitchNames(), slo.ReplaySwitchNames()...)
	slices.Sort(names)
	return slices.Compact(names)
}

// AnalyzerSwitchSets is what LLMSM_ANALYZER_SWITCHES entries set, by package
// ("saturation", "slo"): each switch and the value it is set to. An entry is
// a name, which sets the switch on, or name=true or name=false. It also
// returns the entries refused, sorted: a name neither analyzer knows, a value
// that is not true or false, or a name listed with both values; every entry
// when one starts or ends with = (a name and its value split by a space).
func AnalyzerSwitchSets(entries []string) (sets map[string]map[string]bool, rejected []string) {
	known := map[string]func(string) bool{
		"saturation": containsFunc(saturation.ReplaySwitchNames()),
		"slo":        containsFunc(slo.ReplaySwitchNames()),
	}
	return switchSets(entries, known)
}

// switchSets is AnalyzerSwitchSets against the names each package knows.
func switchSets(entries []string, known map[string]func(string) bool) (map[string]map[string]bool, []string) {
	// An entry that starts or ends with = is a name and its value split
	// apart by a space (name = false): the name alone would read as on, the
	// opposite of what was written. Nothing in such a list applies.
	for _, entry := range entries {
		if strings.HasPrefix(entry, "=") || strings.HasSuffix(entry, "=") {
			rejected := slices.Clone(entries)
			slices.Sort(rejected)
			return map[string]map[string]bool{}, slices.Compact(rejected)
		}
	}
	sets := map[string]map[string]bool{}
	var rejected []string
	values := map[string]bool{}
	conflicting := map[string]bool{}
	for _, entry := range entries {
		name, value, ok := parseSwitchEntry(entry)
		if !ok {
			rejected = append(rejected, entry)
			continue
		}
		if prev, seen := values[name]; seen && prev != value {
			conflicting[name] = true
		}
		values[name] = value
		found := false
		for pkg, k := range known {
			if !k(name) {
				continue
			}
			found = true
			if sets[pkg] == nil {
				sets[pkg] = map[string]bool{}
			}
			sets[pkg][name] = value
		}
		if !found {
			rejected = append(rejected, entry)
		}
	}
	for name := range conflicting {
		rejected = append(rejected, name+" (listed both on and off)")
		for pkg := range sets {
			delete(sets[pkg], name)
			if len(sets[pkg]) == 0 {
				delete(sets, pkg)
			}
		}
	}
	slices.Sort(rejected)
	return sets, slices.Compact(rejected)
}

// parseSwitchEntry splits name, name=true or name=false.
func parseSwitchEntry(entry string) (name string, value, ok bool) {
	name, v, hasValue := strings.Cut(entry, "=")
	if name == "" {
		return "", false, false
	}
	if !hasValue {
		return name, true, true
	}
	switch v {
	case "true":
		return name, true, true
	case "false":
		return name, false, true
	}
	return "", false, false
}

// switchHook is one analyzer's replay switch hook and the names it accepts.
type switchHook struct {
	known func(string) bool
	set   func(map[string]bool) error
}

// analyzerSwitchHooks are the hooks of sat and s, by package.
func analyzerSwitchHooks(sat *saturation.SaturationAnalyzer, s *slo.Analyzer) map[string]switchHook {
	return map[string]switchHook{
		"saturation": {known: containsFunc(saturation.ReplaySwitchNames()), set: sat.SetSwitchesForReplay},
		"slo":        {known: containsFunc(slo.ReplaySwitchNames()), set: s.SetSwitchesForReplay},
	}
}

// containsFunc reports membership in names.
func containsFunc(names []string) func(string) bool {
	return func(name string) bool { return slices.Contains(names, name) }
}

// applyAnalyzerSwitches sets each switch entries lists, on every analyzer
// whose hook knows it, once, when the engine builds its analyzers. It
// returns the switches set, sorted, each as name (on) or name=false (off),
// and the entries refused (switchSets, or a hook that failed), sorted. With
// no entries it calls no hook, so every analyzer stays exactly as its
// constructor left it; a switch no entry names keeps its constructor value.
func applyAnalyzerSwitches(entries []string, hooks map[string]switchHook) (set, rejected []string) {
	if len(entries) == 0 {
		return nil, nil
	}
	known := make(map[string]func(string) bool, len(hooks))
	for pkg, h := range hooks {
		known[pkg] = h.known
	}
	sets, rejected := switchSets(entries, known)
	applied := map[string]bool{}
	failed := map[string]bool{}
	for _, pkg := range slices.Sorted(maps.Keys(sets)) {
		s := sets[pkg]
		if err := hooks[pkg].set(s); err != nil {
			ctrl.Log.Error(err, "Analyzer switches not applied: the analyzer refused them",
				"package", pkg, "key", config.AnalyzerSwitchesKey, "switches", slices.Sorted(maps.Keys(s)))
			for name := range s {
				failed[name] = true
			}
			continue
		}
		maps.Copy(applied, s)
	}
	for name, on := range applied {
		if failed[name] {
			continue
		}
		if on {
			set = append(set, name)
		} else {
			set = append(set, name+"=false")
		}
	}
	for name := range failed {
		rejected = append(rejected, name)
	}
	slices.Sort(set)
	slices.Sort(rejected)
	return set, slices.Compact(rejected)
}

// logAnalyzerSwitches says which switches LLMSM_ANALYZER_SWITCHES set, and
// which entries it refused, with the names it accepts. Nothing when the key
// is unset. passive is the controller's default passive mode: a switch can
// change the replica counts an active controller writes.
func logAnalyzerSwitches(set, rejected []string, passive bool) {
	if len(rejected) > 0 {
		ctrl.Log.Error(fmt.Errorf("analyzer switch entries refused: %v", rejected),
			"Analyzer switch entries refused; each must be a switch of the saturation or slo analyzer, "+
				"as name, name=true or name=false. The others apply; fix the list and restart the controller",
			"key", config.AnalyzerSwitchesKey, "rejected", rejected, "set", set, "accepted", AnalyzerSwitchNames())
	}
	if len(set) == 0 {
		return
	}
	ctrl.Log.Info("Analyzer switches set at start; a change needs a restart",
		"key", config.AnalyzerSwitchesKey, "set", set, "passive", passive)
	if !passive {
		ctrl.Log.Info("WARNING: analyzer switches are set on a controller that is not passive by default. "+
			"A switch can change the replica counts it writes; run it with passive: \"true\" until the switches are validated",
			"key", config.AnalyzerSwitchesKey, "set", set)
	}
}
