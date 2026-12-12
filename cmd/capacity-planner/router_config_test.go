package main

import (
	"errors"
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// testDecodeEPP is a synthetic decode EPP configuration: a concurrency cap
// with its own in-flight producer, and a TTL.
const testDecodeEPP = `apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
featureGates: [flowControl]
plugins:
- type: inflight-load-producer
- name: decode-cap
  type: concurrency-detector
  parameters: {maxConcurrency: 20}
flowControl:
  defaultRequestTTL: 20s
  saturationDetector: {pluginRef: decode-cap}
`

func parseRouterFlags(t *testing.T, args ...string) *routerConfigFlags {
	t.Helper()
	var r routerConfigFlags
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	r.register(fs)
	require.NoError(t, fs.Parse(args))
	return &r
}

func readTestFile(p string) ([]byte, error) {
	if p == "d.yaml" {
		return []byte(testDecodeEPP), nil
	}
	return nil, errors.New("no such file")
}

func TestRouterConfigFlags_Check(t *testing.T) {
	for _, tc := range []struct {
		args []string
		bad  bool
	}{
		{nil, false},
		{[]string{"--gate-threshold=3"}, true},
		{[]string{"--gate-form=a"}, true},
		{[]string{"--router-config=recorded"}, false},
		{[]string{"--router-config=role=decode:d.yaml", "--gate-form=b2", "--gate-threshold=3", "--gate-kv-threshold=0.7"}, false},
		{[]string{"--router-config=recorded", "--gate-kv-threshold=1.5"}, true},
		{[]string{"--router-config=recorded", "--gate-threshold=-1"}, true},
		{[]string{"--router-config=recorded", "--prefill-epp-ttl=-1s"}, true},
		{[]string{"--router-config=recorded", "--gate-form=z"}, true},
		{[]string{"--router-config=role=both:d.yaml"}, true},
		{[]string{"--router-config=role=decode:missing.yaml"}, true},
	} {
		err := parseRouterFlags(t, tc.args...).check(readTestFile)
		assert.Equal(t, tc.bad, err != nil, "%v: %v", tc.args, err)
	}
}

// The recording's gate first, then the files and flags, then the router
// code's defaults; off, the inputs document carries the defaults, each
// named as such.
func TestRouterConfigFlags_GatePrecedence(t *testing.T) {
	off := parseRouterFlags(t)
	require.NoError(t, off.check(readTestFile))
	for _, p := range off.routerParams(nil) {
		assert.Equal(t, string(domain.ParamDefault), p.Source, "%+v", p)
	}

	r := parseRouterFlags(t, "--router-config=role=decode:d.yaml")
	require.NoError(t, r.check(readTestFile))
	g := r.gate(nil)
	c, ttl := g.DecodeQueueFeed()
	assert.Equal(t, [2]float64{20, 20}, [2]float64{c, ttl}, "the file's")
	assert.Equal(t, domain.ParamProvided, g.EPP(domain.RoleDecode).TTLSeconds.Source)

	recorded := &domain.RouterGate{EPPs: []domain.EPPGate{{Role: domain.RoleDecode,
		TTLSeconds: domain.Param[float64]{Value: 30, Source: domain.ParamCluster}}}}
	g = r.gate(recorded)
	c, ttl = g.DecodeQueueFeed()
	assert.Equal(t, [2]float64{20, 30}, [2]float64{c, ttl}, "the recording's TTL, the file's cap")

	// Nothing read nor given: the defaults, which feed nothing.
	r = parseRouterFlags(t, "--router-config=recorded")
	require.NoError(t, r.check(readTestFile))
	g = r.gate(nil)
	c, ttl = g.DecodeQueueFeed()
	assert.Zero(t, c+ttl)
	params := r.routerParams(nil)
	require.NotEmpty(t, params)
	for _, p := range params {
		assert.Equal(t, string(domain.ParamDefault), p.Source, "%+v", p)
	}
}
