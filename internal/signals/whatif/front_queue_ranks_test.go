package whatif

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// asGroups makes each row one LWS group of ranks engines, each engine the
// row as it was: the group's request rate, load-path seconds and histograms
// are the ranks' sums, its means the ranks'.
func asGroups(rows []domain.ReplicaMetrics, ranks int) []domain.ReplicaMetrics {
	k := float64(ranks)
	out := make([]domain.ReplicaMetrics, 0, len(rows))
	for _, rm := range rows {
		g := rm
		g.EngineRanks = ranks
		g.RequestRate *= k
		g.PrefillComputedTokenRate *= k
		g.KVTransferRates = nil
		for _, x := range rm.KVTransferRates {
			x.ByteRate *= k
			x.SecondsRate *= k
			g.KVTransferRates = append(g.KVTransferRates, x)
		}
		g.PromptTokensBuckets = nil
		for _, b := range rm.PromptTokensBuckets {
			b.Rate *= k
			g.PromptTokensBuckets = append(g.PromptTokensBuckets, b)
		}
		g.QueueTimeBuckets = nil
		for _, b := range rm.QueueTimeBuckets {
			b.Rate *= k
			g.QueueTimeBuckets = append(g.QueueTimeBuckets, b)
		}
		out = append(out, g)
	}
	return out
}

// A row of an LWS group sums its ranks' requests and load-path seconds; the
// law reads a rank's load, so four ranks a row give the laws, the mixture
// and the hot share that one rank a row gives, in both forms.
func TestFrontQueueWindow_ReadsARanksLoad(t *testing.T) {
	for _, load := range []bool{true, false} {
		queue := func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) }
		if !load {
			queue = func(_, l float64) float64 { return 0.1 + 0.05*l + 0.2*l*l }
		}
		one, four := &FrontQueueWindow{}, &FrontQueueWindow{}
		for c := range 40 {
			rows := frontQueueRows(c, load, queue)
			one.Note(rows)
			four.Note(asGroups(rows, 4))
		}
		a, okA := one.Law(0)
		b, okB := four.Law(0)
		if !okA || !okB {
			t.Fatalf("load %v: laws %v %v", load, okA, okB)
		}
		if a.Form != b.Form {
			t.Fatalf("load %v: forms %s and %s", load, a.Form, b.Form)
		}
		nearRel(t, "ranks", b.Ranks, 4, 1e-12)
		nearRel(t, "one rank's ranks", a.Ranks, 1, 1e-12)
		// The +1 keeps a zero coefficient (Q2 of form A) comparable.
		nearRel(t, "q0", b.Q0+1, a.Q0+1, 1e-6)
		nearRel(t, "q1", b.Q1+1, a.Q1+1, 1e-6)
		nearRel(t, "q2", b.Q2+1, a.Q2+1, 1e-6)
		nearRel(t, "load a request", b.LoadPerRequest+1, a.LoadPerRequest+1, 1e-9)
		nearRel(t, "hot share", b.HotShare+1, a.HotShare+1, 1e-12)
		for i := range a.Edges {
			nearRel(t, "edge", b.Edges[i]+1, a.Edges[i]+1, 1e-9)
		}
		if a.NLoads != b.NLoads {
			t.Fatalf("load %v: %d and %d points", load, a.NLoads, b.NLoads)
		}
		for i := range a.NLoads {
			nearRel(t, "point load", b.Loads[i].Load, a.Loads[i].Load, 1e-9)
		}
	}
}

// The queue law is read at a rank's load: a pod of four ranks at the priced
// rate reads the law at a quarter of the pod's load path, so a law whose
// load per request is four times as large prices the TTFT the one-rank law
// does, and the same law read at four ranks prices less.
func TestQueueTail_ReadsTheLawAtARanksLoad(t *testing.T) {
	fq, ok := lawWindow().Law(0)
	if !ok {
		t.Fatal("no law")
	}
	const pods, f = 4, 1.3
	fl := queueTailFleet(pods, f)
	fl.Prefill.FrontQueue = fq
	p := fl.Prefill
	rate := 0.7 / (podShares(f, pods)[0] * p.PromptTokens / p.VP)
	fq.LoadPerRequest = 0.4 / (rate / pods)
	price := func(q FrontQueue) (float64, float64) {
		fl.Prefill.FrontQueue = q
		return mustTTFT(t, TTFTAt(fl, rate, 0)).Seconds, mustTTFT(t, TTFTAt(fl, rate, 0.9)).Seconds
	}
	m1, p1 := price(fq)
	four := fq
	four.Ranks, four.LoadPerRequest = 4, 4*fq.LoadPerRequest
	m4, p4 := price(four)
	nearRel(t, "mean", m4, m1, 1e-12)
	nearRel(t, "p90", p4, p1, 1e-12)
	quarter := fq
	quarter.Ranks = 4
	mq, _ := price(quarter)
	if !(mq < m1) {
		t.Errorf("four ranks at one rank's load per request: mean %g, not under %g", mq, m1)
	}

	// The occupancy form: read at four ranks, x is a quarter, so a law in a
	// quarter's units (q1 x4, q2 x16, the quarters' edges /4) prices the
	// one-rank TTFT.
	occ := &FrontQueueWindow{}
	for c := range 40 {
		occ.Note(frontQueueRows(c, false, func(_, l float64) float64 { return 0.1 + 0.05*l + 0.2*l*l }))
	}
	fb, ok := occ.Law(0)
	if !ok || fb.Form != QueueLawOccupancy {
		t.Fatalf("no occupancy law: %v %s", ok, fb.Form)
	}
	m1, p1 = price(fb)
	fb4 := fb
	fb4.Ranks, fb4.Q1, fb4.Q2 = 4, 4*fb.Q1, 16*fb.Q2
	for i := range fb4.Edges {
		fb4.Edges[i] = fb.Edges[i] / 4
	}
	m4, p4 = price(fb4)
	nearRel(t, "occupancy mean", m4, m1, 1e-12)
	nearRel(t, "occupancy p90", p4, p1, 1e-12)
}
