package passive

import (
	"slices"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/registry"
)

// TestResolverRefused: with KEDA absent, Refused names the registered models
// the configuration sets active -- here the controller-wide default -- and
// not one set passive; with KEDA present it names none. It is what the
// in-controller keda.crd check fails on.
func TestResolverRefused(t *testing.T) {
	passive := true
	cfg := config.NewTestConfig()
	cfg.UpdateScalingPolicyConfig(map[string]config.ScalingPolicy{
		"m": {ModelID: "acme/quiet", Namespace: "ns", Passive: &passive},
	})
	reg := registry.New(0)
	reg.Observe("ns", "chat-a", map[string]string{registry.ModelIDKey: "acme/chat"})
	reg.Observe("ns", "chat-b", map[string]string{registry.ModelIDKey: "acme/chat"})
	reg.Observe("ns", "quiet", map[string]string{registry.ModelIDKey: "acme/quiet"})
	reg.Observe("ns", "pool", map[string]string{})
	r := &Resolver{Config: cfg, Registry: reg}

	if got := r.Refused(); got != nil {
		t.Errorf("KEDA present: Refused = %v, want none", got)
	}
	cfg.SetKEDAAbsent(true)
	if got, want := r.Refused(), []string{"ns/acme/chat"}; !slices.Equal(got, want) {
		t.Errorf("KEDA absent: Refused = %v, want %v", got, want)
	}
	config.SetPassiveDefaultForTest(cfg, true)
	if got := r.Refused(); got != nil {
		t.Errorf("KEDA absent, every model passive: Refused = %v, want none", got)
	}
	var nilResolver *Resolver
	if got := nilResolver.Refused(); got != nil {
		t.Errorf("nil resolver: Refused = %v, want none", got)
	}
}
