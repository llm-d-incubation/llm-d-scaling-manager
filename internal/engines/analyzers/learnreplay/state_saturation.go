package learnreplay

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// noteSaturation counts, per variant, each row of in that is a saturation
// event (whatif.SaturationEventOf, at the cycle's queueLengthThreshold) by
// the resource it names (whatif.NameSaturation), with the symptoms read as
// the controller reads them (whatif.SaturationSymptomsOf): the step cap the
// store's arguments state, the cycle's kvCacheThreshold and the router's
// gate. A cycle with no policy names none. Reported only
// (VariantState.SaturationEvents): no figure reads it.
func noteSaturation(tally map[string]whatif.SaturationTally, in domain.AnalyzerInput, store *capacity.Store) {
	policy, _ := in.Config.(*config.ScalingPolicy)
	if policy == nil {
		return
	}
	for _, rm := range in.ReplicaMetrics {
		if !whatif.SaturationEventOf(rm, policy.QueueLengthThreshold) {
			continue
		}
		var params *capacity.EngineParams
		if rec := store.Get(in.Namespace, in.ModelID, rm.VariantName); rec != nil {
			params = rec.EngineParams
		}
		named := whatif.NameSaturation(whatif.SaturationSymptomsOf(rm, params.StatedBatchCap(), rm.Ranks(),
			policy.KvCacheThreshold, in.FlowControlPools))
		t := tally[rm.VariantName]
		if t == nil {
			t = whatif.SaturationTally{}
			tally[rm.VariantName] = t
		}
		t[named.Resource]++
	}
}
