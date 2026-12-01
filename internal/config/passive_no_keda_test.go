package config

import "testing"

// TestResolvePassive_KEDAAbsentForcesPassive: with KEDA absent every model
// is passive. One the layers make passive keeps its layer as the source;
// one they make active -- a per-model passive: false included -- is refused
// and reports PassiveSourceNoKEDA. With KEDA present the layers decide, as
// TestResolvePassivePrecedence pins.
func TestResolvePassive_KEDAAbsentForcesPassive(t *testing.T) {
	const ns, model = "prod", "acme/chat"
	perModel := func(v bool) ScalingPolicy {
		return ScalingPolicy{ModelID: model, Namespace: ns, Passive: boolPtr(v)}
	}
	cases := []struct {
		name       string
		flag       bool
		global     map[string]ScalingPolicy
		kedaAbsent bool
		want       bool
		wantSource string
	}{
		{name: "KEDA present, nothing set: active", want: false, wantSource: PassiveSourceFlag},
		{name: "KEDA absent, nothing set: refused", kedaAbsent: true, want: true, wantSource: PassiveSourceNoKEDA},
		{name: "KEDA absent, the flag passive: its layer", kedaAbsent: true, flag: true, want: true, wantSource: PassiveSourceFlag},
		{name: "KEDA absent, a per-model passive: false is refused", kedaAbsent: true, flag: true,
			global: map[string]ScalingPolicy{"m": perModel(false)}, want: true, wantSource: PassiveSourceNoKEDA},
		{name: "KEDA present, a per-model passive: false is active", flag: true,
			global: map[string]ScalingPolicy{"m": perModel(false)}, want: false, wantSource: PassiveSourcePerModel},
		{name: "KEDA absent, a per-model passive: true keeps its layer", kedaAbsent: true,
			global: map[string]ScalingPolicy{"m": perModel(true)}, want: true, wantSource: PassiveSourcePerModel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NewTestConfig()
			SetPassiveDefaultForTest(cfg, tc.flag)
			cfg.SetKEDAAbsent(tc.kedaAbsent)
			if tc.global != nil {
				cfg.UpdateScalingPolicyConfig(tc.global)
			}
			got, source := ResolvePassive(cfg, ns, model, nil)
			if got != tc.want || source != tc.wantSource {
				t.Errorf("ResolvePassive = (%v, %q), want (%v, %q)", got, source, tc.want, tc.wantSource)
			}
		})
	}
	// A warm pool's trigger names no model; it is passive too.
	cfg := NewTestConfig()
	cfg.SetKEDAAbsent(true)
	if got, source := ResolvePassive(cfg, ns, "", nil); !got || source != PassiveSourceNoKEDA {
		t.Errorf("a model-less trigger with KEDA absent = (%v, %q), want (true, %q)", got, source, PassiveSourceNoKEDA)
	}
}
