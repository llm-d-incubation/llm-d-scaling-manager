package allocation

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// sloSized is the slo analyzer's result for variant "v" sized in replicas
// (domain.VariantCapacity.SizedReplicas), as prefillAsk and the online asks
// size it; with always answer on, an ask no count meets is the largest
// count searched.
func sloSized(ask int) NamedAnalyzerResult {
	const arrival = 12.0
	return NamedAnalyzerResult{
		Name: "slo",
		Live: true,
		Result: &domain.AnalyzerResult{
			TotalDemand: arrival,
			VariantCapacities: []domain.VariantCapacity{
				{VariantName: "v", PerReplicaCapacity: arrival / float64(ask), SizedReplicas: ask, Reason: "slo-ttft"},
			},
		},
	}
}

// Where the SLO path refused before, the composite read saturation's need
// alone. With always answer the SLO path asks its safe-edge count, and the
// composite takes the larger: it never asks fewer replicas than saturation.
var _ = Describe("ResolveSO with the SLO path always answering", func() {
	sat := makeAnalyzer("saturation", 1000, 200) // 5 replicas

	It("reads saturation's need alone where the SLO path refused (no data): today's count", func() {
		refused := makeAnalyzer("slo", 1000, 0)
		d := resolveSOForTest([]NamedAnalyzerResult{sat, refused}, &sat, "v")
		Expect(d.ok).To(BeTrue())
		Expect(d.n).To(Equal(5.0))
		Expect(d.contributors).To(Equal([]string{"saturation"}))
	})

	It("never goes below saturation's count when the SLO answer is smaller", func() {
		d := resolveSOForTest([]NamedAnalyzerResult{sat, sloSized(3)}, &sat, "v")
		Expect(d.ok).To(BeTrue())
		Expect(d.n).To(Equal(5.0), "the composite took the SLO path's 3 below saturation's 5")
		Expect(d.contributors).To(ConsistOf("saturation", "slo"))
	})

	It("takes the SLO path's safe-edge count where it is the larger", func() {
		d := resolveSOForTest([]NamedAnalyzerResult{sat, sloSized(8)}, &sat, "v")
		Expect(d.ok).To(BeTrue())
		Expect(d.n).To(Equal(8.0))
	})

	It("only goes up or stays from the refused case, at every SLO answer", func() {
		refused := makeAnalyzer("slo", 1000, 0)
		before := resolveSOForTest([]NamedAnalyzerResult{sat, refused}, &sat, "v").n
		for ask := 1; ask <= 20; ask++ {
			after := resolveSOForTest([]NamedAnalyzerResult{sat, sloSized(ask)}, &sat, "v").n
			Expect(after).To(BeNumerically(">=", before), "ask %d", ask)
		}
	})
})
