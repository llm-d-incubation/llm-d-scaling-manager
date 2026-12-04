package learnreplay

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// observeFillSpreads notes the cycle's decode rows of in, read at at, of the
// variants v names (decodeKVRow), in f, and returns the fill spread of each
// row that reads one over its pod's latest scrapes (whatif.FillSpreadIndex,
// CycleSample.DecodeFillSpread). A row needs its instant fill and its
// running count read; a row with either unread starts its pod's trace again.
// The controller's slo analyzer reads its own rows the same way
// (whatif.FillTraces), so both sides read one spread.
func observeFillSpreads(f whatif.FillTraces, in domain.AnalyzerInput, at time.Time, v SeriesVariants) []float64 {
	roles := rolesOf(in)
	var out []float64
	for _, rm := range in.ReplicaMetrics {
		role := v.role(rm.VariantName, domain.CanonicalRole(roles[rm.VariantName]))
		if !decodeKVRow(rm, role, v) {
			continue
		}
		key := [2]string{rm.VariantName, rm.PodName}
		s, ok := whatif.FillScrapeOf(rm, at)
		if !ok {
			f.Forget(key)
			continue
		}
		if d, ok := f.Observe(key, s); ok {
			out = append(out, d)
		}
	}
	return out
}
