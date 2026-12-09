package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// Without --policy the replayed controller runs at the documented band, and
// its words say the deployed policy was not read; with one it runs at the
// file's band, and a policy that lists the slo analyzer disabled says the
// SLO sizes nothing.
func TestControllerPolicyOf_SaysWhichPolicyTheReplayRunsAt(t *testing.T) {
	got, err := controllerPolicyOf("")
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != whatifapi.ControllerPolicyDefaults || got.ScaleUpThreshold != config.DefaultScaleUpThreshold || got.ScaleDownBoundary != config.DefaultScaleDownBoundary {
		t.Errorf("no --policy: %+v, want the defaults", got)
	}
	if !strings.Contains(got.Words, "not read") {
		t.Errorf("no --policy: words %q do not say the policy was not read", got.Words)
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "policy.yaml")
	body := "scaleUpThreshold: 0.8\nscaleDownBoundary: 0.6\nanalyzers:\n- name: saturation\n  enabled: true\n- name: slo\n  enabled: false\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = controllerPolicyOf(file)
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != whatifapi.ControllerPolicyFile || got.ScaleUpThreshold != 0.8 || got.ScaleDownBoundary != 0.6 || !got.SLODisabled {
		t.Errorf("--policy: %+v, want 0.8 / 0.6 from the file with the slo analyzer disabled", got)
	}
	if strings.Contains(got.Words, "not read") || !strings.Contains(got.Words, "sizes nothing") {
		t.Errorf("--policy: words %q", got.Words)
	}

	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("scaleUpThresold: 0.8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := controllerPolicyOf(bad); err == nil {
		t.Error("a misspelt key was accepted")
	}
}
