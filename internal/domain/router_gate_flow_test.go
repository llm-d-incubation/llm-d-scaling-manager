package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func provided(v float64) Param[float64] { return Param[float64]{Value: v, Source: ParamProvided} }

func detector(kind string) Param[string] { return Param[string]{Value: kind, Source: ParamProvided} }

// Under a max-saturation detector the stage is saturated when any child is,
// so of several detectors of one type the stricter value of each parameter
// is priced; the decode stage's detectors are not the prefill gate's.
func TestFlowControlRead_TheStricterOfEachParameter(t *testing.T) {
	g := &RouterGate{EPPs: []EPPGate{{Role: RolePrefill,
		TTLSeconds: provided(900),
		Stages: []GateStage{
			{Stage: RoleDecode, Name: "decode-cap", Detector: detector(DetectorConcurrency), Cap: provided(2)},
			{Stage: RolePrefill, Name: "queue-a", Detector: detector(DetectorUtilization), Cap: provided(6), KV: provided(0.9)},
			{Stage: RolePrefill, Name: "queue-b", Detector: detector(DetectorUtilization), Cap: provided(4), KV: provided(1)},
			{Stage: RolePrefill, Name: "cap-a", Detector: detector(DetectorConcurrency), Cap: provided(12),
				Mode: Param[string]{Value: ModeRequests, Source: ParamProvided}},
			{Stage: RolePrefill, Name: "cap-b", Detector: detector(DetectorConcurrency), Cap: provided(8), TokenCap: provided(1.4e6),
				Mode: Param[string]{Value: ModeHybrid, Source: ParamProvided}},
		}}, {Role: RoleDecode, TTLSeconds: provided(20)}}}
	r := g.FlowControlRead()
	assert.Empty(t, r.Assumed)
	assert.Equal(t, []float64{4, 0.9, 8, 1.4e6, 900, 20},
		[]float64{r.QueueThreshold.Value, r.KVThreshold.Value, r.RequestCap.Value, r.TokenCap.Value, r.TTLSeconds.Value, r.DecodeTTLSeconds.Value})
	assert.Equal(t, []string{"queue-a", "queue-b", "cap-a", "cap-b"}, r.Detectors)
}

// Nothing read is the router's defaults, source default, and says why.
func TestFlowControlRead_NothingReadIsTheDefaults(t *testing.T) {
	var g *RouterGate
	r := g.FlowControlRead()
	assert.NotEmpty(t, r.Assumed)
	assert.Equal(t, ParamDefault, r.QueueThreshold.Source)
	assert.Equal(t, [2]float64{DefaultGateQueueDepth, DefaultGateKVThreshold}, [2]float64{r.QueueThreshold.Value, r.KVThreshold.Value})
	assert.False(t, r.RequestCap.Known())
	assert.True(t, r.TTLSeconds.Known(), "the default TTL, named")

	// A concurrency detector alone holds prefill: its cap is priced, the
	// utilization thresholds are the defaults, flagged.
	g = &RouterGate{EPPs: []EPPGate{{Role: RouterRoleSingle, Stages: []GateStage{
		{Name: "cap", Detector: detector(DetectorConcurrency), Cap: provided(8)}}}}}
	r = g.FlowControlRead()
	assert.Equal(t, 8.0, r.RequestCap.Value)
	assert.Equal(t, "no utilization detector holds the prefill stage", r.Assumed)
}
