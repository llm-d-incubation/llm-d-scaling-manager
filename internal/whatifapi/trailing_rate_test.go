package whatifapi

import (
	"testing"
	"time"
)

// The trailing window holds the last DefaultDayPlanStep of rates and reads
// them as a bucket of the same cycles is sized: its figure is
// P95ModulationRate of what it holds, not the latest rate.
func TestTrailingRate_ReadsTheBucketStatistic(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var w TrailingRate
	all := make([]SeriesSample, 0, 40)
	var got float64
	for i := range 40 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		rate := 10 + float64(i%7)
		all = append(all, SeriesSample{At: at, Rate: rate, RateKnown: true})
		got = w.Note(at, rate, true)
	}
	if w.Len() != 20 {
		t.Fatalf("holds %d rates, want five minutes of 15 s cycles, 20", w.Len())
	}
	if want := P95ModulationRate(all[20:]); got != want {
		t.Errorf("figure %g, want the bucket statistic of the last 20 cycles, %g", got, want)
	}
	if last := all[len(all)-1].Rate; got == last {
		t.Errorf("negative control: the figure is the cycle's own rate %g", last)
	}
	if o, ok := w.Oldest(); !ok || !o.At.Equal(all[20].At) {
		t.Errorf("oldest %v (ok %v), want %v: five minutes back is out", o.At, ok, all[20].At)
	}
	var empty TrailingRate
	if _, ok := empty.Oldest(); ok {
		t.Error("an empty window has an oldest rate")
	}
}
