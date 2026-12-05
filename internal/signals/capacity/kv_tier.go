package capacity

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/scaletarget"
)

// NamesKVTier reports whether the parameters name a KV connector or an
// offload: the arguments under which a tier past the GPU can serve a prompt.
func (p EngineParams) NamesKVTier() bool {
	return p.KVConnector != "" || p.KVOffloadingSize > 0 || p.KVOffloadingBackend != ""
}

// KVTierNamed reports whether scaleTarget's engine arguments name a KV
// connector or an offload (EngineParams.NamesKVTier). The engine hands it to
// the collector (collector.SetKVTierNamer), which parses no engine arguments.
func KVTierNamed(scaleTarget scaletarget.ScaleTargetAccessor) bool {
	return ParseEngineArgs(inferenceengine.Detect(scaleTarget), scaleTarget).NamesKVTier()
}
