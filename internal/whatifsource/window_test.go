package whatifsource

import (
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Pod recreated under its name is the new Pod at once. kube-state-metrics
// labels a Pod's series with its uid: the old uid's Ready=1 at the step
// before, carried as a missed sample, was read after the new uid's Ready=0
// at the step (fleet.go reads the last sample of a name), and the new Pod
// read Ready.
func TestQueryCarried_ASameNameRestartIsTheNewPod(t *testing.T) {
	const q = `kube_pod_status_ready{namespace="ns",condition="true"}`
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	step := 15 * time.Second
	series := func(pod, uid string, at time.Time, v float64) *model.Sample {
		return &model.Sample{Metric: model.Metric{"__name__": "kube_pod_status_ready", "namespace": "ns", "condition": "true", "pod": model.LabelValue(pod),
			"uid": model.LabelValue(uid)}, Value: model.SampleValue(v), Timestamp: model.TimeFromUnixNano(at.UnixNano())}
	}
	t1, t2 := t0.Add(step), t0.Add(2*step)
	a := &rangeAnswer{byTime: map[model.Time]model.Vector{
		// Two scrapes back an older Pod of the name; one back the old Pod,
		// Ready, beside another Pod the step misses.
		model.TimeFromUnixNano(t0.UnixNano()): {series("m-0", "uid-older", t0, 1), series("m-1", "uid-b", t0, 1)},
		model.TimeFromUnixNano(t1.UnixNano()): {series("m-0", "uid-old", t1, 1)},
		// At the step the new Pod of the name, not Ready; m-1's sample missed.
		model.TimeFromUnixNano(t2.UnixNano()): {series("m-0", "uid-new", t2, 0)},
	}}
	a.once.Do(func() {})
	w := newWindowAPI(nil, t0, t2, step, 0, nil)
	w.memo[q] = a
	w.setStep(t2)

	vec, err := w.queryCarried(t.Context(), q, time.Minute)
	require.NoError(t, err)
	ready := map[string]bool{}
	uids := map[string][]string{}
	for _, s := range vec {
		// As fleet.go reads it: the last sample of a Pod name wins.
		ready[string(s.Metric["pod"])] = s.Value == 1
		uids[string(s.Metric["pod"])] = append(uids[string(s.Metric["pod"])], string(s.Metric["uid"]))
	}
	assert.False(t, ready["m-0"], "the new Pod is not Ready: %v", uids["m-0"])
	assert.Equal(t, []string{"uid-new"}, uids["m-0"], "only the step's own series of the name")
	assert.True(t, ready["m-1"], "a Pod the step missed is still carried")

	t.Run("of two carried, the nearer one", func(t *testing.T) {
		w.setStep(t2)
		delete(a.byTime, model.TimeFromUnixNano(t2.UnixNano()))
		vec, err := w.queryCarried(t.Context(), q, time.Minute)
		require.NoError(t, err)
		var got []string
		for _, s := range vec {
			if s.Metric["pod"] == "m-0" {
				got = append(got, string(s.Metric["uid"]))
			}
		}
		assert.Equal(t, []string{"uid-old"}, got)
	})
}

// A step longer than the carry carries nothing: a Pod deleted after the
// step before read Ready one whole step late when the reach was the step.
func TestQueryCarried_AStepLongerThanTheCarryCarriesNothing(t *testing.T) {
	const q = `kube_pod_status_ready{namespace="ns",condition="true"}`
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	step := 5 * time.Minute
	t1 := t0.Add(step)
	gone := &model.Sample{Metric: model.Metric{"__name__": "kube_pod_status_ready", "namespace": "ns", "condition": "true", "pod": "m-gone",
		"uid": "uid-gone"}, Value: 1, Timestamp: model.TimeFromUnixNano(t0.UnixNano())}
	a := &rangeAnswer{byTime: map[model.Time]model.Vector{
		model.TimeFromUnixNano(t0.UnixNano()): {gone},
		model.TimeFromUnixNano(t1.UnixNano()): {},
	}}
	a.once.Do(func() {})
	w := newWindowAPI(nil, t0, t1, step, 0, nil)
	w.memo[q] = a
	w.setStep(t1)

	vec, err := w.queryCarried(t.Context(), q, time.Minute)
	require.NoError(t, err)
	assert.Empty(t, vec, "a Pod last seen a 5-minute step ago is not carried past a 1-minute reach")
}
