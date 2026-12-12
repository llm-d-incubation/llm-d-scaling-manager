package saturation

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The engines eps is read over follow the rows it is learned on: a group
// read engine by engine counts its engines, a group read as one row
// (itlReadsGroups) and a one-engine replica count one. StepShareEngines
// gives the SLO analyzer and the planner what the last cycle read, one
// before any, and one for a role eps does not price.
func TestStepEngines_FollowTheRowsEpsIsLearnedOn(t *testing.T) {
	group := fillGateRow()
	for w := range 4 {
		group.GroupEngines = append(group.GroupEngines,
			domain.EngineReadingOf(makeReplicaMetrics(fmt.Sprintf("p0-%d", w), "v", 25_000, 94_120, 0, 1000, 500)))
	}
	c := fillGateCycle(t, nil, domain.RoleDecode, "", true)
	c.input.ReplicaMetrics = []domain.ReplicaMetrics{group}
	assert.Equal(t, 4, c.stepEngines("v", domain.RoleDecode, moeDPParams()), "read engine by engine")
	assert.Equal(t, 1, c.stepEngines("other", domain.RoleDecode, moeDPParams()), "no row: one")

	gated := fillGateCycle(t, map[string]bool{SwitchITLLineMeanFillSEGate: true}, domain.RoleDecode, "", true)
	gated.input.ReplicaMetrics = []domain.ReplicaMetrics{group}
	require.True(t, gated.a.itlReadsGroups(domain.RoleDecode, moeDPParams()), "premise: a lockstep group is read as the group")
	assert.Equal(t, 1, gated.stepEngines("v", domain.RoleDecode, moeDPParams()), "read as the group: its sequences are the replica's")

	plain := fillGateCycle(t, nil, domain.RoleDecode, "", true)
	plain.input.ReplicaMetrics = []domain.ReplicaMetrics{fillGateRow()}
	assert.Equal(t, 1, plain.stepEngines("v", domain.RoleDecode, deploymentParams()), "one engine")

	a := c.a
	assert.Equal(t, 1, a.StepShareEngines("ns", "m", "v", domain.RoleDecode), "none read yet")
	a.noteStepEngines("ns", "m", "v", 4)
	assert.Equal(t, 4, a.StepShareEngines("ns", "m", "v", domain.RoleDecode))
	assert.Equal(t, 1, a.StepShareEngines("ns", "m", "v", domain.RolePrefill), "a prefill variant is not priced on eps")
}
