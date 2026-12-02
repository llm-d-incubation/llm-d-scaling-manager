package config

import (
	"fmt"
	"slices"
	"strconv"

	"gopkg.in/yaml.v3"
)

// ManagerConfigKey is the data key of the manager ConfigMap
// (scaling-manager-manager-config) that holds its settings as YAML.
const ManagerConfigKey = "config.yaml"

// ManagerConfigPassive reads LLMSM_PASSIVE from the manager ConfigMap's data, as
// the loader reads it at start: an absent key, or one that is not a boolean,
// is false. set reports whether the key was there and parsed.
func ManagerConfigPassive(data map[string]string) (passive, set bool) {
	var m map[string]any
	if err := yaml.Unmarshal([]byte(data[ManagerConfigKey]), &m); err != nil {
		return false, false
	}
	v, found := m["LLMSM_PASSIVE"]
	if !found {
		return false, false
	}
	b, err := strconv.ParseBool(fmt.Sprint(v))
	if err != nil {
		return false, false
	}
	return b, true
}

// Passive-mode sources: the layer whose value decided a model's passive mode,
// as ResolvePassive reports it and the "Passive mode" log lines print it.
const (
	// PassiveSourcePerModel is a per-model entry (its body names the model).
	PassiveSourcePerModel = "perModel"
	// PassiveSourceTierPrefix prefixes the name of the tier that decided it.
	PassiveSourceTierPrefix = "tier:"
	// PassiveSourceDefault is the controller's own `default` entry.
	PassiveSourceDefault = "default"
	// PassiveSourceNamespaceDefault is the `default` entry of the model
	// namespace's own scaling-policy map, which replaces the controller's.
	PassiveSourceNamespaceDefault = "namespaceDefault"
	// PassiveSourceFlag is the LLMSM_PASSIVE controller flag.
	PassiveSourceFlag = "LLMSM_PASSIVE"
	// PassiveSourceSettings is the passive key of the settings ConfigMap. It
	// replaces the controller's own `default` entry's passive and the
	// LLMSM_PASSIVE flag.
	PassiveSourceSettings = "settings"
	// PassiveSourceNoKEDA is a model the configuration sets active while
	// KEDA is absent (Config.KEDAAbsent): active is refused, since nothing
	// would actuate it, and the model stays passive.
	PassiveSourceNoKEDA = "noKEDA"
)

// ResolvePassive reports whether a model is passive -- observed, never scaled
// -- and the layer that decided it.
//
// tiers is the tier each of the model's variants names in its trigger
// metadata, "" for none. The layers, most specific first:
//
//  1. a per-model entry that sets `passive` (FindModelOverride);
//  2. the tier the variant names, else `default.defaultPolicy`;
//  3. the `default` entry -- the namespace's own map when it has one, which
//     replaces the controller's whole; the controller's own entry with the
//     settings ConfigMap's passive key folded in when that is set;
//  4. the settings ConfigMap's passive key, else the LLMSM_PASSIVE flag.
//     This layer is what a namespace map with no `passive` in its `default`
//     entry falls to.
//
// When the variants name different tiers the model is passive if ANY of them
// resolves passive: a model is scaled whole, and passive is the side that
// moves nothing. A variant that names none counts as the default entry (and
// its defaultPolicy) does: unlike the thresholds (ModelTiers), it is not
// folded into the tiers its siblings name, since "any" must see every
// variant. A per-model entry sits above every tier, so its `passive:
// false` makes the whole model active.
//
// modelID "" (a warm pool's trigger, which serves no model) skips layer 1.
// A nil cfg is active, from the flag's default.
//
// With KEDA absent (Config.KEDAAbsent) every model is passive: one the
// layers make passive reports its layer, and one they make active is
// refused and reports PassiveSourceNoKEDA.
func ResolvePassive(cfg *Config, namespace, modelID string, tiers []string) (bool, string) {
	if cfg == nil {
		return false, PassiveSourceFlag
	}
	passive, source := resolvePassive(cfg, namespace, modelID, tiers)
	if !passive && cfg.KEDAAbsent() {
		return true, PassiveSourceNoKEDA
	}
	return passive, source
}

// resolvePassive is ResolvePassive by the configured layers alone.
func resolvePassive(cfg *Config, namespace, modelID string, tiers []string) (bool, string) {
	policies := cfg.ScalingPolicyConfigForNamespace(namespace)
	if modelID != "" {
		if o, ok := FindModelOverride(policies, modelID, namespace); ok && o.Passive != nil {
			return *o.Passive, PassiveSourcePerModel
		}
	}
	fromSettings := cfg.LiveSettings().Passive != nil
	base, baseSource := cfg.PassiveDefault(), PassiveSourceFlag
	if fromSettings {
		baseSource = PassiveSourceSettings
	}
	def, hasDefault := policies[GlobalDefaultsKey]
	if hasDefault && def.Passive != nil {
		base, baseSource = *def.Passive, PassiveSourceDefault
		switch {
		case cfg.NamespaceHasLocalPolicy(namespace):
			baseSource = PassiveSourceNamespaceDefault
		case fromSettings:
			baseSource = PassiveSourceSettings
		}
	}
	first, firstSource := false, ""
	for i, tier := range passiveTiers(tiers) {
		if tier == "" {
			tier = def.DefaultPolicy
		}
		v, src := base, baseSource
		if entry, ok := policies[tier]; ok && tier != "" && PolicyEntryKey(tier, entry) && entry.Passive != nil {
			v, src = *entry.Passive, PassiveSourceTierPrefix+tier
		}
		if v {
			return true, src
		}
		if i == 0 {
			first, firstSource = v, src
		}
	}
	return first, firstSource
}

// passiveTiers is tiers sorted and distinct, "" kept; one "" when empty.
func passiveTiers(tiers []string) []string {
	out := []string{}
	for _, t := range tiers {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	slices.Sort(out)
	return out
}
