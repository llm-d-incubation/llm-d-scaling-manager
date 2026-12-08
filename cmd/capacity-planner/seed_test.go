package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
)

// seed writes a ConfigMap the controller reads as LEARNED_STATE_SEED: the
// snapshot's document, marked a seed, with what the analyzers learned from
// the recording keyed per variant by its engine configuration.
func TestSeed_WritesTheControllersDocument(t *testing.T) {
	out, err := runCLI("seed", "-recording", muPaths, "-name", "cl1-seed", "-namespace", "llmsm-system")
	require.NoError(t, err)
	var cm corev1.ConfigMap
	require.NoError(t, yaml.Unmarshal([]byte(out), &cm))
	assert.Equal(t, "ConfigMap", cm.Kind)
	assert.Equal(t, "cl1-seed", cm.Name)
	assert.Equal(t, "llmsm-system", cm.Namespace)
	require.Contains(t, cm.Data, "v1", "not under the data key the controller reads")

	var doc struct {
		Version int                       `json:"version"`
		Writer  struct{ Identity string } `json:"writer"`
		State   saturation.LearnedState   `json:"state"`
	}
	require.NoError(t, json.Unmarshal([]byte(cm.Data["v1"]), &doc))
	assert.Equal(t, 1, doc.Version)
	assert.Equal(t, seedIdentity, doc.Writer.Identity)
	assert.True(t, doc.State.Seed, "the document is not marked a seed")
	require.NotEmpty(t, doc.State.Config, "no variant is keyed by its engine configuration")
	for v, fp := range doc.State.Config {
		assert.NotEmpty(t, fp, v)
	}
	assert.NotEmpty(t, doc.State.K2, "the run learned no capacity: the seed would seed nothing")
	assert.NotEmpty(t, doc.State.ITLLines, "the run fitted no latency line")
}

func TestSeed_RefusesWhatTheControllerWouldNot(t *testing.T) {
	_, err := runCLI("seed", "-recording", olsSweep, "-name", "x")
	assert.Equal(t, 2, exitCode(err), "a missing namespace is a usage error")
	_, err = runCLI("seed", "-recording", olsSweep, "-name", "x", "-namespace", "n", "-switches", "no-such-switch")
	assert.Equal(t, 2, exitCode(err), "a switch the controller refuses is a usage error")
}
