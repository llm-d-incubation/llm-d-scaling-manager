package domain

import "testing"

// The request-path containers a serving namespace runs, by name; an engine
// pod's engine container only on an engine pod; exporters and cache
// sidecars read as none.
func TestContainerComponent(t *testing.T) {
	for _, c := range []struct {
		name   string
		engine bool
		want   string
	}{
		{"vllm", true, ComponentEngine},
		{"vllm", false, ""},
		{"main", true, ComponentEngine},
		{"epp", false, ComponentEPP},
		{"envoy-proxy", false, ComponentGateway},
		{"coordinator", false, ComponentCoordinator},
		{"tokenizer", false, ComponentTokenizer},
		{"tokenizer", true, ComponentTokenizer},
		{"routing-proxy", true, ComponentRoutingProxy},
		{"node-exporter", false, ""},
		{"jit-cache-sidecar", true, ""},
		{"bot", false, ""},
	} {
		if got := ContainerComponent(c.name, c.engine); got != c.want {
			t.Errorf("%s (engine pod %v): %q, want %q", c.name, c.engine, got, c.want)
		}
	}
}
