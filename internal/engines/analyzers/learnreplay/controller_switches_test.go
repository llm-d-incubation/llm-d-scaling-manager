package learnreplay

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
)

// Every name the controller's LLMSM_ANALYZER_SWITCHES accepts has a row in
// the switch registry: a switch no run drives is not one an operator may
// turn on.
func TestControllerAnalyzerSwitches_EveryNameHasARow(t *testing.T) {
	names := steadystate.AnalyzerSwitchNames()
	require.NotEmpty(t, names)
	rows := mergedRows()
	for _, name := range names {
		_, ok := rows[name]
		require.True(t, ok, "LLMSM_ANALYZER_SWITCHES accepts %s, which has no row in replaySwitches or earlierSeams", name)
	}
}

// The planner's recipe can be listed: every saturation and slo switch
// PlannerSwitches sets, on or off, written as LLMSM_ANALYZER_SWITCHES
// entries, sets exactly that switch to that value in that package, and no
// entry is refused. So a passive controller can run with the planner's
// switches, including the ones the planner turns off and the controller's
// constructor turns on.
func TestControllerAnalyzerSwitches_ThePlannerRecipeIsAccepted(t *testing.T) {
	want := map[string]map[string]bool{}
	entries := make([]string, 0, len(PlannerSwitches()[PackageSaturation])+len(PlannerSwitches()[PackageSLO]))
	off := 0
	for _, pkg := range []string{PackageSaturation, PackageSLO} {
		for name, set := range PlannerSwitches()[pkg] {
			if want[pkg] == nil {
				want[pkg] = map[string]bool{}
			}
			want[pkg][name] = set
			entries = append(entries, name+"="+strconv.FormatBool(set))
			if !set {
				off++
			}
		}
	}
	require.Positive(t, off, "premise: the planner turns some switch off")
	got, rejected := steadystate.AnalyzerSwitchSets(entries)
	require.Empty(t, rejected)
	require.Equal(t, want, got)
}
