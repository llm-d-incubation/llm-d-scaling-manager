package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The saturation tail and the planner-fill decode read a variant's own full
// fit fitted again at the eps they price (stepShareLine): readings at one
// to five sequences fit a blended intercept, and the refit's is the batched
// one. A variant with no moments this cycle (a held, borrowed or prior
// line), and eps 0, price the line as it stands.
func TestStepShareLine_FullFitIsFittedAtTheShare(t *testing.T) {
	const eps = 0.055
	obs := make([]itl.Observation, 27)
	for i := range obs {
		k := 0.15 + 0.025*float64(i)
		n := k * 6.67
		obs[i] = itl.Observation{K: k, ITLSec: 0.0142*(1-eps*itl.SingleStepFraction(max(n, 1))) + 92.6e-6*n, Sequences: n}
	}
	line, ok := itl.Fit(obs)
	require.True(t, ok)
	c := &cycle{itlModels: map[string]itl.Model{"own": line, "borrowed": line},
		itlStepMoments: map[string]itl.StepMoments{"own": itl.FitMoments(obs)}}

	got := c.stepShareLine("own", eps)
	assert.InDelta(t, 0.0142, got.B, 1e-9, "the batched intercept")
	assert.InDelta(t, 92.6e-6*6.67, got.A, 1e-9)
	require.Greater(t, got.B/line.B-1, 0.04, "premise: the line's own B is the blend")
	assert.Equal(t, line, c.stepShareLine("own", 0), "eps 0: the line, to the bit")
	assert.Equal(t, line, c.stepShareLine("borrowed", eps), "no moments: the line as it stands")
	assert.True(t, c.stepShareLine("absent", eps).IsZero())
}
