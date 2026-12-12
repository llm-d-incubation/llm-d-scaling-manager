package config

import (
	"fmt"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

// configMapKind is the kind of a ConfigMap as kubectl get -o yaml writes it.
const configMapKind = "ConfigMap"

// fromConfigMap is the configuration a --router-config file holds: the file
// as it is, or, where it is a ConfigMap (kubectl get configmap NAME -o
// yaml), the one value of its data that is the configuration. holds says
// whether a data value is one. A ConfigMap that holds none, or more than
// one, is an error naming its keys.
func fromConfigMap(data []byte, what string, holds func([]byte) bool) ([]byte, error) {
	var cm struct {
		Kind string            `json:"kind"`
		Data map[string]string `json:"data"`
	}
	if err := yaml.Unmarshal(data, &cm); err != nil || cm.Kind != configMapKind {
		return data, nil
	}
	keys := make([]string, 0, len(cm.Data))
	for k := range cm.Data {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var found []string
	for _, k := range keys {
		if holds([]byte(cm.Data[k])) {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 1:
		return []byte(cm.Data[found[0]]), nil
	case 0:
		return nil, fmt.Errorf("the ConfigMap holds no %s (data keys: %s)", what, strings.Join(keys, ", "))
	}
	return nil, fmt.Errorf("the ConfigMap holds %d %ss (%s): give one in its own file", len(found), what, strings.Join(found, ", "))
}

// isEPPConfig says whether data is an EndpointPickerConfig.
func isEPPConfig(data []byte) bool {
	var head struct {
		Kind string `json:"kind"`
	}
	return yaml.Unmarshal(data, &head) == nil && head.Kind == eppConfigKind
}

// isCoordinatorConfig says whether data is a coordinator configuration: one
// with pipeline steps.
func isCoordinatorConfig(data []byte) bool {
	var doc coordinatorConfig
	return yaml.Unmarshal(data, &doc) == nil && doc.Pipeline != nil && len(doc.Pipeline.Steps) > 0
}
