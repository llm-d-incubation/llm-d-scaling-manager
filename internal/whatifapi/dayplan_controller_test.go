package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A bucket names every analyzer that sized X on any of its cycles, and every
// decision path, by role; a source that says nothing names none.
func TestControllerOf_NamesWhatSizedIt(t *testing.T) {
	c := func(by, path string) SeriesController {
		return SeriesController{DecodeSuggested: 3, SuggestedRead: true,
			SizedBy: map[string][]string{"decode": {by}}, Paths: map[string][]string{"decode": {path}}}
	}
	a, b := c("saturation", "C1-single"), c("throughput", "C0-agree")
	b.SizedBy["decode"] = append(b.SizedBy["decode"], "saturation")
	got := controllerOf([]SeriesSample{{Controller: &a}, {Controller: &b}})
	require.NotNil(t, got)
	assert.Equal(t, map[string][]string{"decode": {"saturation", "throughput"}}, got.SizedBy)
	assert.Equal(t, map[string][]string{"decode": {"C0-agree", "C1-single"}}, got.Paths)

	plain := controllerOf([]SeriesSample{{Controller: &SeriesController{DecodeSuggested: 3, SuggestedRead: true}}})
	require.NotNil(t, plain)
	assert.Nil(t, plain.SizedBy)
	assert.Nil(t, plain.Paths)
}
