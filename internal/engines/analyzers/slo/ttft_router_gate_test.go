package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The analyzer prices flow control on the gate its input carries, with no
// switch: the prefill stage's thresholds and caps as read, and with nothing
// read the router's defaults.
func TestTTFT_TheRouterGateIsPricedWithNoSwitch(t *testing.T) {
	g := formGate(false, domain.DetectorUtilization, false, 4, domain.ParamCluster)
	g.EPPs[0].Stages = append(g.EPPs[0].Stages, domain.GateStage{Stage: domain.RolePrefill, Name: "prefill-cap",
		Detector: domain.Param[string]{Value: domain.DetectorConcurrency, Source: domain.ParamCluster},
		Mode:     domain.Param[string]{Value: domain.ModeRequests, Source: domain.ParamCluster},
		Cap:      domain.Param[float64]{Value: 8, Source: domain.ParamCluster}})
	read := onsetInputsGated(t, nil, g)
	require.Equal(t, whatif.FlowControlOn, read.flow.State)
	assert.Equal(t, [3]float64{3, 0.7, 8}, [3]float64{read.flow.QueueThreshold, read.flow.KVThreshold, read.flow.PrefillRequestCap},
		"the prefill stage's utilization thresholds and its concurrency cap, as read")

	// The same series with no gate read: the router's defaults, no cap.
	none := onsetInputsGated(t, nil, &domain.RouterGate{})
	require.Equal(t, whatif.FlowControlOn, none.flow.State)
	assert.Equal(t, [3]float64{whatif.FlowControlQueueThreshold, whatif.FlowControlKVThreshold, 0},
		[3]float64{none.flow.QueueThreshold, none.flow.KVThreshold, none.flow.PrefillRequestCap}, "nothing read: the router's defaults")
}
