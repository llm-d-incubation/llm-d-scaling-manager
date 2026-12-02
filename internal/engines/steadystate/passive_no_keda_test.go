package steadystate

import (
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/passive"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/registry"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/variant"
)

// TestActiveRefusedWithoutKEDAIsSaidOnce: a variant the configuration sets
// active while KEDA is absent resolves passive with source noKEDA, and the
// refusal is logged once, not every cycle. A variant passive by its own
// layer is not called refused.
func TestActiveRefusedWithoutKEDAIsSaidOnce(t *testing.T) {
	refused := 0
	logger := funcr.New(func(_, args string) {
		if strings.Contains(args, "Active refused") {
			refused++
		}
	}, funcr.Options{})
	e := &Engine{}
	va := &variant.Variant{ObjectMeta: metav1.ObjectMeta{Name: "d", Namespace: "ns"},
		Spec: variant.Spec{ModelID: "m"}}
	forced := passiveVariantState{mode: passive.Hold, source: config.PassiveSourceNoKEDA}
	e.reportPassiveChange(logger, va, "d", passiveVariantState{}, forced, registry.Target{})
	e.reportPassiveChange(logger, va, "d", forced, forced, registry.Target{})
	if refused != 1 {
		t.Fatalf("refused said %d times over two cycles, want 1", refused)
	}
	own := passiveVariantState{mode: passive.Hold, source: config.PassiveSourceFlag}
	e.reportPassiveChange(logger, va, "d2", passiveVariantState{}, own, registry.Target{})
	if refused != 1 {
		t.Fatalf("a variant passive by its own layer was called refused")
	}
}
