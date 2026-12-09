package config

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// labSingleEPP is the shape this repository's own install deploys
// (deploy/lib/epp-flow-control.values.yaml): flow control on, no detector
// named, so the router registers its default utilization detector with its
// defaults, and no in-flight producer.
const labSingleEPP = `apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
featureGates:
- flowControl
plugins:
- type: queue-scorer
- type: kv-cache-utilization-scorer
- type: prefix-cache-scorer
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
    weight: 2
`

// Synthetic role EPPs behind a coordinator, with neutral names and values
// chosen for the test only: the prefill EPP gates its prefill stage on a
// waiting-only utilization detector (its named producer is not in the
// config) and a hybrid concurrency guard, and its decode stage on a
// concurrency cap fed by a producer it does not define; the decode EPP gates
// on a concurrency cap with its own in-flight producer.
const (
	fixturePrefillEPP = `apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
featureGates: [flowControl]
plugins:
- name: pf-queue
  type: utilization-detector
  parameters:
    queueDepthThreshold: 4
    inFlightLoadProducerName: not-here
- name: pf-guard
  type: concurrency-detector
  parameters:
    maxConcurrency: 8
    concurrencyMode: hybrid
- name: dc-cap
  type: concurrency-detector
  parameters:
    maxConcurrency: 20
    inFlightLoadProducerName: peer-feed
- name: gate
  type: max-saturation-detector
  parameters:
    detectors: [pf-queue, pf-guard, dc-cap]
    stages:
      pf-queue: [prefill]
      pf-guard: [prefill]
      dc-cap: [decode]
- name: some-future-scorer
  type: a-plugin-nobody-knows
flowControl:
  defaultRequestTTL: 900s
  saturationDetector:
    pluginRef: gate
`
	fixtureDecodeEPP = `apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
featureGates: [flowControl]
plugins:
- type: inflight-load-producer
- name: decode-cap
  type: concurrency-detector
  parameters:
    maxConcurrency: 20
flowControl:
  defaultRequestTTL: 20s
  saturationDetector:
    pluginRef: decode-cap
`
	fixtureCoordinator = `server:
  listen_addr: ":8080"
pipeline:
  kv_connector: kv-nixl
  steps:
  - type: render
  - type: prefill
  - type: decode
`
)

func TestParseEPPConfig_LabSingleEPPIsTheRoutersDefaultDetector(t *testing.T) {
	e, err := ParseEPPConfig([]byte(labSingleEPP), domain.RouterRoleSingle, domain.ParamCluster)
	require.NoError(t, err)
	require.Len(t, e.Stages, 1)
	s := e.Stages[0]
	assert.Equal(t, "utilization-detector", s.Name)
	assert.Equal(t, "", s.Stage)
	assert.Equal(t, domain.DetectorUtilization, s.Detector.Value)
	assert.Equal(t, domain.ParamCluster, s.Detector.Source)
	// Unset keys read as the router's defaults, from the cluster, said so.
	assert.Equal(t, domain.Param[float64]{Value: domain.DefaultGateQueueDepth, Source: domain.ParamCluster,
		Note: "queueDepthThreshold not set: the router's default"}, s.Cap)
	assert.Equal(t, domain.DefaultGateKVThreshold, s.KV.Value)
	assert.Equal(t, float64(domain.DefaultGateHeadroom), s.Headroom.Value)
	assert.False(t, s.Credit.Value, "no in-flight producer in this config")
	// The TTL's default depends on the router's version, which the document
	// does not carry: unknown, noted, for the version read beside it.
	assert.Equal(t, domain.Param[float64]{Note: domain.TTLUnsetNote}, e.TTLSeconds)
	assert.Equal(t, e.TTLSeconds, e.NoEndpointTTLSeconds)
	assert.Empty(t, e.Notes)
}

