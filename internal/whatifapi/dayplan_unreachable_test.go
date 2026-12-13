package whatifapi

import (
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The day plan's summary lists the buckets no count reaches at the TPOT
// target apart from those beyond the bound (9q review MAJ-2): the peak
// holds the sized buckets only, and at 10.69 ms it still read "Needed to
// hold every bucket" while one bucket was unmet under the floor. A TPOT
// percentile the histogram cannot resolve there is listed apart again.
func TestDaySummaryListsTheBucketsUnderTheTPOTFloor(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 16, 20, 0, 0, time.UTC)
	b := func(i int) DayBucket { return DayBucket{Start: t0.Add(time.Duration(i) * 5 * time.Minute)} }
	floor := b(1)
	floor.Status, floor.UnmetRole = BucketUnmet, roleDecode
	floor.Unmet = &Refusal{Reason: string(whatif.TargetBelowFloor), Detail: whatif.TPOTFloorUnreachable}
	pct := b(2)
	pct.Status, pct.UnmetRole = BucketUnmet, roleDecode
	pct.Unmet = &Refusal{Reason: string(whatif.TargetBelowFloor), Detail: whatif.TPOTPercentileUnresolved,
		Flags: []string{string(whatif.TPOTPercentileUnresolvedFlag)}}
	bound := b(3)
	bound.Status, bound.UnmetRole = BucketUnmet, roleDecode
	bound.Unmet = &Refusal{Reason: ReasonReplicaBound}

	s := summaryOf([]DayBucket{floor, pct, bound}, nil, 5*time.Minute, 30*time.Second, FleetCounts{})
	if len(s.Unreachable) != 1 || !s.Unreachable[0].Equal(floor.Start) {
		t.Errorf("unreachable %v, want the one bucket under the floor, %v", s.Unreachable, floor.Start)
	}
	if len(s.Unresolved) != 1 || !s.Unresolved[0].Equal(pct.Start) {
		t.Errorf("unresolved %v, want the one percentile bucket, %v", s.Unresolved, pct.Start)
	}
	if s.Counts.Unmet != 3 {
		t.Errorf("unmet %d, want 3 (the floor, the percentile and the bound)", s.Counts.Unmet)
	}
}

// A decode target within the line's own error over the floor
// (TargetNearFloor) is unmet, not answered at the bound (9q review m2):
// tpotFloorRefusal let it through, and the bucket read the bound as its
// need. It is listed as unresolved: no count is shown to meet it.
func TestATPOTTargetNearTheFloorIsUnmet(t *testing.T) {
	near := Refusal{Reason: string(whatif.TargetNearFloor), Detail: "near"}
	for _, res := range []*SizeResponse{
		{Unmet: &SizeUnmet{Refused: near, Role: roleDecode}},
		{Answer: &SizeAnswer{Short: &SizeUnmet{Refused: near, Role: roleDecode}}},
	} {
		if r := tpotFloorRefusal(res); r == nil || r.Reason != string(whatif.TargetNearFloor) {
			t.Errorf("a decode TargetNearFloor: %+v, want it refused", r)
		}
	}
	b := DayBucket{Status: BucketUnmet, UnmetRole: roleDecode, Unmet: &near}
	if floorUnmet(&b) != floorUnresolved {
		t.Errorf("a bucket near the floor: %d, want unresolved", floorUnmet(&b))
	}
}
