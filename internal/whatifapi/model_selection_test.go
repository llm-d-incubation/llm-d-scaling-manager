package whatifapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// inputsOver is an inputs document of a P/D fleet whose resolver read its
// class over a window of span.
func inputsOver(span time.Duration) *InputsResponse {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	return &InputsResponse{
		Fleet: FleetInfo{Prefill: &RoleInfo{Variant: "p", Replicas: 2}, Decode: RoleInfo{Variant: "d", Replicas: 4}},
		ClassSignals: &whatif.ClassSignals{PrefillRole: true, DecodeRole: domain.RoleDecode, PrefillPods: 2, DecodePods: 4,
			From: from, To: from.Add(span)},
	}
}

// The provisional entry reaches the answer: a P/D fleet read over 24 h is
// priced with v2 and TPOT v2, and models names each as provisional with its
// reason, as the API sends it; a P/D fleet on a 3 h lab window is classic.
func TestSelectModelsFor_TheProvisionalEntryReachesTheAnswer(t *testing.T) {
	day := SelectModelsFor(ClassOfInputs(inputsOver(24*time.Hour)), "", "")
	b, err := json.Marshal(day)
	require.NoError(t, err)
	var wire struct {
		TTFT, TPOT struct {
			Model, Class, Reason string
			Provisional          bool
		}
	}
	require.NoError(t, json.Unmarshal(b, &wire))
	assert.Equal(t, string(whatif.QueueRankMixture), wire.TTFT.Model)
	assert.Equal(t, whatif.TPOTRenewalLognormal, wire.TPOT.Model)
	assert.Contains(t, wire.TTFT.Class, "R=pd")
	assert.Contains(t, wire.TTFT.Class, "L=long")
	assert.Contains(t, wire.TTFT.Reason, "for class cell R=pd,L=long (provisional: DEV evidence, not a scored verdict (A4.1 part 1:")
	assert.Contains(t, wire.TPOT.Reason, "for class cell R=pd,L=long (provisional: client CV (")
	assert.True(t, wire.TTFT.Provisional)
	assert.True(t, wire.TPOT.Provisional)

	req := InputsRequest{}
	require.True(t, byClass(&req, day))
	assert.Equal(t, string(whatif.QueueRankMixture), req.TTFTModel)
	assert.False(t, req.RankMixtureKVHold || req.RankMixtureRemainderSpread, "v2 as shipped: the variant's modes are not set")
	assert.Equal(t, whatif.TPOTRenewalLognormal, req.TPOTModel)

	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), day.TTFT.Fallback, "v2nl-line is behind v2")

	// A short window takes v2nl-line without its modes, and the classic
	// TPOT model.
	lab := SelectModelsFor(ClassOfInputs(inputsOver(3*time.Hour)), "", "")
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), lab.TTFT.Model)
	assert.True(t, lab.TTFT.NoModes)
	assert.True(t, lab.TTFT.Provisional)
	assert.Empty(t, lab.TPOT.Model)
	assert.Contains(t, lab.TTFT.Class, "L=short")
	short := InputsRequest{}
	require.True(t, byClass(&short, lab))
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), short.TTFTModel)
	assert.False(t, short.RankMixtureKVHold || short.RankMixtureRemainderSpread, "v2nl-line without its modes")

	// The chain, as the answer names it: v2 abstained and v2nl-line priced
	// in its place.
	fell := day.PricedBy(&TTFTModelInfo{Model: string(whatif.QueueRankMixtureNLLine), FellFrom: string(whatif.QueueRankMixture),
		FellWhy: "a0 negative"}, nil)
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), fell.TTFT.Model)
	assert.Contains(t, fell.TTFT.Reason, "v2nl-line without modes, after v2 abstained (a0 negative)")
	both := day.PricedBy(&TTFTModelInfo{Model: string(whatif.QueueRankMixtureNLLine), Abstained: "too short",
		FellFrom: string(whatif.QueueRankMixture), FellWhy: "a0 negative"}, nil)
	assert.Empty(t, both.TTFT.Model, "the classic model and its band")
	assert.Equal(t, "classic: v2 abstained (a0 negative); v2nl-line without modes abstained (too short)", both.TTFT.Reason)

	// An answer shows the block only where a latency chose a model, and
	// shows it as priced: a model that abstained still shows it.
	agg := inputsOver(3 * time.Hour)
	agg.Fleet.Prefill = nil
	agg.ClassSignals.PrefillRole, agg.ClassSignals.DecodeRole, agg.ClassSignals.PrefillPods = false, domain.RoleBoth, -1
	unheld := SelectModelsFor(ClassOfInputs(agg), "", "")
	assert.True(t, day.Chose())
	assert.True(t, lab.Chose())
	assert.False(t, unheld.Chose())
	assert.Nil(t, unheld.Shown(unheld), "an aggregated fleet is the answer before the table: no models block")
	priced := day.Priced("too short", "")
	require.NotNil(t, day.Shown(priced))
	assert.Equal(t, priced, *day.Shown(priced))
	off := SelectModelsFor(ClassOfInputs(inputsOver(24*time.Hour)), whatif.ModelOff, whatif.ModelOff)
	assert.Nil(t, off.Shown(off), "off on both: no models block")
}
