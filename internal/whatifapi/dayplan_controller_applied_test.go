package whatifapi

import (
	"encoding/json"
	"testing"
	"time"
)

// A recommendation that dips for a cycle and comes back never reaches the
// fleet: the HPA scales down only to the highest value of its window, so the
// cycles carry, beside what the controller recommended, what would run. A
// rise is applied at once, and a fall only once the window has none above it.
func TestControllerCyclesCarryTheAppliedCount(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	decode := make([]int, 0, 26)
	decode = append(decode, 11, 12, 11, 12)
	for range 22 {
		decode = append(decode, 10)
	}
	cycles := make([]ReplayedCycle, 0, len(decode))
	for i, d := range decode {
		cycles = append(cycles, ReplayedCycle{Cycle: i + 1, At: t0.Add(time.Duration(i) * 15 * time.Second),
			Controller: SeriesController{PrefillProvided: 3, DecodeProvided: d, ProvidedRead: true}})
	}
	out := controllerCyclesOf(cycles, nil, t0, t0.Add(time.Hour))
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var got []struct {
		Recommended *FleetCounts `json:"recommended"`
		Applied     *FleetCounts `json:"applied"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	applied := make([]int, 0, len(got))
	for i, c := range got {
		if c.Applied == nil {
			t.Fatalf("cycle %d: no applied count", i+1)
		}
		applied = append(applied, c.Applied.Decode)
	}
	// 12 from the second cycle, held through the window after the last 12
	// (cycle 4, at 45 s): the cycles before 345 s; 10 from there.
	for i, a := range applied {
		want := 12
		switch {
		case i == 0:
			want = 11
		case i >= 23:
			want = 10
		}
		if a != want {
			t.Errorf("cycle %d (at %ds): applied decode %d, want %d (recommended %d)", i+1, i*15, a, want, decode[i])
		}
	}
	moves, reversals, last := 0, 0, 0
	for i := 1; i < len(applied); i++ {
		if d := applied[i] - applied[i-1]; d != 0 {
			moves++
			if last != 0 && (d > 0) != (last > 0) {
				reversals++
			}
			last = d
		}
	}
	if moves != 2 || reversals != 1 {
		t.Errorf("applied decode moves %d, reversals %d; want 2 and 1 (up once, down once)", moves, reversals)
	}
}
