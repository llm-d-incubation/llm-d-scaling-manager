package whatif

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The production P/D class's TPOT verdict is labelled "provisional: client
// CV": the TPOT mean passed both bars of the cross-validation over held-out
// windows (time, load and cross-day folds) once the ITL window spanned cycles
// (issue llm-d-incubation/llm-d-scaling-manager#617). Its TTFT verdict keeps
// its own evidence, which no TPOT score moved. The table refuses a TPOT label
// whose provisional mark disagrees with the entry's, and one on an entry
// with no TPOT verdict.
func TestModelByClass_TheTPOTLabelIsClientCV(t *testing.T) {
	e := ModelByClass[0]
	require.Equal(t, "R=pd,L=long", e.Cell.String())
	assert.Equal(t, TPOTClientCV, e.TPOTEvidence)
	assert.True(t, strings.HasPrefix(e.TPOTEvidence, "provisional: client CV ("), e.TPOTEvidence)
	assert.True(t, strings.HasPrefix(e.Evidence, "provisional: DEV evidence,"), "the TTFT verdict's evidence: %s", e.Evidence)
	assert.Empty(t, ModelByClass[1].TPOTEvidence, "the short entry holds no TPOT verdict")

	_, tpot := SelectModels(ClassOf(pdSignals()), "", "", ModelByClass)
	assert.Equal(t, "TPOT v2 for class cell R=pd,L=long ("+TPOTClientCV+")", tpot.Reason)
	assert.True(t, tpot.Provisional)

	notProvisional := []ClassModels{e}
	notProvisional[0].TPOTEvidence = "client CV"
	assert.Error(t, ValidateModelTable(notProvisional), "a provisional entry's TPOT label without the prefix")
	noTPOT := []ClassModels{e}
	noTPOT[0].TPOT = ""
	assert.Error(t, ValidateModelTable(noTPOT), "a TPOT label with no TPOT verdict")
}
