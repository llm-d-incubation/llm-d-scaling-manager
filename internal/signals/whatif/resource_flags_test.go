package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

const gib = float64(1 << 30)

// A stated tier over the limit less the cliff margin is flagged; under it,
// none. A tier over the /dev/shm emptyDir's sizeLimit, or with no memory
// emptyDir mounted, is flagged; a pod spec not read (the planner) is never
// flagged on /dev/shm, and says so.
func TestKVTierMemory_Flags(t *testing.T) {
	over := KVTierMemory{TierBytes: 96 * gib, ShmKnown: true, ShmMemory: true, ShmLimit: 112 * gib}
	assert.Equal(t, []Flag{KVTierOverMemoryLimit}, over.Flags(100*gib, true), "96 GiB over 95 GiB")
	assert.Empty(t, over.Flags(120*gib, true), "96 GiB under 114 GiB, under the 112 GiB emptyDir")
	assert.Empty(t, over.Flags(0, false), "no limit read: no limit check")

	small := KVTierMemory{TierBytes: 96 * gib, ShmKnown: true, ShmMemory: true, ShmLimit: 16 * gib}
	assert.Equal(t, []Flag{KVTierOverShm}, small.Flags(200*gib, true))
	none := KVTierMemory{TierBytes: 1 * gib, ShmKnown: true}
	assert.Equal(t, []Flag{KVTierOverShm}, none.Flags(200*gib, true), "no memory emptyDir at /dev/shm")
	unbounded := KVTierMemory{TierBytes: 96 * gib, ShmKnown: true, ShmMemory: true}
	assert.Empty(t, unbounded.Flags(200*gib, true), "a memory emptyDir with no sizeLimit: bounded by the limit")
	unseen := KVTierMemory{TierBytes: 96 * gib}
	assert.Empty(t, unseen.Flags(200*gib, true))
	assert.Contains(t, unseen.Basis(), "/dev/shm not seen")
	assert.Contains(t, small.Basis(), "/dev/shm emptyDir of")
	assert.Contains(t, none.Basis(), "no memory emptyDir at /dev/shm")
}

// The negative control: no tier stated, no flag and no basis, whatever the
// limit and the mount.
func TestKVTierMemory_NoTierNoFlag(t *testing.T) {
	for _, tm := range []KVTierMemory{{}, {ShmKnown: true}, {ShmKnown: true, ShmMemory: true, ShmLimit: 1}} {
		assert.Empty(t, tm.Flags(1, true))
		assert.Empty(t, tm.Basis())
	}
	assert.Equal(t, KVTierMemory{}, KVTierMemoryOf(domain.ReplicaMetrics{KVTierBytes: math.NaN()}))
	assert.Equal(t, KVTierMemory{TierBytes: 2, ShmKnown: true, ShmMemory: true, ShmLimit: 3},
		KVTierMemoryOf(domain.ReplicaMetrics{KVTierBytes: 2, DevShmKnown: true, DevShmMemory: true, DevShmSizeLimit: 3}))
}

// The floor lifts the use where none was read, or where the fit reads
// lower, and leaves the knee where the fit and the onset put it; the
// model's flags are on every row.
func TestResourceModel_UseFloorMovesNoKnee(t *testing.T) {
	fit := UseFit{Base: 10 * gib, PerRate: 1 * gib, Points: 10, OK: true}
	onset := MemoryOnset(200*gib, true)
	base := ResourceModel{Component: ComponentEngine, Resource: BoundMemory, Unit: "bytes",
		Full: Limit{By: BoundMemory, Value: 200 * gib, Source: LimitStated}, Onset: onset, Fit: fit,
		Now: 20 * gib, NowRate: 10}
	floored := base
	floored.UseFloor, floored.Flags = 50*gib, []Flag{KVTierOverShm}
	for _, rate := range []float64{10, 20, 100} {
		r0, r1 := base.RowAt(rate), floored.RowAt(rate)
		assert.Equal(t, r0.Knee, r1.Knee, "rate %g: the knee does not move", rate)
		assert.GreaterOrEqual(t, r1.Use, 50*gib)
		assert.Equal(t, max(r0.Use, 50*gib), r1.Use)
		assert.Contains(t, r1.Flags, KVTierOverShm)
		assert.NotContains(t, r0.Flags, KVTierOverShm)
	}
	noUse := floored
	noUse.Fit, noUse.Now = UseFit{}, math.NaN()
	assert.Equal(t, 50*gib, noUse.RowAt(1).Use, "no working set read: the tier's bytes")
	base.Now, base.Fit = math.NaN(), UseFit{}
	assert.True(t, math.IsNaN(base.RowAt(1).Use), "no floor, no use: none invented")
}

