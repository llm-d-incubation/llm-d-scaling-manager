package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// sloAnalyzerName is the SLO analyzer's registered name (domain.SLOAnalyzerName),
// spelled here because internal/config is a lower layer than the domain's
// analyzer constants are read from -- the same arrangement as
// throughputAnalyzerName.
const sloAnalyzerName = "slo"

// DefaultTTFTPercentile is the percentile a TTFT target is judged at when the
// policy names none. 90 matches llm-d's SLO-aware recipe.
const DefaultTTFTPercentile = 90

// SLOPolicy is a tier's latency targets. The two objectives are different
// statistics, and that is not a configuration choice:
//
//   - TPOT is a MEAN, the average time per output token. It is the quantity the
//     inter-token-latency line ITL(k) = A*k + B is fitted on, so a TPOT target
//     inverts that line directly. A TPOT percentile may be stated
//     (tpot.percentile, 50 to 99): the SLO analyzer then prices the mean at
//     which the per-request percentile meets the target, on the decode's
//     analytic tail (switch slo-tpot-analytic-tail); with that switch off it
//     is priced as a mean of its target.
//   - TTFT is a PERCENTILE. It is dominated by queueing and has a long tail, so a
//     mean says little about it. A TTFT mean may still be stated
//     (ttft.mean): it is judged on the router's mean TTFT, the
//     histogram's sum over its count, so the controller can be asked the
//     planner's mean-TTFT question.
//
// See docs/proposals/slo-tiers.md.
type SLOPolicy struct {
	TPOT *SLOObjective `yaml:"tpot,omitempty"`
	TTFT *SLOObjective `yaml:"ttft,omitempty"`
	// E2E is an end-to-end target for the requests sent with no stream,
	// whose first byte is their whole response: they are not in the TTFT,
	// which is the streamed requests', and are judged against this alone. A
	// PERCENTILE, as TTFT is (DefaultTTFTPercentile where none is named).
	// Read with the TTFT pricing only (a TTFT target set), and only where
	// the non-streamed requests are priced apart (slo-ttft-stream-split);
	// unset, no replica is added for their latency.
	E2E *SLOObjective `yaml:"e2e,omitempty" learnrec:"omitzero"`
	// FlowControl declares whether the EPP's flowControl feature gate is on,
	// as deployed. Empty is unset: the state is inferred from the router's
	// flow-control series, and an inferred off is flagged, because a scrape
	// gap looks the same.
	FlowControl SLOFlowControl `yaml:"flowControl,omitempty" learnrec:"omitzero"`
}

// SLOFlowControl is the EPP's flowControl feature gate as a tier declares it.
type SLOFlowControl string

const (
	// SLOFlowControlEnabled declares the gate on.
	SLOFlowControlEnabled SLOFlowControl = "enabled"
	// SLOFlowControlDisabled declares the gate off.
	SLOFlowControlDisabled SLOFlowControl = "disabled"
)

// SLOObjective is one latency target.
type SLOObjective struct {
	// Target is the latency to meet, as a Go duration ("100ms", "3s").
	Target SLODuration `yaml:"target"`
	// Percentile is the share of requests, in percent, that must meet Target.
	// For TTFT and E2E zero means DefaultTTFTPercentile; for TPOT zero means
	// the mean (SLOPolicy.TPOTPercentile).
	Percentile SLOPercentile `yaml:"percentile,omitempty"`
	// Mean judges a TTFT target at the mean, not a percentile
	// (SLOPolicy.TTFTMean). Refused beside a percentile, and on E2E. On
	// TPOT it states the default.
	Mean bool `yaml:"mean,omitempty" learnrec:"omitzero"`
}

// SLOPercentile is a percentile in whole percent. A fraction is refused: the
// int it decodes into would truncate 0.95 to 0, which is the default p90, and
// 99.9 to 99, each judged without a word.
type SLOPercentile int

// UnmarshalYAML reads a whole number of percent.
func (p *SLOPercentile) UnmarshalYAML(node *yaml.Node) error {
	var n int
	if node.Tag != "!!int" || node.Decode(&n) != nil {
		return fmt.Errorf("percentile %q must be a whole number of percent from 50 to 99 (95, not 0.95)", node.Value)
	}
	*p = SLOPercentile(n)
	return nil
}

// SLODuration is a time.Duration read from a Go duration string. A bare number
// is refused rather than read as nanoseconds.
type SLODuration struct {
	time.Duration
}

// UnmarshalYAML parses a Go duration string.
func (d *SLODuration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return fmt.Errorf("target must be a duration string such as \"100ms\": %w", err)
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("target %q is not a duration (use a unit, e.g. \"100ms\" or \"3s\"): %w", s, err)
	}
	d.Duration = parsed
	return nil
}

