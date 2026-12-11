package main

import (
	"flag"
	"strconv"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// Serve's SLO flags: the SLO a source whose scaling policy sets none starts
// from on the page, in place of the page's own 1 s TTFT p90 and 50 ms TPOT
// mean. A source's policy still wins, and a page user can still set any
// other target.
const (
	serveTTFTTargetFlag = "ttft-target"
	serveTPOTTargetFlag = "tpot-target"
)

// serveSLO is --ttft-target and --tpot-target as given, and what they read.
type serveSLO struct {
	ttft, tpot string
}

// register adds the flags to fs.
func (s *serveSLO) register(fs *flag.FlagSet) {
	fs.StringVar(&s.ttft, serveTTFTTargetFlag, "", "the TTFT target a source whose scaling policy sets none starts from on the page, as 8s@p90 (p90 when no statistic is given); default the page's 1s@p90")
	fs.StringVar(&s.tpot, serveTPOTTargetFlag, "", "the TPOT target a source whose scaling policy sets none starts from on the page, as 50ms or 60ms@p90 (the mean when no statistic is given); default the page's 50ms mean")
}

// objectives is the two targets as policy objectives, nil where a flag is
// not given, marked as the server's; an unreadable value is a usage error.
func (s *serveSLO) objectives() (ttft, tpot *whatifapi.PolicyObjective, err error) {
	if ttft, err = serveObjective(serveTTFTTargetFlag, s.ttft, "p90"); err != nil {
		return nil, nil, err
	}
	if tpot, err = serveObjective(serveTPOTTargetFlag, s.tpot, "mean"); err != nil {
		return nil, nil, err
	}
	return ttft, tpot, nil
}

// serveObjective reads one target flag, its statistic stat where it names
// none.
func serveObjective(name, value, stat string) (*whatifapi.PolicyObjective, error) {
	if value == "" {
		return nil, nil
	}
	if !strings.Contains(value, "@") {
		value += "@" + stat
	}
	o, err := objectiveOf(name, value)
	if err != nil {
		return nil, err
	}
	if err := whatifapi.CheckStatistic(o.Statistic); err != nil {
		return nil, usagef("--%s %q: %v", name, value, err)
	}
	return &whatifapi.PolicyObjective{Statistic: o.Statistic, Seconds: *o.Target, From: whatifapi.PolicyFromServer}, nil
}

// withServerSLO is p with the server's targets where the source's policy
// sets none.
func withServerSLO(p whatifapi.PolicyInfo, ttft, tpot *whatifapi.PolicyObjective) whatifapi.PolicyInfo {
	if p.TTFT == nil && ttft != nil {
		o := *ttft
		p.TTFT = &o
	}
	if p.TPOT == nil && tpot != nil {
		o := *tpot
		p.TPOT = &o
	}
	return p
}

// controllerSLO is the page's targets (whatifapi.ControllerSLO) as the
// objectives the replayed controller runs at in place of the recording
// policy's (steadystate.ControllerReplayOptions.SLO), nil where it gets
// neither.
// Only what a controller's policy can state is carried: a TPOT target as a
// mean, and a TTFT target as a mean (config.SLOObjective.Mean) or at a
// whole percentile from p50 to p99 (config.SLOPolicy.Validate). A target outside that is left out of the
// controller's policy, and the page still prices it.
func controllerSLO(ttft, tpot *whatifapi.PolicyObjective) *config.SLOPolicy {
	var s config.SLOPolicy
	if tpot != nil && tpot.Statistic == backtestMean && tpot.Seconds > 0 {
		s.TPOT = &config.SLOObjective{Target: config.SLODuration{Duration: seconds(tpot.Seconds)}}
	}
	if ttft != nil && ttft.Seconds > 0 && ttft.Statistic == backtestMean {
		s.TTFT = &config.SLOObjective{Target: config.SLODuration{Duration: seconds(ttft.Seconds)}, Mean: true}
	} else if ttft != nil && ttft.Seconds > 0 {
		p, err := strconv.Atoi(strings.TrimPrefix(ttft.Statistic, "p"))
		if err == nil && strings.HasPrefix(ttft.Statistic, "p") && p >= 50 && p <= 99 {
			s.TTFT = &config.SLOObjective{Target: config.SLODuration{Duration: seconds(ttft.Seconds)},
				Percentile: config.SLOPercentile(p)}
		}
	}
	if s.Empty() {
		return nil
	}
	return &s
}
