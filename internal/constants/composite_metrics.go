package constants

// The composite's contributor series.
const (
	// LLMSMCompositeContributor is a per-variant, per-analyzer gauge: 1 when
	// the analyzer's need was among those the composite chose the variant's
	// replicas from this cycle, 0 when the policy lists the analyzer and it
	// did not (no reading, no figure for the variant, or past its staleness
	// grace). The observe-only slo analyzer is never listed.
	LLMSMCompositeContributor = "llmsm_composite_contributor"
)
