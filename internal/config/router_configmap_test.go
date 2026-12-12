package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const configMapEPP = `apiVersion: v1
kind: ConfigMap
metadata:
  name: epp
data:
  notes: "not a configuration"
  config.yaml: |
    apiVersion: llm-d.ai/v1alpha1
    kind: EndpointPickerConfig
    flowControl:
      defaultRequestTTL: 30s
`

// A --router-config file may be the ConfigMap as kubectl writes it: its one
// value that is the configuration is read; none or two is an error naming
// the keys; a file that is no ConfigMap is read as it is.
func TestFromConfigMap(t *testing.T) {
	got, err := fromConfigMap([]byte(configMapEPP), eppConfigKind, isEPPConfig)
	require.NoError(t, err)
	assert.True(t, isEPPConfig(got), string(got))
	assert.Contains(t, string(got), "defaultRequestTTL: 30s")

	plain := []byte("apiVersion: llm-d.ai/v1alpha1\nkind: EndpointPickerConfig\n")
	got, err = fromConfigMap(plain, eppConfigKind, isEPPConfig)
	require.NoError(t, err)
	assert.Equal(t, plain, got, "not a ConfigMap: as it is")

	_, err = fromConfigMap([]byte("kind: ConfigMap\ndata:\n  a: x\n  b: y\n"), eppConfigKind, isEPPConfig)
	assert.ErrorContains(t, err, "data keys: a, b")

	two := "kind: ConfigMap\ndata:\n  a: |\n    kind: EndpointPickerConfig\n  b: |\n    kind: EndpointPickerConfig\n"
	_, err = fromConfigMap([]byte(two), eppConfigKind, isEPPConfig)
	assert.ErrorContains(t, err, "(a, b)")
}
