package main

import (
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// nonStreamedValue is the non-streamed row's value: their end-to-end p90, or
// "-" with none priced.
func nonStreamedValue(ns whatif.NonStreamed) string {
	if ns.Refused != "" {
		return "-"
	}
	return fmt.Sprintf("%.2f s", ns.P90)
}

// nonStreamedBasis is the non-streamed row's basis: the share, output length
// and source they were priced at, their end-to-end time at the mean and the
// percentiles, and the end-to-end target's verdict where one is set. They are
// not in the TTFT above (whatif.DecodeTerm.StreamSplit).
func nonStreamedBasis(ns whatif.NonStreamed) string {
	target := ""
	if ns.Target.Set() {
		stat := whatifapi.ReportStatisticName(ns.Target.Percentile)
		target = fmt.Sprintf("; e2e target %s <= %.2f s", stat, ns.Target.Seconds)
		if ns.Refused == "" {
			verdict := "met"
			if !ns.Met {
				verdict = "missed"
			}
			target += fmt.Sprintf(": %.2f s, %s", ns.AtTarget, verdict)
		}
	}
	if ns.Refused != "" {
		return "not priced: " + ns.Refused + target
	}
	measured := ""
	if ns.MeasuredSeconds > 0 {
		measured = fmt.Sprintf(", measured mean %.2f s", ns.MeasuredSeconds)
	}
	return fmt.Sprintf("end to end, not in the TTFT: share %.1f%%, %.0f output tokens (%s)%s; mean %.2f s, p50 %.2f s, p95 %.2f s%s",
		100*ns.Share, ns.OutputTokens, ns.Source, measured, ns.Mean, ns.P50, ns.P95, target)
}
