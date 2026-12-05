package config

import (
	"time"

	yaml "gopkg.in/yaml.v3"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SLOPolicy e2e", func() {
	parse := func(doc string) (ScalingPolicy, error) {
		var p ScalingPolicy
		err := yaml.Unmarshal([]byte(doc), &p)
		return p, err
	}

	It("reads an end-to-end target for the non-streamed requests, p90 by default", func() {
		p, err := parse("slo:\n  ttft: {target: 3s}\n  e2e: {target: 20s}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(p.SLO.E2E.Target.Duration).To(Equal(20 * time.Second))
		Expect(p.SLO.E2EPercentile()).To(Equal(DefaultTTFTPercentile))
		Expect(p.SLO.Validate()).To(Succeed())
		Expect(p.SLOSummary()).To(ContainSubstring("e2e p90<=20s (non-streamed)"))
		p, err = parse("slo:\n  e2e: {target: 20s, percentile: 95}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(p.SLO.E2EPercentile()).To(Equal(95))
		Expect(p.SLO.Empty()).To(BeFalse())
	})

	It("has no end-to-end target unless one is set", func() {
		p, err := parse("slo:\n  ttft: {target: 3s}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(p.SLO.E2E).To(BeNil())
		Expect(p.SLO.E2EPercentile()).To(BeZero())
		Expect(p.SLOSummary()).NotTo(ContainSubstring("e2e"))
	})

	DescribeTable("refuses an end-to-end target no question can ask",
		func(doc, want string) {
			p, err := parse(doc)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.SLO.Validate()).To(MatchError(ContainSubstring(want)))
		},
		Entry("no target", "slo:\n  e2e: {target: 0s}\n", "e2e.target"),
		Entry("a percentile out of range", "slo:\n  e2e: {target: 20s, percentile: 100}\n", "e2e.percentile"),
	)

	It("carries the end-to-end target through the defaults and the overrides", func() {
		e2e := &SLOObjective{Target: SLODuration{20 * time.Second}}
		got := ScalingPolicy{}.WithDefaultSLO(&SLOPolicy{E2E: e2e})
		Expect(got.SLO.E2E).To(Equal(e2e))
		Expect(got.SLO.E2E).NotTo(BeIdenticalTo(e2e), "copied, not shared")
		ttft := &SLOObjective{Target: SLODuration{3 * time.Second}}
		got = ScalingPolicy{SLO: &SLOPolicy{TTFT: ttft}}.WithSLO(&SLOPolicy{E2E: e2e})
		Expect(got.SLO.TTFT).To(Equal(ttft))
		Expect(got.SLO.E2E).To(Equal(e2e))
	})
})
