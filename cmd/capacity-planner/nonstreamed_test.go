package main

import (
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// --e2e reads as --ttft reads: a duration and an optional @pNN; no
// percentile is the mean.
func TestParseE2E(t *testing.T) {
	for in, want := range map[string]whatif.E2ETarget{
		"20s":      {Seconds: 20},
		"20s@p90":  {Seconds: 20, Percentile: 0.9},
		"1.5m@p95": {Seconds: 90, Percentile: 0.95},
	} {
		got, err := parseE2E(in)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v, want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"20", "0s", "-1s", "20s@90", "20s@p100"} {
		if _, err := parseE2E(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

// The text row says the non-streamed requests are not in the TTFT, and the
// target's verdict.
func TestNonStreamedText(t *testing.T) {
	ns := whatif.NonStreamed{Share: 0.044, OutputTokens: 512, Source: "streaming-label", Mean: 12, P50: 11.5, P90: 14, P95: 16,
		Target: whatif.E2ETarget{Seconds: 13, Percentile: 0.9}, AtTarget: 14}
	if v := nonStreamedValue(ns); v != "14.00 s" {
		t.Errorf("value %q", v)
	}
	b := nonStreamedBasis(ns)
	for _, want := range []string{"not in the TTFT", "share 4.4%", "512 output tokens", "e2e target p90 <= 13.00 s: 14.00 s, missed"} {
		if !strings.Contains(b, want) {
			t.Errorf("basis lacks %q: %s", want, b)
		}
	}
	ns.Refused = "no mix"
	if v, b := nonStreamedValue(ns), nonStreamedBasis(ns); v != "-" || !strings.HasPrefix(b, "not priced: no mix") || strings.Contains(b, "missed") {
		t.Errorf("refused %q %q", v, b)
	}
}

// day-plan's --e2e reaches its request as the API's end-to-end objective.
func TestDayPlan_TheE2ETargetReachesTheRequest(t *testing.T) {
	f := dayPlanFlags{e2e: "30s@p95"}
	req, err := f.request()
	if err != nil || req.SLO == nil || req.SLO.E2E == nil || req.SLO.E2E.Statistic != "p95" || *req.SLO.E2E.Target != 30 {
		t.Fatalf("request %+v %v", req.SLO, err)
	}
	f = dayPlanFlags{}
	if req, err := f.request(); err != nil || req.SLO != nil {
		t.Errorf("no target: %+v %v", req.SLO, err)
	}
	f = dayPlanFlags{e2e: "30"}
	if _, err := f.request(); err == nil {
		t.Error("a bare number accepted")
	}
}
