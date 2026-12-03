package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// frontier places a count only where the counts known say it: the smallest
// known count that holds with the one below known not to (or 1); none
// where the bound is known not to hold; a miss otherwise.
func TestFrontier(t *testing.T) {
	known := func(m map[int]bool) func(int) (bool, bool) {
		return func(n int) (bool, bool) { h, ok := m[n]; return h, ok }
	}
	n, ok, err := frontier(8, known(map[int]bool{1: false, 2: false, 4: false, 8: true, 6: true, 5: false}))
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, 6, n)

	n, ok, err = frontier(8, known(map[int]bool{1: true}))
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, 1, n)

	_, ok, err = frontier(8, known(map[int]bool{1: false, 8: false}))
	require.NoError(t, err)
	assert.False(t, ok, "the bound fails: none holds")

	_, _, err = frontier(8, known(map[int]bool{1: false, 4: false, 8: true}))
	assert.True(t, ErrCurveMiss(err), "5 to 7 unknown: a miss, not 8")

	_, _, err = frontier(8, known(map[int]bool{1: false}))
	assert.True(t, ErrCurveMiss(err), "nothing known to hold, the bound unknown")
}

// Off the fleets priced, a count is read between the rates priced where
// their counts agree; else the next rate's up; above them all the highest
// scaled by the rate; with none priced, nothing.
func TestLimitCurve_Bracket(t *testing.T) {
	sized := func(d, p int) CurveCount { return CurveCount{Decode: d, Prefill: p, Status: BucketSized} }
	c := &LimitCurve{warmed: []warmedCount{{rate: 10, n: sized(4, 2)}, {rate: 11, n: sized(4, 2)}, {rate: 12, n: sized(5, 2)}}}
	n, exact, ok := c.bracket(10.5)
	assert.True(t, ok && exact)
	assert.Equal(t, sized(4, 2), n)
	n, exact, ok = c.bracket(11.5)
	assert.True(t, ok)
	assert.False(t, exact, "4 and 5 around it")
	assert.Equal(t, sized(5, 2), n, "the higher rate's")
	n, exact, ok = c.bracket(15)
	assert.True(t, ok)
	assert.False(t, exact)
	assert.Equal(t, sized(7, 3), n, "5 and 2 scaled by 15/12, up")
	_, _, ok = (&LimitCurve{}).bracket(1)
	assert.False(t, ok)
}
