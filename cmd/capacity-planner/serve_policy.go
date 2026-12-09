package main

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// readPolicy reads the scaling-policy entry (YAML) at path, as --policy
// gives it, refusing keys a scaling policy does not have.
func readPolicy(path string) (config.ScalingPolicy, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return config.ScalingPolicy{}, usageError{err}
	}
	p, err := config.DecodeScalingPolicy(string(b))
	if err != nil {
		return config.ScalingPolicy{}, usagef("--policy %s: %v", path, err)
	}
	if unknown := config.UnknownScalingPolicyKeys(string(b)); len(unknown) > 0 {
		return config.ScalingPolicy{}, usagef("--policy %s: keys a scaling policy does not have: %s", path, strings.Join(unknown, ", "))
	}
	return p, nil
}

// controllerPolicyOf is the scaling policy serve's live controller replay
// runs at: the --policy entry at path, resolved as a capture resolves it
// (whatifsource policyFor), or the defaults where path is empty. A capture
// reads no deployed policy, so without --policy the replay's band is the
// documented default, and the page says so.
func controllerPolicyOf(path string) (*whatifapi.ControllerPolicy, error) {
	entries := map[string]config.ScalingPolicy{}
	source := whatifapi.ControllerPolicyDefaults
	if path != "" {
		p, err := readPolicy(path)
		if err != nil {
			return nil, err
		}
		entries[config.GlobalDefaultsKey] = p
		source = whatifapi.ControllerPolicyFile
	}
	p := config.ResolveScalingPolicy(entries, "", "")
	up, down := p.AnalyzerThresholds(domain.SaturationAnalyzerName)
	cp := &whatifapi.ControllerPolicy{ScaleUpThreshold: up, ScaleDownBoundary: down, Source: source,
		SLODisabled: slices.ContainsFunc(p.Analyzers, func(a config.AnalyzerScoreConfig) bool {
			return a.EffectiveType() == domain.SLOAnalyzerName && a.Enabled != nil && !*a.Enabled
		})}
	if source == whatifapi.ControllerPolicyFile {
		cp.Words = fmt.Sprintf("scaling policy %.2f / %.2f (scale-up threshold / scale-down boundary, both roles), from --policy", up, down)
	} else {
		cp.Words = fmt.Sprintf("scaling policy: defaults %.2f / %.2f (scale-up threshold / scale-down boundary, both roles), "+
			"not read from the cluster; give serve --policy FILE to replay the deployed one", up, down)
	}
	if cp.SLODisabled {
		cp.Words += "; it lists the slo analyzer disabled, so the SLO sizes nothing in the replay"
	}
	return cp, nil
}
