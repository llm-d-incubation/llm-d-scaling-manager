package whatif

import (
	"slices"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// roleFleetAt is the worked fleet, flow control on, priced at n: the
// prefill pods balanced (f 1), the decode pods n.Decode. On it the decode
// onset rises with the decode pods and the prefill part falls with the
// prefill pods: at 35 r/s two decode pods are above the decode onset at any
// prefill count, and three or four price under a quarter second from two or
// three prefill pods.
func roleFleetAt(n RoleCounts) TTFTFleet {
	fl := formFleet(nil)
	p := fl.Prefill
	p.Replicas, p.Imbalance = n.Prefill, 1
	fl.Prefill = p
	d := *fl.Decode
	d.Replicas = n.Decode
	fl.Decode = &d
	return fl
}

// roleQuestion is the question at 35 r/s, p90 under target, from (4, 2),
// one GPU a pod of either role.
func roleQuestion(target float64) RoleSizingQuestion {
	return RoleSizingQuestion{
		FleetAt: roleFleetAt, Rate: 35, Target: TTFTTarget{Seconds: target, Percentile: 0.9},
		Current: RoleCounts{Prefill: 4, Decode: 2}, Floor: RoleCounts{Prefill: 1, Decode: 1},
		Max: RoleCounts{Prefill: 8, Decode: 8}, Costs: RoleCosts{Prefill: 1, Decode: 1},
	}
}

func meetsAt(t *testing.T, q RoleSizingQuestion, n RoleCounts) bool {
	t.Helper()
	met, known := TTFTMeets(TTFTAt(q.FleetAt(n), q.Rate, q.Target.Percentile), q.Target)
	return known && met
}

// The decode side binds: no prefill count meets at the running two decode
// pods, so the ask grows decode, and prefill's slack pays for it where it
// holds at every corner of the band. The pair meets, costs no more than any
// other pair that meets with each shrink beyond its band, and the rebalance
// names both roles and why.
func TestSizeRoles_DecodeBindsAndPrefillPaysWhereBeyondItsBand(t *testing.T) {
	q := roleQuestion(0.4)
	for p := 1; p <= q.Max.Prefill; p++ {
		if meetsAt(t, q, RoleCounts{Prefill: p, Decode: q.Current.Decode}) {
			t.Fatalf("fixture: %d prefill pods meet at the running decode count; decode does not bind", p)
		}
	}
	got, ok := SizeRoles(q)
	if !ok {
		t.Fatal("no pair meets")
	}
	t.Logf("ask %+v cost %g (running %g), binding %q, rebalance %+v, held %v", got.Ask, got.Cost, got.CurrentCost, got.Binding, got.Rebalance, got.HeldByBand)
	if got.Binding != domain.RoleDecode || got.Ask.Decode <= q.Current.Decode {
		t.Errorf("binding %q ask %+v: want decode grown", got.Binding, got.Ask)
	}
	if got.Ask.Prefill >= q.Current.Prefill {
		t.Errorf("ask %+v: want prefill shrunk below %d, its slack beyond its band", got.Ask, q.Current.Prefill)
	}
	if r := got.Rebalance; r == nil || r.Grow != domain.RoleDecode || r.Shrink != domain.RolePrefill ||
		!strings.Contains(r.Reason, "decode binds") || !strings.Contains(r.Reason, "beyond its band") {
		t.Errorf("rebalance %+v: want decode grown, prefill shrunk, with the reason", r)
	}
	if !meetsAt(t, q, got.Ask) || !bandMeets(q.FleetAt(got.Ask), func(fl TTFTFleet) bool {
		met, known := TTFTMeets(TTFTAt(fl, q.Rate, q.Target.Percentile), q.Target)
		return known && met
	}) {
		t.Errorf("ask %+v does not meet at every band corner", got.Ask)
	}
	for p := 1; p <= q.Max.Prefill; p++ {
		for d := 1; d <= q.Max.Decode; d++ {
			n := RoleCounts{Prefill: p, Decode: d}
			if q.Costs.cost(n) < got.Cost && meetsAt(t, q, n) && p >= q.Current.Prefill && d >= q.Current.Decode {
				t.Errorf("pair %+v meets with no shrink and costs %g, under the ask's %g", n, q.Costs.cost(n), got.Cost)
			}
		}
	}
}

// A shrink inside the band is not taken: at a target the point figure meets
// at fewer prefill pods than a corner of its band does, the ask keeps the
// pods the corners need, and says the band held prefill.
func TestSizeRoles_ASlackInsideItsBandIsKept(t *testing.T) {
	// The tightest target at which a cheaper pair meets only on the point
	// figure: found by search, so the fixture names no figure of its own.
	var q RoleSizingQuestion
	var got RoleSizing
	found := false
	for _, target := range []float64{0.15, 0.16, 0.17, 0.18, 0.19, 0.2, 0.21, 0.22, 0.23, 0.24, 0.25, 0.3} {
		q = roleQuestion(target)
		var ok bool
		if got, ok = SizeRoles(q); ok && slices.Contains(got.HeldByBand, domain.RolePrefill) {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("fixture: no target where the band holds prefill")
	}
	t.Logf("target %g: ask %+v, held %v", q.Target.Seconds, got.Ask, got.HeldByBand)
	cheaper := RoleCounts{Prefill: got.Ask.Prefill - 1, Decode: got.Ask.Decode}
	if !meetsAt(t, q, cheaper) {
		t.Errorf("held %v: the pair one prefill pod under the ask, %+v, does not meet on the point figure", got.HeldByBand, cheaper)
	}
}

// The split follows the GPUs: where a decode pod holds four times a prefill
// pod's GPUs the ask leans on prefill, and where a prefill pod costs four
// times, on decode, each pair still meeting.
func TestSizeRoles_TheSplitFollowsTheGPUCost(t *testing.T) {
	q := roleQuestion(0.25)
	q.Current = RoleCounts{Prefill: 2, Decode: 3}
	q.Costs = RoleCosts{Prefill: 1, Decode: 4}
	dear, ok := SizeRoles(q)
	if !ok {
		t.Fatal("dear decode: no pair meets")
	}
	q.Costs = RoleCosts{Prefill: 4, Decode: 1}
	cheap, ok := SizeRoles(q)
	if !ok {
		t.Fatal("dear prefill: no pair meets")
	}
	t.Logf("decode dear: %+v; prefill dear: %+v", dear.Ask, cheap.Ask)
	if dear.Ask.Decode >= cheap.Ask.Decode || dear.Ask.Prefill <= cheap.Ask.Prefill {
		t.Errorf("decode dear asks %+v, prefill dear %+v: want fewer decode and more prefill where decode costs more", dear.Ask, cheap.Ask)
	}
}

// The decode floor is decode's own need: no TTFT answer cuts it. No pair
// meeting is no answer, and a question with no cost or no rate is refused.
func TestSizeRoles_FloorAndRefusals(t *testing.T) {
	q := roleQuestion(0.25)
	q.Floor.Decode = 6
	got, ok := SizeRoles(q)
	if !ok || got.Ask.Decode < 6 {
		t.Errorf("floor 6: ask %+v ok %v, want at least 6 decode pods", got.Ask, ok)
	}
	q = roleQuestion(0.001)
	if got, ok := SizeRoles(q); ok {
		t.Errorf("target 1 ms: ask %+v, want no pair", got.Ask)
	}
	for name, mut := range map[string]func(*RoleSizingQuestion){
		"no rate":     func(q *RoleSizingQuestion) { q.Rate = 0 },
		"no cost":     func(q *RoleSizingQuestion) { q.Costs.Decode = 0 },
		"no fleet":    func(q *RoleSizingQuestion) { q.FleetAt = nil },
		"max < floor": func(q *RoleSizingQuestion) { q.Max.Decode = 0 },
	} {
		q := roleQuestion(0.25)
		mut(&q)
		if _, ok := SizeRoles(q); ok {
			t.Errorf("%s: answered", name)
		}
	}
}

// A running pair that meets with no slack beyond its band is asked for as
// it runs: nothing grows, so nothing binds and nothing rebalances.
func TestSizeRoles_AMetPairWithNoSlackStands(t *testing.T) {
	q := roleQuestion(0.25)
	got, ok := SizeRoles(q)
	if !ok {
		t.Fatal("no pair meets")
	}
	q.Current = got.Ask
	again, ok := SizeRoles(q)
	if !ok || again.Ask != got.Ask || again.Binding != "" || again.Rebalance != nil {
		t.Errorf("from the ask %+v: asked %+v, binding %q, rebalance %+v; want it to stand", got.Ask, again.Ask, again.Binding, again.Rebalance)
	}
}