func TestParseEPPConfig_CompositeRoleEPPs(t *testing.T) {
	p, err := ParseEPPConfig([]byte(fixturePrefillEPP), domain.RolePrefill, domain.ParamProvided)
	require.NoError(t, err)
	assert.Equal(t, 900.0, p.TTLSeconds.Value)
	assert.Equal(t, domain.ParamProvided, p.TTLSeconds.Source)
	assert.Empty(t, p.TTLSeconds.Note)
	require.Len(t, p.Stages, 3)
	q, g, d := p.Stages[0], p.Stages[1], p.Stages[2]
	assert.Equal(t, [3]string{"prefill", "pf-queue", domain.DetectorUtilization}, [3]string{q.Stage, q.Name, q.Detector.Value})
	assert.Equal(t, 4.0, q.Cap.Value)
	assert.False(t, q.Credit.Value, "its producer is not in this config: waiting only")
	assert.Contains(t, q.Credit.Note, `"not-here" is not in this config`)
	assert.Equal(t, [3]string{"prefill", "pf-guard", domain.DetectorConcurrency}, [3]string{g.Stage, g.Name, g.Detector.Value})
	assert.Equal(t, 8.0, g.Cap.Value)
	assert.Equal(t, domain.ModeHybrid, g.Mode.Value)
	assert.Equal(t, float64(domain.DefaultGateTokenConcurrency), g.TokenCap.Value)
	assert.Equal(t, [3]string{"decode", "dc-cap", domain.DetectorConcurrency}, [3]string{d.Stage, d.Name, d.Detector.Value})
	assert.Equal(t, 20.0, d.Cap.Value)
	assert.Equal(t, domain.FeedUnresolved, d.Feed)
	assert.Equal(t, domain.ModeRequests, d.Mode.Value)
	// The unknown plugin is tolerated: it is not a detector, so nothing names
	// it; nothing failed.
	require.Len(t, p.Notes, 0)

	dec, err := ParseEPPConfig([]byte(fixtureDecodeEPP), domain.RoleDecode, domain.ParamCluster)
	require.NoError(t, err)
	assert.Equal(t, 20.0, dec.TTLSeconds.Value)
	require.Len(t, dec.Stages, 1)
	assert.Equal(t, domain.FeedOwnInFlight, dec.Stages[0].Feed)
	assert.Equal(t, 20.0, dec.Stages[0].Cap.Value)
}