// A row whose onset OnsetOf reads carries OnsetUnvalidated wherever the
// onset is seen, measured or a lower bound; a stated memory onset, a
// flow-control row and a row with no onset carry none.
func TestNewResourceRow_OnsetUnvalidated(t *testing.T) {
	fit := UseFit{Base: 0, PerRate: 1, Points: 10, OK: true}
	for _, by := range []Bound{BoundCPU, BoundKVTransfer, BoundKVTier} {
		for _, src := range []LimitSource{LimitMeasured, LimitLowerBound} {
			r := NewResourceRow(ComponentEngine, by, "u", 1, NotSeen(by), Limit{By: by, Value: 5, Source: src}, fit, "")
			assert.Contains(t, r.Flags, OnsetUnvalidated, "%s %s", by, src)
		}
		r := NewResourceRow(ComponentEngine, by, "u", 1, NotSeen(by), NotSeen(by), fit, "")
		assert.NotContains(t, r.Flags, OnsetUnvalidated, "%s: no onset", by)
	}
	mem := NewResourceRow(ComponentEngine, BoundMemory, "bytes", 1, NotSeen(BoundMemory), MemoryOnset(100, true), fit, "")
	assert.NotContains(t, mem.Flags, OnsetUnvalidated, "a stated onset")
	fc := NewResourceRow(ComponentEPP, BoundFlowControl, "saturation", 0.1,
		Limit{By: BoundFlowControl, Value: 1, Source: LimitStated}, NotSeen(BoundFlowControl), fit, "")
	assert.Empty(t, fc.Flags)
}

// The KV transfer's row and model carry OnsetUnvalidated where its limit is
// seen; a transfer with no point reads none.
func TestKVTransfer_OnsetUnvalidated(t *testing.T) {
	var pts []TransferPoint
	for i := 1; i <= 30; i++ {
		b := float64(i) * 1e8
		pts = append(pts, TransferPoint{Rate: float64(i), BytesPerSecond: b, TokensPerSecond: float64(i) * 1000,
			SecondsPerSecond: b * 1e-10})
	}
	tr := KVTransferOf(KVTransferInputs{Points: pts})
	require.True(t, tr.Limit.seen(), "%+v", tr.Limit)
	assert.Contains(t, tr.RowAt(10, 1, math.NaN()).Flags, OnsetUnvalidated)
	assert.Contains(t, tr.Model().RowAt(10).Flags, OnsetUnvalidated)

	empty := KVTransferOf(KVTransferInputs{})
	require.False(t, empty.Limit.seen())
	assert.NotContains(t, empty.RowAt(10, 1, math.NaN()).Flags, OnsetUnvalidated)
}

// A heavy tail at rho 0.7 or more is flagged LPSHeavyTail; the same tail
// at a lighter load, or a light tail at the same load, is not, and the
// figure is priced as without the flag.
func TestRankMixture_LPSHeavyTail(t *testing.T) {
	// P(X > x) = (x/1000)^-2 above 1000: a service index of 2.
	h := map[float64]float64{math.Inf(1): 1}
	for _, x := range []float64{1000, 2000, 4000, 8000, 16000} {
		h[x] = 1 - math.Pow(x/1000, -2)
	}
	m := RankMixture{S0: 0, V: 10000, Shares: []float64{1}, Slots: 4}
	d, u := m.Draws(0.5, h, h, 2000)
	require.Nil(t, u)
	es := d.Checks.Rho[0] / 0.5
	assert.NotContains(t, d.Checks.Flags(0), LPSHeavyTail, "rho %.2f, index %g", d.Checks.Rho[0], d.Checks.TailIndex)

	d, u = m.Draws(0.8/es, h, h, 2000)
	require.Nil(t, u)
	require.InDelta(t, 1, d.Checks.TailIndex, 1e-9)
	require.GreaterOrEqual(t, d.Checks.Rho[0], LPSHeavyTailRho)
	assert.Contains(t, d.Checks.Flags(0), LPSHeavyTail)
	assert.NotContains(t, d.Checks.Flags(0), LimitedPSHeavyTraffic, "under 0.9: the old flag stays off")

	light := RankMixture{S0: 0, V: 1000, Shares: []float64{1}, Slots: 4}
	dl, u := light.Draws(0.8, pointHist(1000), pointHist(1000), 1000)
	require.Nil(t, u)
	require.Zero(t, dl.Checks.TailIndex, "a point law reads no tail")
	assert.NotContains(t, dl.Checks.Flags(0), LPSHeavyTail)

	// The rule on the checks alone, at the edges.
	heavy := RankMixtureChecks{Rho: []float64{0.7}, TailIndex: 1.9, ServiceTailIndex: 2.5}
	assert.Contains(t, heavy.Flags(0), LPSHeavyTail)
	assert.NotContains(t, RankMixtureChecks{Rho: []float64{0.69}, TailIndex: 1.9}.Flags(0), LPSHeavyTail)
	assert.NotContains(t, RankMixtureChecks{Rho: []float64{0.95}, TailIndex: 2, ServiceTailIndex: 2}.Flags(0), LPSHeavyTail)
	assert.Contains(t, RankMixtureChecks{Rho: []float64{0.8}, ServiceTailIndex: 0.9}.Flags(0), LPSHeavyTail, "outside the theorem")
	assert.NotContains(t, RankMixtureChecks{}.Flags(0), LPSHeavyTail)
}
