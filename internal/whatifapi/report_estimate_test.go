package whatifapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// reportPricer is the stub's pricer that also reports: every report is
// cannedReport's.
type reportPricer struct{ *stubResolver }

// Report is cannedReport, whatever is asked.
func (reportPricer) Report(context.Context, ReportQuery) (*ReportResponse, error) {
	return cannedReport(), nil
}

// reportResolver is btResolver, with the window's series and latency, whose
// pricer reports.
type reportResolver struct{ btResolver }

func (r *reportResolver) Resolve(ctx context.Context, req InputsRequest) (*Resolved, error) {
	res, err := r.btResolver.Resolve(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Pricer = reportPricer{&r.stubResolver}
	return res, nil
}

// cannedReport is a report of one shape on a fleet of 2 prefill and 2
// decode pods, at three rates inside the window btSeries measured: one the
// model prices, one near the fleet knee, and one whose TTFT it refused.
func cannedReport() *ReportResponse {
	stat := func(s string, f Figure) ReportStat { return ReportStat{Statistic: s, Figure: f} }
	sec := func(v float64) Figure { return Figure{Value: ptr(v), Unit: unitSeconds} }
	row := func(rate, share float64, ttft Figure) ReportRow {
		tp := stat("p90", sec(0.015))
		return ReportRow{Load: "r", Label: "r", Rate: rate, ShareOfKnee: ptr(share),
			TTFT:     []ReportStat{stat("p50", ttft), stat("p90", ttft)},
			TPOTMean: sec(0.012), TPOTPercentile: &tp, E2EMeanSum: sec(1.5),
			Cell: ReportCell{TTFT: stat("p90", ttft), TPOT: stat("p90", sec(0.015)), Mark: CellUnknown}}
	}
	priced := sec(0.3)
	priced.Floor = ptr(0.2)
	nearKnee := sec(1.4)
	nearKnee.Floor = ptr(0.25)
	refused := Figure{Unit: unitSeconds, Refused: &Refusal{Reason: string(whatif.NoPrefillCapacity), Detail: "stub"}}
	return &ReportResponse{Fleet: ReportFleet{Prefill: 2, Decode: 2, DecodeVariant: "d", PrefillFrom: "recording", DecodeFrom: "recording"},
		Shapes: []ReportShape{{Label: "measured", Table: []ReportRow{row(4, 0.3, priced), row(6, 0.9, nearKnee), row(5, 0.5, refused)},
			Flags: []string{}, Assumed: []string{}}}}
}

// postReport posts a report and decodes it, and returns its body.
func postReport(t *testing.T, h http.Handler, req ReportRequest) (ReportResponse, string) {
	t.Helper()
	code, body := post(t, h, "/v1/report", req)
	require.Equal(t, http.StatusOK, code, string(body))
	var out ReportResponse
	require.NoError(t, json.Unmarshal(body, &out))
	return out, string(body)
}

// reportFigures is every TTFT and TPOT figure of r's tables, with its
// family.
func reportFigures(r *ReportResponse) (figs []*Figure, families []string) {
	for i := range r.Shapes {
		for j := range r.Shapes[i].Table {
			row := &r.Shapes[i].Table[j]
			for k := range row.TTFT {
				figs, families = append(figs, &row.TTFT[k].Figure), append(families, whatif.EstimateTTFT)
			}
			figs, families = append(figs, &row.TPOTMean, &row.TPOTPercentile.Figure), append(families, whatif.EstimateTPOT, whatif.EstimateTPOT)
			figs, families = append(figs, &row.Cell.TTFT.Figure, &row.Cell.TPOT.Figure), append(families, whatif.EstimateTTFT, whatif.EstimateTPOT)
		}
	}
	return figs, families
}

// Every TTFT and TPOT figure of a report's tables carries an estimate only
// with estimates on (Config.Estimates, ReportRequest.Estimates,
// slo.SwitchLatencyEstimates), as a plan's and a backtest's do: off, the
// answer carries none; on, nothing else of it moves, byte for byte. A
// figure the model priced keeps its own value, a TTFT near the fleet knee
// is a bound from below at its no-queue floor with no band, and a refused
// TTFT is read off the source's own measured steps.
func TestReportEstimates_OnlyWithTheSwitch(t *testing.T) {
	run := func(server bool, asked *bool) (ReportResponse, string) {
		h := New(Config{Resolver: &reportResolver{}, WhatifSchema: "schema-v3", Estimates: server}).Handler()
		return postReport(t, h, ReportRequest{InputsID: inputsOf(t, h), Estimates: asked})
	}
	off, offJSON := run(false, nil)
	assert.NotContains(t, offJSON, `"estimate"`, "off, no figure carries an estimate")
	no := false
	_, askedOff := run(true, &no)
	assert.Equal(t, offJSON, askedOff, "a request that turns them off reads as the server off, byte for byte")
	yes := true
	_, askedOn := run(false, &yes)
	assert.Contains(t, askedOn, `"estimate"`, "a request turns them on")

	on, onJSON := run(true, nil)
	figs, families := reportFigures(&on)
	require.Len(t, figs, 3*6, "three rows of six latency figures")
	for i, f := range figs {
		require.NotNil(t, f.Estimate, "figure %d (%s) carries an estimate", i, families[i])
		assert.NotEmpty(t, f.Estimate.Source, "figure %d names its source", i)
		f.Estimate = nil
	}
	stripped, err := json.Marshal(on)
	require.NoError(t, err)
	want, err := json.Marshal(off)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(stripped), "on, only the estimates are added")
	assert.Equal(t, strings.Count(onJSON, `"estimate"`), len(figs), "no estimate outside the tables")

	on, _ = run(true, nil)
	rows := on.Shapes[0].Table
	model := rows[0].TTFT[1].Estimate
	assert.Equal(t, string(whatif.EstimateModel), model.Source)
	assert.Equal(t, 0.3, *model.Value, "the model's own value")
	assert.Equal(t, string(whatif.EstimateModel), rows[0].TPOTMean.Estimate.Source)

	for _, e := range []*Estimate{rows[1].TTFT[1].Estimate, rows[1].Cell.TTFT.Estimate} {
		assert.Equal(t, string(whatif.EstimateNearKnee), e.Source)
		assert.Equal(t, string(whatif.AtLeast), e.Bound, "near the knee the TTFT is a bound from below")
		require.NotNil(t, e.Value)
		assert.Equal(t, 0.25, *e.Value, "at least its no-queue floor")
		assert.Nil(t, e.Band, "no band: never a point or a ±")
		assert.True(t, strings.HasPrefix(e.Reason, "near an uncertain knee"), e.Reason)
	}
	assert.Equal(t, string(whatif.EstimateModel), rows[1].TPOTMean.Estimate.Source, "a TPOT is not near the prefill knee")

	fb := rows[2].TTFT[1]
	assert.Nil(t, fb.Value, "the refused TTFT stays refused")
	require.NotNil(t, fb.Estimate.Value, fb.Estimate.Reason)
	assert.Contains(t, []string{string(whatif.EstimateTrend), string(whatif.EstimateBound)}, fb.Estimate.Source)
	assert.Equal(t, string(whatif.NoPrefillCapacity), fb.Estimate.ModelRefused)
	assert.NotNil(t, fb.Estimate.Band, "a trend carries a band")
}

// The shipped calibration holds no band for a TTFT near the knee, at any
// statistic or class, from either side: such a TTFT is a bound from below
// at its no-queue floor, which the page shows as "at least", never as a
// point or a "±" (api.md, latency estimates). A calibration that adds one
// fails here, so the page and the guide change with it.
func TestEstimates_NoBandNearTheKnee(t *testing.T) {
	env := whatif.DefaultEnvelope()
	ts := &trendSet{pd: true}
	for _, q := range backtestStats {
		for _, prefill := range []int{1, 2} {
			for _, f := range []Figure{{Value: ptr(1)}, {Value: ptr(1), Flags: []string{string(whatif.VPLowerBound)}}} {
				class := ts.classOf(f, whatif.EstimateTTFT, prefill)
				for _, side := range []whatif.BoundSide{"", whatif.AtLeast} {
					_, ok := env.EstimateBand(whatif.EstimateNearKnee, side, whatif.EstimateTTFT, whatif.StatisticName(q), class)
					assert.False(t, ok, "a near-knee band at %s, %v, side %q", whatif.StatisticName(q), class, side)
				}
			}
		}
	}
}
