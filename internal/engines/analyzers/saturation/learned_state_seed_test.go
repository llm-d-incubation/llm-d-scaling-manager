package saturation

import (
	"context"
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// A seed (LEARNED_STATE_SEED) is fitted state from another run, restored
// through the snapshot's path: installed only under the whole engine
// configuration it was fitted under, ignored under any other, never in place
// of the variant's own restored entries, and never exported as this
// controller's memory.
var _ = Describe("learned-state seed", func() {
	params := func(maxNumSeqs int64) *capacity.EngineParams {
		return &capacity.EngineParams{Engine: "vllm", MaxNumSeqs: maxNumSeqs, Image: "vllm:v1"}
	}
	states := []domain.VariantReplicaState{
		{VariantName: "variant-a", AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
	}
	newProcess := func(p *capacity.EngineParams) *SaturationAnalyzer {
		store := capacity.NewStore()
		store.Update("test-ns", "test-model", "variant-a", capacity.Record{EngineParams: p}, time.Now())
		return NewSaturationAnalyzer(store)
	}
	capacityOf := func(a *SaturationAnalyzer) float64 {
		result, err := a.Analyze(context.Background(), makeAnalyzerInput(
			[]domain.ReplicaMetrics{makeReplicaMetrics("pod-a", "variant-a", 1000, 16000, 0, 100, 50)}, states))
		Expect(err).NotTo(HaveOccurred())
		Expect(result.VariantCapacities).To(HaveLen(1))
		return result.VariantCapacities[0].PerReplicaCapacity
	}
	// fit saturates variant-a at k2 tokens (k1 is 12800) under p and returns
	// what it learned as a seed, through JSON as the ConfigMap holds it.
	fit := func(p *capacity.EngineParams, k2 int64) LearnedState {
		a := newProcess(p)
		for range 2 {
			_, err := a.Analyze(context.Background(), makeAnalyzerInput(
				[]domain.ReplicaMetrics{makeReplicaMetrics("pod-a", "variant-a", k2, 16000, 6, 100, 50)}, states))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(capacityOf(a)).To(Equal(float64(k2)), "precondition: k2 learned")
		s := a.ExportLearnedState()
		Expect(s.K2).NotTo(BeEmpty(), "precondition: a k2 window exported")
		s.Seed = true
		raw, err := json.Marshal(s)
		Expect(err).NotTo(HaveOccurred())
		var back LearnedState
		Expect(json.Unmarshal(raw, &back)).To(Succeed())
		Expect(back.Seed).To(BeTrue(), "the mark travels")
		return back
	}
	const k1 = 12800

	It("restores a seed under the configuration it was fitted under, and online learning goes on from it", func() {
		a := newProcess(params(256))
		rep := a.RestoreLearnedState(fit(params(256), 4000))
		Expect(rep.PendingVariants).To(Equal(1))
		r, done := a.installRestored("test-ns", "test-model", "variant-a")
		Expect(done).To(BeTrue())
		Expect(r.Outcome).To(Equal(RestoredWhole))
		Expect(r.Seed).To(BeTrue())
		Expect(capacityOf(a)).To(Equal(float64(4000)), "the seed's k2 does not price the variant")

		// Online learning continues on top: a lower saturation reading is
		// folded into the seeded window like any of the variant's own.
		for range 3 {
			_, err := a.Analyze(context.Background(), makeAnalyzerInput(
				[]domain.ReplicaMetrics{makeReplicaMetrics("pod-a", "variant-a", 2000, 16000, 6, 100, 50)}, states))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(capacityOf(a)).To(BeNumerically("<", 4000), "the seeded window stopped learning")
	})

	DescribeTable("ignores a seed whose key is not the running configuration",
		func(running *capacity.EngineParams) {
			a := newProcess(running)
			a.RestoreLearnedState(fit(params(256), 4000))
			r, done := a.installRestored("test-ns", "test-model", "variant-a")
			Expect(done).To(BeTrue(), "the variant's entries were left pending")
			Expect(r.Outcome).To(Equal(RestoredSeedIgnored))
			Expect(r.Seed).To(BeTrue())
			Expect(r.Entries).To(BeNumerically(">", 0), "the log line says how much was ignored")

			a.mu.Lock()
			Expect(a.computeCapacityHistory).To(BeEmpty(), "a seed k2 window was installed")
			Expect(a.saturatedThroughput).To(BeEmpty(), "a seed throughput window was installed")
			Expect(a.lowerBounds).To(BeEmpty(), "a seed k2 was installed as a lower-only figure")
			Expect(a.startSeconds).To(BeEmpty(), "a seed start estimate was installed")
			a.mu.Unlock()
			Expect(capacityOf(a)).To(Equal(float64(k1)), "the variant is priced as if there were no seed")
		},
		Entry("other arguments", params(64)),
		Entry("the same arguments on another image", &capacity.EngineParams{Engine: "vllm", MaxNumSeqs: 256, Image: "vllm:v2"}),
	)

	It("counts an ignored seed on the variant's first cycle", func() {
		a := newProcess(params(64))
		a.RestoreLearnedState(fit(params(256), 4000))
		Expect(capacityOf(a)).To(Equal(float64(k1)))
		Expect(a.takeRestoreOutcomes()).To(Equal(map[string]int{string(RestoredSeedIgnored): 1}))
	})

	DescribeTable("ignores a seed whose key is not the running configuration, as the analysis meets it",
		func(running *capacity.EngineParams) {
			a := newProcess(running)
			a.RestoreLearnedState(fit(params(256), 4000))
			Expect(capacityOf(a)).To(Equal(float64(k1)))
			Expect(a.ExportLearnedState().K2).To(BeEmpty(), "an ignored seed's window was kept")
		},
		Entry("other arguments", params(64)),
		Entry("the same arguments on another image", &capacity.EngineParams{Engine: "vllm", MaxNumSeqs: 256, Image: "vllm:v2"}),
	)

	It("ignores a seed for a configuration not read completely, even with an equal fingerprint", func() {
		unread := params(256)
		unread.Unresolved = []string{"--max-num-seqs"}
		Expect(unread.Complete()).To(BeFalse(), "precondition")
		seed := fit(params(256), 4000)
		for v := range seed.Config {
			seed.Config[v] = unread.Fingerprint()
		}
		a := newProcess(unread)
		a.RestoreLearnedState(seed)
		r, done := a.installRestored("test-ns", "test-model", "variant-a")
		Expect(done).To(BeTrue())
		Expect(r.Outcome).To(Equal(RestoredSeedIgnored))
		Expect(capacityOf(a)).To(Equal(float64(k1)))
	})

	It("leaves a variant's own restored entries in place of the seed's", func() {
		own := fit(params(256), 4000)
		own.Seed = false
		a := newProcess(params(256))
		a.RestoreLearnedState(own)
		rep := a.RestoreLearnedState(fit(params(256), 6000))
		Expect(rep.SeedSkipped).To(Equal(1))
		r, done := a.installRestored("test-ns", "test-model", "variant-a")
		Expect(done).To(BeTrue())
		Expect(r.Seed).To(BeFalse(), "the seed replaced the variant's own entries")
		Expect(capacityOf(a)).To(Equal(float64(4000)))
	})

	It("reads only a seed's fitted figures, and never exports it as this controller's memory", func() {
		seed := fit(params(256), 4000)
		var k2Key string
		for k := range seed.K2 {
			k2Key = k
		}
		now := time.Now()
		seed.LowerBounds = map[string]LowerBoundSnapshot{k2Key: {Prior: 100, PriorSince: now, PriorUsed: now, Seen: now}}
		seed.PriorK2 = map[string]PriorK2Snapshot{k2Key + "x": {K2: 100, InstalledAt: now}}
		seed.K2Stash = map[string]capacity.RollingAverageSnapshot{k2Key + "#other": seed.K2[k2Key]}
		seed.Forgotten = map[string]ForgetMarkSnapshot{"test-ns/variant-a": {Token: "t", Seen: now}}

		a := newProcess(params(256))
		rep := a.RestoreLearnedState(seed)
		Expect(rep.BorrowClocks).To(BeZero(), "a seed's lower bound was installed")
		Expect(rep.Stashed).To(BeZero(), "a seed's put-aside window was installed")
		Expect(rep.Forgotten).To(BeZero(), "a seed's forget mark was read")
		a.mu.Lock()
		Expect(a.lowerBounds).To(BeEmpty())
		Expect(a.k2Stash).To(BeEmpty())
		Expect(a.forgotten).To(BeEmpty())
		a.mu.Unlock()

		// Before the variant's first cycle its seed entries are pending, and
		// an export leaves them out: the next restart reads the seed again,
		// as a seed.
		s := a.ExportLearnedState()
		Expect(s.K2).To(BeEmpty(), "pending seed entries were exported as the controller's own")
		Expect(s.Seed).To(BeFalse(), "an export is marked a seed")

		// Once installed they are the controller's own learned state.
		Expect(capacityOf(a)).To(Equal(float64(4000)))
		Expect(a.ExportLearnedState().K2).NotTo(BeEmpty(), "an installed seed figure is not kept")
	})

	It("changes nothing without a seed: a seed that matches no variant leaves the analyzer as a fresh one", func() {
		fresh := newProcess(params(64))
		seeded := newProcess(params(64))
		seeded.RestoreLearnedState(fit(params(256), 4000))
		Expect(capacityOf(seeded)).To(Equal(capacityOf(fresh)))
		got, want := seeded.ExportLearnedState(), fresh.ExportLearnedState()
		Expect(got.K2).To(Equal(want.K2))
		Expect(got.Throughput).To(Equal(want.Throughput))
		Expect(got.LowerBounds).To(Equal(want.LowerBounds))
		Expect(got.StartSeconds).To(Equal(want.StartSeconds))
	})
})
