package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func p64(v float64, s ParamSource) Param[float64] { return Param[float64]{Value: v, Source: s} }
func pstr(v string, s ParamSource) Param[string]  { return Param[string]{Value: v, Source: s} }

// decodeGate is a decode role-EPP with a concurrency cap on every stage.
func decodeGate(capV, ttl float64, s ParamSource) RouterGate {
	return RouterGate{EPPs: []EPPGate{{Role: RoleDecode, TTLSeconds: p64(ttl, s),
		Stages: []GateStage{{Name: "cap", Detector: pstr(DetectorConcurrency, s), Cap: p64(capV, s), Mode: pstr(ModeRequests, s)}}}}}
}

func TestRouterGateFill_TheHigherSourceWins(t *testing.T) {
	metric := RouterGate{Layout: pstr(RouterLayoutCoordinated, ParamMetric),
		EPPs: []EPPGate{{Role: RoleDecode, Stages: []GateStage{{Name: "cap", Cap: p64(25, ParamMetric)}}}}}
	cluster := decodeGate(20, 20, ParamCluster)
	cluster.EPPs = append(cluster.EPPs, EPPGate{Role: RolePrefill, TTLSeconds: p64(900, ParamCluster)})
	cluster.Notes = []string{"n"}

	g := metric.Fill(cluster)
	d := g.EPP(RoleDecode)
	require.NotNil(t, d)
	assert.Equal(t, p64(25, ParamMetric), d.Stages[0].Cap, "the metric's cap")
	assert.Equal(t, ParamCluster, d.Stages[0].Detector.Source, "what the metric does not give")
	assert.Equal(t, p64(20, ParamCluster), d.TTLSeconds)
	require.NotNil(t, g.EPP(RolePrefill), "a role only the lower source has is added")
	assert.Equal(t, []string{"n"}, g.Notes)
	assert.False(t, metric.EPP(RoleDecode).TTLSeconds.Known(), "Fill does not change its receiver")

	// A stage on another stage name is a stage of its own.
	other := RouterGate{EPPs: []EPPGate{{Role: RoleDecode, Stages: []GateStage{{Stage: RolePrefill, Name: "cap"}}}}}
	o1, o2 := other.Fill(cluster), cluster.Fill(other)
	assert.Len(t, o1.EPP(RoleDecode).Stages, 1, "lower stage \"\" matches any stage")
	assert.Len(t, o2.EPP(RoleDecode).Stages, 2)
}

func TestRouterGateWithDefaults_SaysWhy(t *testing.T) {
	g := RouterGate{EPPs: []EPPGate{{Role: RouterRoleSingle,
		Read: ConfigRead{Outcome: ReadForbidden, Verb: "get", Resource: "configmaps", Namespace: "team-a", Name: "cfg"}}}}.WithDefaults()
	e := g.EPPs[0]
	assert.Equal(t, Param[float64]{Value: DefaultGateTTLSeconds, Source: ParamDefault,
		Note: "read forbidden: get configmaps cfg in ns team-a; the router's default at v1.0.0"}, e.TTLSeconds)
	assert.Equal(t, "default (band; read forbidden: get configmaps cfg in ns team-a; the router's default at v1.0.0)", e.TTLSeconds.SourceWords())
	assert.Equal(t, DefaultRouterVersion, e.Version.Value)
	require.Len(t, e.Stages, 1)
	assert.Equal(t, DetectorUtilization, e.Stages[0].Detector.Value)
	assert.Equal(t, float64(DefaultGateQueueDepth), e.Stages[0].Cap.Value)
	assert.Equal(t, DefaultGateKVThreshold, e.Stages[0].KV.Value)
	assert.Equal(t, RouterLayoutUnknown, g.Layout.Value)

	co := RouterGate{Layout: pstr(RouterLayoutCoordinated, ParamMetric)}.WithDefaults()
	require.Len(t, co.EPPs, 2)
	assert.Equal(t, "default (band; not read; the router's default at v1.0.0)", co.EPPs[1].TTLSeconds.SourceWords())

	conc := decodeGate(0, 0, ParamCluster)
	conc.EPPs[0].Stages[0].Cap = Param[float64]{}
	cs := conc.WithDefaults().EPPs[0].Stages[0]
	assert.Equal(t, Param[float64]{Value: DefaultGateConcurrency, Source: ParamDefault, Note: "not read"}, cs.Cap)
	assert.False(t, cs.KV.Known(), "a concurrency detector has no KV threshold")
}