func TestParseEPPConfig_UnknownDetectorAndOldShapes(t *testing.T) {
	unknown := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- name: mine
  type: shiny-new-detector
flowControl:
  saturationDetector: {pluginRef: mine}
  priorityBands:
  - priority: 10
    defaultRequestTTL: 5s
`
	e, err := ParseEPPConfig([]byte(unknown), domain.RouterRoleSingle, domain.ParamCluster)
	require.NoError(t, err)
	require.Len(t, e.Stages, 1)
	assert.Equal(t, domain.DetectorUnknown, e.Stages[0].Detector.Value)
	assert.False(t, e.Stages[0].Cap.Known(), "an unknown detector's cap is not read")
	joined := strings.Join(e.Notes, "; ")
	assert.Contains(t, joined, "shiny-new-detector, which the gate reader does not know")
	assert.Contains(t, joined, "flowControl feature gate is not on")
	assert.Contains(t, joined, "priority band 10 sets its own defaultRequestTTL 5s")

	legacy := `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins: []
saturationDetector:
  queueDepthThreshold: 7
  kvCacheUtilThreshold: 0.9
`
	l, err := ParseEPPConfig([]byte(legacy), domain.RouterRoleSingle, domain.ParamCluster)
	require.NoError(t, err)
	require.Len(t, l.Stages, 1)
	assert.Equal(t, 7.0, l.Stages[0].Cap.Value)
	assert.Equal(t, 0.9, l.Stages[0].KV.Value)

	_, err = ParseEPPConfig([]byte("kind: Deployment\n"), "", domain.ParamCluster)
	assert.ErrorContains(t, err, "want EndpointPickerConfig")
	_, err = ParseEPPConfig([]byte("kind: [unclosed"), "", domain.ParamCluster)
	assert.Error(t, err)
}

func TestParseCoordinatorConfig(t *testing.T) {
	c, err := ParseCoordinatorConfig([]byte(fixtureCoordinator))
	require.NoError(t, err)
	assert.Equal(t, []string{"render", "prefill", "decode"}, c.Steps)
	_, err = ParseCoordinatorConfig([]byte("server: {}\n"))
	assert.ErrorContains(t, err, "no pipeline steps")
}

func TestParseRouterConfigFlag(t *testing.T) {
	for v, want := range map[string]RouterConfigFile{
		"a.yaml":                    {Role: domain.RouterRoleSingle, Path: "a.yaml"},
		"role=prefill:/x/p.yaml":    {Role: domain.RolePrefill, Path: "/x/p.yaml"},
		"role=decode:C:/d.yaml":     {Role: domain.RoleDecode, Path: "C:/d.yaml"},
		"coordinator=/x/coord.yaml": {Coordinator: true, Path: "/x/coord.yaml"},
	} {
		got, err := ParseRouterConfigFlag(v)
		require.NoError(t, err, v)
		assert.Equal(t, want, got, v)
	}
	for _, v := range []string{"", "role=both:x", "role=decode", "role=decode:", "coordinator="} {
		_, err := ParseRouterConfigFlag(v)
		assert.Error(t, err, v)
	}
}

func TestProvidedRouterGate_LayoutAndOverrides(t *testing.T) {
	files := map[string]string{"p": fixturePrefillEPP, "d": fixtureDecodeEPP, "c": fixtureCoordinator, "s": labSingleEPP}
	read := func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("no such file")
	}
	g, err := ProvidedRouterGate([]RouterConfigFile{{Role: domain.RolePrefill, Path: "p"}, {Role: domain.RoleDecode, Path: "d"},
		{Coordinator: true, Path: "c"}}, read)
	require.NoError(t, err)
	assert.Equal(t, domain.RouterLayoutCoordinated, g.Layout.Value)
	require.NotNil(t, g.Coordinator)
	capE, ttl := g.DecodeQueueFeed()
	assert.Equal(t, [2]float64{20, 20}, [2]float64{capE, ttl}, "the decode EPP's cap and TTL, provided")

	s, err := ProvidedRouterGate([]RouterConfigFile{{Role: domain.RouterRoleSingle, Path: "s"}}, read)
	require.NoError(t, err)
	assert.Equal(t, domain.RouterLayoutSingle, s.Layout.Value)

	_, err = ProvidedRouterGate([]RouterConfigFile{{Role: domain.RoleDecode, Path: "d"}, {Role: domain.RoleDecode, Path: "d"}}, read)
	assert.ErrorContains(t, err, "two files for decode")
	_, err = ProvidedRouterGate([]RouterConfigFile{{Role: domain.RoleDecode, Path: "missing"}}, read)
	assert.ErrorContains(t, err, "no such file")

	// The flags beat the file they sit beside; a role with no file gets one.
	o := RouterGateOverrides{DecodeCap: 12, DecodeTTLSeconds: 7, PrefillTTLSeconds: 30, Threshold: 3, KVThreshold: 0.7, Form: "b2"}.Apply(g)
	capE, ttl = o.DecodeQueueFeed()
	assert.Equal(t, [2]float64{12, 7}, [2]float64{capE, ttl})
	assert.Equal(t, 30.0, o.EPP(domain.RolePrefill).TTLSeconds.Value)
	assert.Equal(t, "b2", o.Form.Value)
	_, ttlBefore := g.DecodeQueueFeed()
	assert.Equal(t, 20.0, ttlBefore, "Apply does not change its input")
	bare := RouterGateOverrides{DecodeCap: 5}.Apply(domain.RouterGate{})
	capE, _ = bare.DecodeQueueFeed()
	assert.Equal(t, 5.0, capE)

	assert.NoError(t, CheckGateForm(""))
	assert.NoError(t, CheckGateForm("a''"))
	assert.Error(t, CheckGateForm("c"))
}