// Empty reports whether the policy sets no objective at all.
func (s *SLOPolicy) Empty() bool {
	return s == nil || (s.TPOT == nil && s.TTFT == nil && s.E2E == nil)
}

// E2EPercentile is the end-to-end objective's percentile with its default
// applied (DefaultTTFTPercentile), or 0 when there is no such objective.
func (s *SLOPolicy) E2EPercentile() int {
	if s == nil || s.E2E == nil {
		return 0
	}
	if s.E2E.Percentile == 0 {
		return DefaultTTFTPercentile
	}
	return int(s.E2E.Percentile)
}

// TTFTPercentile is the TTFT objective's percentile with its default applied,
// or 0 when there is no TTFT objective or it is a mean (TTFTMean).
func (s *SLOPolicy) TTFTPercentile() int {
	if s == nil || s.TTFT == nil || s.TTFT.Mean {
		return 0
	}
	if s.TTFT.Percentile == 0 {
		return DefaultTTFTPercentile
	}
	return int(s.TTFT.Percentile)
}

// TTFTMean reports whether the TTFT objective is a mean (SLOObjective.Mean).
func (s *SLOPolicy) TTFTMean() bool {
	return s != nil && s.TTFT != nil && s.TTFT.Mean
}

// TTFTStatistic is the TTFT objective's statistic in words, "mean" or
// "p90", "" with no TTFT objective.
func (s *SLOPolicy) TTFTStatistic() string {
	switch {
	case s == nil || s.TTFT == nil:
		return ""
	case s.TTFT.Mean:
		return "mean"
	}
	return "p" + strconv.Itoa(s.TTFTPercentile())
}

// TPOTPercentile is the TPOT objective's percentile, or 0 for a mean
// objective or no TPOT objective. A TPOT objective has no default
// percentile: unset, it is a mean.
func (s *SLOPolicy) TPOTPercentile() int {
	if s == nil || s.TPOT == nil {
		return 0
	}
	return int(s.TPOT.Percentile)
}

// Validate checks every objective that is set. A malformed SLO is an error and,
// like every ScalingPolicy error, drops the whole entry it is on.
func (s *SLOPolicy) Validate() error {
	if s == nil {
		return nil
	}
	if s.TPOT != nil {
		if s.TPOT.Target.Duration <= 0 {
			return errors.New("tpot.target must be a positive duration")
		}
		if p := s.TPOT.Percentile; p != 0 && (p < 50 || p > 99) {
			return fmt.Errorf("tpot.percentile must be between 50 and 99, got %d", p)
		}
		if s.TPOT.Mean && s.TPOT.Percentile != 0 {
			return errors.New("tpot.mean and tpot.percentile are both set: state one")
		}
	}
	if s.TTFT != nil {
		if s.TTFT.Target.Duration <= 0 {
			return errors.New("ttft.target must be a positive duration")
		}
		if p := s.TTFT.Percentile; p != 0 && (p < 50 || p > 99) {
			return fmt.Errorf("ttft.percentile must be between 50 and 99, got %d", p)
		}
		if s.TTFT.Mean && s.TTFT.Percentile != 0 {
			return errors.New("ttft.mean and ttft.percentile are both set: state one")
		}
	}
	if s.E2E != nil {
		if s.E2E.Target.Duration <= 0 {
			return errors.New("e2e.target must be a positive duration")
		}
		if p := s.E2E.Percentile; p != 0 && (p < 50 || p > 99) {
			return fmt.Errorf("e2e.percentile must be between 50 and 99, got %d", p)
		}
		if s.E2E.Mean {
			return errors.New("e2e.mean is not supported: an end-to-end target is a percentile")
		}
	}
	switch s.FlowControl {
	case "", SLOFlowControlEnabled, SLOFlowControlDisabled:
	default:
		return fmt.Errorf("flowControl must be %q or %q, got %q", SLOFlowControlEnabled, SLOFlowControlDisabled, s.FlowControl)
	}
	return nil
}

// PricesTTFT reports whether the policy runs the TTFT pricing: a TTFT target,
// and the SLO analyzer that reads it. A target with the analyzer unlisted is
// read by nothing.
func (c ScalingPolicy) PricesTTFT() bool {
	return c.SLOAnalyzerListed() && c.SLO != nil && c.SLO.TTFT != nil
}

// SLOAnalyzerListed reports whether the policy runs the SLO analyzer.
func (c ScalingPolicy) SLOAnalyzerListed() bool {
	return c.AnalyzerEnabled(sloAnalyzerName)
}

