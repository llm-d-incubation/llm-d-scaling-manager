package steadystate

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	llmdvariant "github.com/llm-d-incubation/llm-d-scaling-manager/internal/variant"
)

// kvTransferReader is the saturation analyzer's KV transfer row
// (saturation.SwitchPlannerKVTransfer): whether it reads the transfer.
type kvTransferReader interface {
	ReadsKVTransfer() bool
}

// kvTransferNamespaces is the namespaces of modelGroups whose collection
// reads the KV transfer row's inputs this cycle
// (collector.ReadKVTransferInputsIn): those holding a variant whose engine
// arguments, as the capacity store filed them, name a KV connector or an
// offload (saturation.NamesKVTransfer), while the saturation analyzer reads
// the transfer. Nil otherwise, so a fleet with neither issues nothing new.
func (e *Engine) kvTransferNamespaces(modelGroups map[string][]llmdvariant.Variant) map[string]bool {
	reader, ok := e.analyzers.saturationCaps().analyzer.(kvTransferReader)
	if !ok || !reader.ReadsKVTransfer() || e.capacityStore == nil {
		return nil
	}
	var namespaces map[string]bool
	for _, vas := range modelGroups {
		for i := range vas {
			va := &vas[i]
			if namespaces[va.Namespace] {
				break
			}
			rec := e.capacityStore.Get(va.Namespace, va.Spec.ModelID, va.Name)
			if rec == nil || !saturation.NamesKVTransfer(rec.EngineParams) {
				continue
			}
			if namespaces == nil {
				namespaces = map[string]bool{}
			}
			namespaces[va.Namespace] = true
		}
	}
	return namespaces
}
