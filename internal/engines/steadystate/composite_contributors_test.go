package steadystate

import (
	"context"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
)

// The composite's variant names the analyzers its need was chosen from: both
// while throughput sizes it, saturation alone once throughput is past its
// grace (C1-single), where before the result said only the path.
func TestCompositeNamesItsContributors(t *testing.T) {
	sat := liveEntry(domain.SaturationAnalyzerName, 800, 200)
	tp := liveEntry("throughput", 1200, 200)
	both := buildComposite(context.Background(), []allocation.NamedAnalyzerResult{sat, tp},
		[]allocation.NamedAnalyzerResult{sat, tp}, 0.85, 0.7)
	require.Len(t, both.Result.VariantCapacities, 1)
	assert.Equal(t, []string{domain.SaturationAnalyzerName, "throughput"}, both.Result.VariantCapacities[0].Contributors)

	tp.Live = false
	alone := buildComposite(context.Background(), []allocation.NamedAnalyzerResult{sat, tp},
		[]allocation.NamedAnalyzerResult{sat, tp}, 0.85, 0.7)
	vc := alone.Result.VariantCapacities[0]
	assert.Equal(t, []string{domain.SaturationAnalyzerName}, vc.Contributors)
	assert.Equal(t, string(allocation.DecisionSingle), vc.Reason)
	assert.Nil(t, sat.Result.VariantCapacities[0].Contributors, "saturation's own result is not touched")
}

// The analyzers a policy lists to size the model: the slo analyzer only
// where it sizes (slo.SwitchSLOSizes), saturation only where listed.
func TestListedSizers(t *testing.T) {
	on := true
	off := false
	p := config.ScalingPolicy{Analyzers: []config.AnalyzerScoreConfig{
		{Name: domain.SaturationAnalyzerName, Enabled: &on}, {Name: "throughput"}, {Name: domain.SLOAnalyzerName}, {Name: "external", Enabled: &off}}}
	assert.Equal(t, []string{domain.SaturationAnalyzerName, "throughput"}, listedSizers(p, false))
	assert.Equal(t, []string{domain.SaturationAnalyzerName, domain.SLOAnalyzerName, "throughput"}, listedSizers(p, true))
	p.Analyzers[0].Enabled = &off
	assert.Equal(t, []string{"throughput"}, listedSizers(p, false))
}

// A listed analyzer that stops sizing the model is said at Info, with why,
// once; and so is its return. The composite proceeded on saturation alone
// with nothing said at the default verbosity before.
func TestReportCompositeContributors_SaysWhenAListedAnalyzerDropsOut(t *testing.T) {
	var lines []string
	ctx := logr.NewContext(context.Background(), funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{}))
	p := config.ScalingPolicy{Analyzers: []config.AnalyzerScoreConfig{{Name: domain.SaturationAnalyzerName}, {Name: "throughput"}}}
	sat, tp := liveEntry(domain.SaturationAnalyzerName, 800, 200), liveEntry("throughput", 1200, 200)
	e := &Engine{}
	cycle := func(eligible ...allocation.NamedAnalyzerResult) {
		lines = nil
		c := buildComposite(ctx, []allocation.NamedAnalyzerResult{sat, tp}, eligible, 0.85, 0.7)
		e.reportCompositeContributors(ctx, "ns", "m", p, eligible, c, false)
	}
	said := func(msg string) []string {
		var out []string
		for _, l := range lines {
			if strings.Contains(l, msg) {
				out = append(out, l)
			}
		}
		return out
	}
	const dropped, back = "a listed analyzer sizes no variant", "a listed analyzer sizes the model again"

	cycle(sat, tp)
	assert.Empty(t, said(dropped), "both size it")
	cycle(sat)
	got := said(dropped)
	require.Len(t, got, 1, "the drop-out is said: %v", lines)
	assert.Contains(t, got[0], `"analyzer"="throughput"`)
	assert.Contains(t, got[0], "no informative result within its staleness grace")
	cycle(sat)
	assert.Empty(t, said(dropped), "once, not every cycle")
	cycle(sat, tp)
	assert.Len(t, said(back), 1, "the return is said")

	e.forgetCompositeContributors("ns", "m")
	assert.Empty(t, e.compositeContributors)
}