// WithDefaultSLO is c as a policy configured with the targets s where c sets
// none: its SLO set to a copy of s, and the SLO analyzer that reads the
// targets listed beside the analyzers c runs (saturation alone where c lists
// none, as SaturationListed reads an empty list). A target set with the
// analyzer unlisted is read by nothing, saturation's TPOT bound and decode
// fill included. A policy with an SLO of its own, or an empty s, is c as it
// is; so is the analyzer list of a policy that lists the SLO analyzer, even
// disabled. c's analyzer list is copied, never written in place.
func (c ScalingPolicy) WithDefaultSLO(s *SLOPolicy) ScalingPolicy {
	if s.Empty() || !c.SLO.Empty() {
		return c
	}
	slo := SLOPolicy{FlowControl: s.FlowControl}
	if s.TPOT != nil {
		o := *s.TPOT
		slo.TPOT = &o
	}
	if s.TTFT != nil {
		o := *s.TTFT
		slo.TTFT = &o
	}
	if s.E2E != nil {
		o := *s.E2E
		slo.E2E = &o
	}
	c.SLO = &slo
	listed := slices.ContainsFunc(c.Analyzers, func(a AnalyzerScoreConfig) bool {
		return a.EffectiveType() == sloAnalyzerName
	})
	if listed {
		return c
	}
	enabled := true
	analyzers := slices.Clone(c.Analyzers)
	if len(analyzers) == 0 {
		analyzers = append(analyzers, AnalyzerScoreConfig{Name: saturationAnalyzer, Score: 1, Enabled: &enabled})
	}
	analyzers = append(analyzers, AnalyzerScoreConfig{Name: sloAnalyzerName, Score: 1, Enabled: &enabled})
	c.Analyzers = analyzers
	return c
}

// WithSLO is c as a policy configured with the targets s sets in place of
// its own: each target s sets replaces c's, a target s leaves unset keeps
// c's, c's flow control is kept, and the SLO analyzer is listed as
// WithDefaultSLO lists it (a policy that lists it disabled keeps it
// disabled). An empty s is c as it is. Neither c's SLO nor its analyzer
// list is written in place.
func (c ScalingPolicy) WithSLO(s *SLOPolicy) ScalingPolicy {
	if s.Empty() {
		return c
	}
	var merged SLOPolicy
	if c.SLO != nil {
		merged = *c.SLO
	}
	if s.TPOT != nil {
		merged.TPOT = s.TPOT
	}
	if s.TTFT != nil {
		merged.TTFT = s.TTFT
	}
	if s.E2E != nil {
		merged.E2E = s.E2E
	}
	c.SLO = nil
	return c.WithDefaultSLO(&merged)
}

// SLOSummary renders the policy's SLO for a log line: the targets, and whether
// the analyzer that reads them is listed. "off" when neither is set.
func (c ScalingPolicy) SLOSummary() string {
	listed := c.SLOAnalyzerListed()
	if c.SLO.Empty() && !listed {
		return "off"
	}
	var parts []string
	if c.SLO != nil && c.SLO.TPOT != nil {
		if p := c.SLO.TPOTPercentile(); p != 0 {
			parts = append(parts, fmt.Sprintf("tpot p%d<=%s", p, c.SLO.TPOT.Target))
		} else {
			parts = append(parts, "tpot mean<="+c.SLO.TPOT.Target.String())
		}
	}
	if c.SLO != nil && c.SLO.TTFT != nil {
		parts = append(parts, fmt.Sprintf("ttft %s<=%s", c.SLO.TTFTStatistic(), c.SLO.TTFT.Target))
	}
	if c.SLO != nil && c.SLO.E2E != nil {
		parts = append(parts, fmt.Sprintf("e2e p%d<=%s (non-streamed)", c.SLO.E2EPercentile(), c.SLO.E2E.Target))
	}
	if len(parts) == 0 {
		parts = append(parts, "no targets")
	}
	analyzer := "analyzer not listed"
	if listed {
		analyzer = "observe"
	}
	return strings.Join(parts, ", ") + " (" + analyzer + ")"
}

// SLOMisconfiguration names a half-configured SLO -- targets the analyzer will
// never read, or the analyzer listed with nothing to aim at -- or returns "".
// It is a warning and not a Validate error, because an error would drop the
// whole policy entry and with it every threshold the operator did set.
func (c ScalingPolicy) SLOMisconfiguration() string {
	listed := c.SLOAnalyzerListed()
	switch {
	case !c.SLO.Empty() && !listed:
		return "slo targets are set but the slo analyzer is not listed under analyzers:, so nothing reads them"
	case c.SLO.Empty() && listed:
		return "the slo analyzer is listed but the policy sets no slo targets, so it has nothing to aim at"
	}
	return ""
}
