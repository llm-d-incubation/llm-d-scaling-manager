package steadystate

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
)

const testSeedConfigMap = "cl1-seed"

// seedConfigMap is a seed as `capacity-planner seed` writes it, holding a
// k2 of 4000 for ns/v.
func seedConfigMap(t *testing.T) *corev1.ConfigMap {
	t.Helper()
	cm, err := LearnedStateSeedConfigMap(testSeedConfigMap, config.SystemNamespace(), "capacity-planner seed",
		sampleState(4000), time.Now())
	require.NoError(t, err)
	return cm
}

// seedEngine is an engine with the seed key set and the snapshot on or off.
func seedEngine(c client.Client, spy *stateSpy, snapshot bool, seed string) *Engine {
	cfg := config.NewTestConfig()
	config.SetLearnedStateSnapshotForTest(cfg, snapshot)
	config.SetLearnedStateSeedForTest(cfg, seed)
	return &Engine{Config: cfg, client: c, analyzers: testAnalyzers(spy)}
}

// The seed is restored through the snapshot's path, marked a seed so the
// analyzer holds it to the configuration it was fitted under -- with the
// snapshot off, and only once.
func TestASeedIsRestoredOnceMarkedASeed(t *testing.T) {
	c := fake.NewClientBuilder().WithObjects(seedConfigMap(t)).Build()
	spy := &stateSpy{}
	e := seedEngine(c, spy, false, testSeedConfigMap)
	now := time.Now()
	e.restoreLearnedState(context.Background(), now)
	require.Len(t, spy.restored, 1, "the seed was not restored")
	assert.True(t, spy.restored[0].Seed, "the seed went in as the controller's own memory")
	assert.Equal(t, []float64{4000}, spy.restored[0].K2["ns|v|m|H100|1|both|short|q5"].Values)
	assert.Equal(t, "abc123", spy.restored[0].Config["ns/v"], "the seed's key, the engine configuration, travels with it")

	e.restoreLearnedState(context.Background(), now.Add(time.Hour))
	assert.Len(t, spy.restored, 1, "the seed was restored again")

	// Read-only: nothing is written to the seed, nor, with the snapshot
	// off, anywhere.
	seedKey := client.ObjectKey{Namespace: config.SystemNamespace(), Name: testSeedConfigMap}
	var before, cm corev1.ConfigMap
	require.NoError(t, c.Get(context.Background(), seedKey, &before))
	e.writeLearnedState(context.Background(), now.Add(time.Hour))
	require.NoError(t, c.Get(context.Background(), seedKey, &cm))
	assert.Equal(t, before.ResourceVersion, cm.ResourceVersion, "the seed was written to")
	err := c.Get(context.Background(), client.ObjectKey{Namespace: config.SystemNamespace(), Name: learnedStateConfigMap}, &cm)
	assert.True(t, apierrors.IsNotFound(err), "a snapshot was written with LEARNED_STATE_SNAPSHOT off")
}

// With the snapshot on, the controller's own memory is restored first and the
// seed after it, so the analyzer can keep a variant's own entries.
func TestTheSeedIsRestoredAfterTheSnapshot(t *testing.T) {
	c := fake.NewClientBuilder().WithObjects(seedConfigMap(t)).Build()
	ctx := context.Background()
	now := time.Now()
	old := seedEngine(c, &stateSpy{state: sampleState(3000)}, true, "")
	old.restoreLearnedState(ctx, now)
	old.writeLearnedState(ctx, now)

	spy := &stateSpy{}
	seedEngine(c, spy, true, testSeedConfigMap).restoreLearnedState(ctx, now.Add(time.Minute))
	require.Len(t, spy.restored, 2)
	assert.False(t, spy.restored[0].Seed, "the snapshot went in as a seed")
	assert.Equal(t, []float64{3000}, spy.restored[0].K2["ns|v|m|H100|1|both|short|q5"].Values)
	assert.True(t, spy.restored[1].Seed, "the seed did not come second")
}

// No seed key, no seed: nothing is read, and a restart does what it did
// before the key existed.
func TestNoSeedKeyReadsNoSeed(t *testing.T) {
	var gets []string
	c := fake.NewClientBuilder().WithObjects(seedConfigMap(t)).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets = append(gets, key.Name)
			return cl.Get(ctx, key, obj, opts...)
		},
	}).Build()
	spy := &stateSpy{}
	seedEngine(c, spy, false, "").restoreLearnedState(context.Background(), time.Now())
	assert.Empty(t, spy.restored, "something was restored with no snapshot and no seed")
	assert.Empty(t, gets, "a ConfigMap was read with no snapshot and no seed")

	spy = &stateSpy{}
	gets = nil
	seedEngine(c, spy, true, "").restoreLearnedState(context.Background(), time.Now())
	assert.Empty(t, spy.restored, "the seed was read with no seed key")
	assert.Equal(t, []string{learnedStateConfigMap}, gets, "only the controller's own snapshot is read")
}

// A seed that cannot be read is retried; one that is absent, or of another
// version, is not, and seeds nothing.
func TestASeedThatCannotBeReadIsRetried(t *testing.T) {
	forbidden := true
	c := fake.NewClientBuilder().WithObjects(seedConfigMap(t)).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if forbidden && key.Name == testSeedConfigMap {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, key.Name, nil)
			}
			return cl.Get(ctx, key, obj, opts...)
		},
	}).Build()
	spy := &stateSpy{}
	e := seedEngine(c, spy, false, testSeedConfigMap)
	now := time.Now()
	e.restoreLearnedState(context.Background(), now)
	assert.Empty(t, spy.restored)
	forbidden = false
	e.restoreLearnedState(context.Background(), now.Add(learnedStateInterval/2))
	assert.Empty(t, spy.restored, "retried before the interval")
	e.restoreLearnedState(context.Background(), now.Add(learnedStateInterval))
	assert.Len(t, spy.restored, 1, "a Forbidden seed read was taken as no seed")

	spy = &stateSpy{}
	e = seedEngine(fake.NewClientBuilder().Build(), spy, false, testSeedConfigMap)
	e.restoreLearnedState(context.Background(), now)
	assert.True(t, e.learnedState.seedDone, "an absent seed is retried")
	assert.Empty(t, spy.restored)

	other := seedConfigMap(t)
	other.Data = map[string]string{"v0": `{"version":0}`}
	spy = &stateSpy{}
	seedEngine(fake.NewClientBuilder().WithObjects(other).Build(), spy, false, testSeedConfigMap).
		restoreLearnedState(context.Background(), now)
	assert.Empty(t, spy.restored, "another version's seed was read")
}

// A seed is read whole or not at all: one over the document bound is an
// error at its making, not trimmed.
func TestASeedOverTheBoundIsRefused(t *testing.T) {
	s := sampleState(4000)
	s.Config = map[string]string{"ns/v": string(make([]byte, learnedStateMaxBytes))}
	_, err := LearnedStateSeedConfigMap(testSeedConfigMap, "ns", "x", s, time.Now())
	assert.Error(t, err)
}