// The decode queue takes read and given values only: a default is not a
// reading, and a cap in tokens is not a request count.
func TestRouterGateDecodeQueueFeed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		g        RouterGate
		cap, ttl float64
	}{
		{"cluster", decodeGate(20, 20, ParamCluster), 20, 20},
		{"provided", decodeGate(12, 7, ParamProvided), 12, 7},
		{"defaults are not readings", decodeGate(20, 20, ParamDefault), 0, 0},
		{"no decode EPP", RouterGate{EPPs: []EPPGate{{Role: RouterRoleSingle}}}, 0, 0},
		{"ttl 0 is eviction off, not a TTL", decodeGate(20, 0, ParamCluster), 20, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, l := tc.g.DecodeQueueFeed()
			assert.Equal(t, [2]float64{tc.cap, tc.ttl}, [2]float64{c, l})
		})
	}
	tokens := decodeGate(20, 20, ParamCluster)
	tokens.EPPs[0].Stages[0].Mode = pstr(ModeTokens, ParamCluster)
	c, _ := tokens.DecodeQueueFeed()
	assert.Zero(t, c)
	prefillStage := decodeGate(20, 20, ParamCluster)
	prefillStage.EPPs[0].Stages[0].Stage = RolePrefill
	c, _ = prefillStage.DecodeQueueFeed()
	assert.Zero(t, c)
	var none *RouterGate
	c, l := none.DecodeQueueFeed()
	assert.Zero(t, c+l)
}

func TestRouterGateLines(t *testing.T) {
	g := decodeGate(20, 20, ParamCluster)
	g.Layout = pstr(RouterLayoutCoordinated, ParamMetric)
	lines := g.Lines()
	words := make([]string, 0, len(lines))
	for _, l := range lines {
		words = append(words, l.Words())
	}
	assert.Equal(t, []string{
		"router: layout coordinated (metric)",
		"router decode EPP: ttl 20 s (cluster)",
		"router decode EPP, detector cap: detector concurrency (cluster)",
		"router decode EPP, detector cap: cap 20 (cluster)",
		"router decode EPP, detector cap: mode requests (cluster)",
	}, words)
	var none *RouterGate
	assert.Nil(t, none.Lines())
}

func TestConfigReadWords(t *testing.T) {
	assert.Empty(t, ConfigRead{Outcome: ReadOK}.Words())
	assert.Empty(t, ConfigRead{}.Words())
	assert.Equal(t, "read notfound: list pods in ns team-a (no Pod)",
		ConfigRead{Outcome: ReadNotFound, Verb: "list", Resource: "pods", Namespace: "team-a", Detail: "no Pod"}.Words())
}

// The TTL a configuration leaves unset follows the router's version: 60 s
// from v0.10.0, none before; a version that does not parse resolves
// nothing.
func TestRouterDefaultTTLSeconds_FollowsTheVersion(t *testing.T) {
	for v, want := range map[string]float64{"v0.10.0": 60, "v1.0.0": 60, "v1.1.0-rc.2": 60, "v0.9.0": 0, "v0.3.2": 0} {
		got, _, ok := RouterDefaultTTLSeconds(v)
		assert.True(t, ok, v)
		assert.Equal(t, want, got, v)
	}
	for _, v := range []string{"", "main-abc", "1.0.0", "v1"} {
		_, _, ok := RouterDefaultTTLSeconds(v)
		assert.False(t, ok, v)
	}

	unset := func(version string) EPPGate {
		e := EPPGate{Role: RoleDecode, TTLSeconds: Param[float64]{Note: TTLUnsetNote}, NoEndpointTTLSeconds: Param[float64]{Note: TTLUnsetNote}}
		if version != "" {
			e.Version = pstr(version, ParamCluster)
		}
		return e
	}
	e := unset("v1.0.0")
	e.ResolveVersionDefaults(ParamCluster)
	assert.Equal(t, Param[float64]{Value: 60, Source: ParamCluster, Note: "defaultRequestTTL not set: the router's default at v1.0.0"}, e.TTLSeconds)
	assert.Equal(t, 60.0, e.NoEndpointTTLSeconds.Value)
	e = unset("v0.9.0")
	e.ResolveVersionDefaults(ParamCluster)
	assert.Equal(t, Param[float64]{Value: 0, Source: ParamCluster,
		Note: "defaultRequestTTL not set: no default TTL at v0.9.0 (before v0.10.0): only the request's context ends the wait"}, e.TTLSeconds)
	g := RouterGate{EPPs: []EPPGate{e}}
	c, ttl := g.DecodeQueueFeed()
	assert.Zero(t, c+ttl, "no TTL is not a TTL the queue takes")

	// No version: left for WithDefaults, which names the pinned release.
	e = unset("")
	e.ResolveVersionDefaults(ParamCluster)
	assert.False(t, e.TTLSeconds.Known())
	d := RouterGate{EPPs: []EPPGate{e}}.WithDefaults().EPPs[0]
	assert.Equal(t, Param[float64]{Value: 60, Source: ParamDefault, Note: "defaultRequestTTL not set; the router's default at v1.0.0"}, d.TTLSeconds)
	// A branch build: the pinned release's, said so.
	e = unset("main-abc")
	d = RouterGate{EPPs: []EPPGate{e}}.WithDefaults().EPPs[0]
	assert.Equal(t, ParamDefault, d.TTLSeconds.Source)
	assert.Contains(t, d.TTLSeconds.Note, "main-abc does not read as a release")
	// A TTL set is never replaced.
	e = unset("v1.0.0")
	e.TTLSeconds = p64(20, ParamCluster)
	e.ResolveVersionDefaults(ParamCluster)
	assert.Equal(t, p64(20, ParamCluster), e.TTLSeconds)
}
