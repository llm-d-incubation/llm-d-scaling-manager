package learnrec

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The router-gate option names SchemaRouterGate whatever else is on; off,
// the schema is what it was.
func TestSchema_RouterGate(t *testing.T) {
	assert.Equal(t, SchemaRouterGate, Options{Dir: "/rec", RouterGate: true}.SchemaFor())
	assert.Equal(t, SchemaRouterGate, Options{Dir: "/rec", RouterGate: true, RouterDetail: true, Timings: true}.SchemaFor())
	assert.Equal(t, SchemaRouterDetail, Options{Dir: "/rec", RouterDetail: true}.SchemaFor())
	require.NoError(t, Start{Schema: SchemaRouterGate}.CheckSchema())
	require.NoError(t, Start{Schema: SchemaRouterDetail}.CheckSchema(), "a schema-3 recording still reads")
}

// An input without a gate is written as before (the old bytes,
// preDetailRouter, again byte for byte); one with a gate round-trips it,
// sources and read states included.
func TestRouterGate_OldReadsAndNewRoundTrips(t *testing.T) {
	var old Input
	require.NoError(t, Unmarshal([]byte(preDetailRouter), &old))
	assert.Nil(t, old.RouterGate)
	again, err := Marshal(old)
	require.NoError(t, err)
	assert.Equal(t, preDetailRouter, string(again))
	assert.NotContains(t, string(again), "RouterGate")

	in := old
	in.RouterGate = &domain.RouterGate{
		Layout: domain.Param[string]{Value: domain.RouterLayoutCoordinated, Source: domain.ParamMetric},
		EPPs: []domain.EPPGate{{Role: domain.RoleDecode,
			TTLSeconds: domain.Param[float64]{Value: 20, Source: domain.ParamCluster},
			Stages: []domain.GateStage{{Name: "decode-cap", Feed: domain.FeedOwnInFlight,
				Detector: domain.Param[string]{Value: domain.DetectorConcurrency, Source: domain.ParamCluster},
				Cap:      domain.Param[float64]{Value: 20, Source: domain.ParamCluster}}},
			Read: domain.ConfigRead{Outcome: domain.ReadOK}},
			{Role: domain.RolePrefill, TTLSeconds: domain.Param[float64]{Note: domain.TTLUnsetNote},
				Read: domain.ConfigRead{Outcome: domain.ReadForbidden, Verb: "get", Resource: "configmaps", Namespace: "ns", Name: "cfg"}}},
		Coordinator: &domain.CoordinatorGate{Steps: []string{"prefill", "decode"}},
		Notes:       []string{"a note"},
	}
	b, err := Marshal(in)
	require.NoError(t, err)
	var out Input
	require.NoError(t, Unmarshal(b, &out))
	assert.Equal(t, in, out)
	again, err = Marshal(out)
	require.NoError(t, err)
	assert.Equal(t, string(b), string(again))
}
