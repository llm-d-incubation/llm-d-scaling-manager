package capacity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A connector, an offload size or an offload backend each name a tier past
// the GPU; parameters with none of them name none.
func TestEngineParams_NamesKVTier(t *testing.T) {
	assert.True(t, EngineParams{KVConnector: "NixlConnector"}.NamesKVTier())
	assert.True(t, EngineParams{KVOffloadingSize: 64}.NamesKVTier())
	assert.True(t, EngineParams{KVOffloadingBackend: "native"}.NamesKVTier())
	assert.False(t, EngineParams{}.NamesKVTier())
}
