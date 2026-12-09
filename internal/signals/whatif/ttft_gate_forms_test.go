package whatif

import (
	"encoding/json"
	"slices"
	"testing"
)

// resultJSON is r as a freeze would write it, for byte comparison.
func resultJSON(t *testing.T, r Result) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal %#v: %v", r, err)
	}
	return string(b)
}

// formFleet is the worked fleet on two decode pods, flow control on, its
// decode stage's gate g (nil today's), the closed share charged.
func formFleet(g *DecodeGate) TTFTFleet {
	fl := workedOn(true)
	d := *fl.Decode
	d.Replicas = 2
	fl.Decode = &d
	fl.FlowControl.Decode = g
	return fl
}

func formOnsets(t *testing.T, g *DecodeGate) Onsets {
	t.Helper()
	on, ok := FlowControlOnsets(formFleet(g)).(Onsets)
	if !ok {
		t.Fatalf("form %+v: no onsets: %#v", g, FlowControlOnsets(formFleet(g)))
	}
	return on
}

// (a') at the fleet's own thresholds is today's gate byte for byte: the
// form threads the values and changes nothing else.
func TestGateForms_WaitingOnlyAtTodaysThresholdsIsToday(t *testing.T) {
	today := formFleet(nil)
	fl := formFleet(&DecodeGate{Form: GateFormScoreWaiting, QueueThreshold: FlowControlQueueThreshold, KVThreshold: FlowControlKVThreshold})
	for _, rate := range []float64{0.5, 2, 5, 8} {
		for _, q := range []float64{0, 0.9} {
			if got, want := resultJSON(t, TTFTAt(fl, rate, q)), resultJSON(t, TTFTAt(today, rate, q)); got != want {
				t.Errorf("TTFT at %g r/s q %g moved:\n got %s\nwant %s", rate, q, got, want)
			}
		}
	}
	if got, want := resultJSON(t, FlowControlOnsets(fl)), resultJSON(t, FlowControlOnsets(today)); got != want {
		t.Errorf("onsets moved: %s, want %s", got, want)
	}
}

// Each form reads its own parameters and its own count: a lower threshold
// or cap is a lower onset; the credit (requests on their way, counted from
// dispatch) closes the gate sooner than the waiting queue alone; counting
// from decode placement (b1) sooner than from dispatch (a”) never; the KV
// hold alone no sooner than the waiting queue and KV together; and the
// decode EPP's queue holds nothing on the prefill EPP's decode stage.
func TestGateForms_EachFormReadsItsParametersAndCount(t *testing.T) {
	today := formOnsets(t, nil)
	waiting := formOnsets(t, &DecodeGate{Form: GateFormScoreWaiting, QueueThreshold: FlowControlQueueThreshold, KVThreshold: FlowControlKVThreshold})
	waitingLow := formOnsets(t, &DecodeGate{Form: GateFormScoreWaiting, QueueThreshold: 1, KVThreshold: FlowControlKVThreshold})
	credit := formOnsets(t, &DecodeGate{Form: GateFormScoreCredit, QueueThreshold: FlowControlQueueThreshold, KVThreshold: FlowControlKVThreshold})
	capLow := formOnsets(t, &DecodeGate{Form: GateFormConcurrency, Cap: 4})
	capHigh := formOnsets(t, &DecodeGate{Form: GateFormConcurrency, Cap: 16})
	hold := formOnsets(t, &DecodeGate{Form: GateFormPrefillHold, Cap: 16})
	kv := formOnsets(t, &DecodeGate{Form: GateFormKVHold, KVThreshold: FlowControlKVThreshold})
	queue := formOnsets(t, &DecodeGate{Form: GateFormDecodeQueue})
	t.Logf("decode onsets r/s: today %.4g, a' %.4g (threshold 1: %.4g), a %.4g, a'' cap 4 %.4g cap 16 %.4g, b1 cap 16 %.4g, b3 %.4g, b2 %.4g",
		today.Decode, waiting.Decode, waitingLow.Decode, credit.Decode, capLow.Decode, capHigh.Decode, hold.Decode, kv.Decode, queue.Decode)
	if waiting.Decode != today.Decode {
		t.Errorf("a' at today's thresholds: onset %g, want today's %g", waiting.Decode, today.Decode)
	}
	if !(waitingLow.Decode < waiting.Decode) {
		t.Errorf("a' threshold 1: onset %g, want under threshold 5's %g", waitingLow.Decode, waiting.Decode)
	}
	if !(credit.Decode < waiting.Decode) {
		t.Errorf("a: onset %g, want the credit to close it under a' %g", credit.Decode, waiting.Decode)
	}
	if !(capLow.Decode < capHigh.Decode) {
		t.Errorf("a'': cap 4 onset %g, want under cap 16's %g", capLow.Decode, capHigh.Decode)
	}
	if !(hold.Decode > capHigh.Decode) {
		t.Errorf("b1 cap 16: onset %g, want above a'' cap 16's %g (no prefill in flight counted)", hold.Decode, capHigh.Decode)
	}
	if !(kv.Decode >= waiting.Decode) {
		t.Errorf("b3: onset %g, want at least a' %g", kv.Decode, waiting.Decode)
	}
	if !(queue.Decode >= kv.Decode && queue.Decode >= hold.Decode) {
		t.Errorf("b2: onset %g, want the decode knee, above every held form", queue.Decode)
	}
	for _, o := range []Onsets{today, waiting, credit, capLow, hold, kv, queue} {
		if o.Prefill != today.Prefill {
			t.Errorf("a read form moved the prefill onset: %+v (today %+v)", o, today)
		}
	}
}

// A form read from nothing is (a) at the defaults, flagged, its onset
// banded with (a”) at the default cap; a form missing a parameter it reads
// is refused, not priced on a zero.
func TestGateForms_AssumedIsBandedAndAMissingParameterRefused(t *testing.T) {
	g := DecodeGate{Form: GateFormScoreCredit, QueueThreshold: FlowControlQueueThreshold, KVThreshold: FlowControlKVThreshold,
		Assumed: true, BandCap: 100}
	on := formOnsets(t, &g)
	read := formOnsets(t, &DecodeGate{Form: GateFormScoreCredit, QueueThreshold: FlowControlQueueThreshold, KVThreshold: FlowControlKVThreshold})
	low, high, ok := DecodeOnsetBand(formFleet(&g))
	if on.Decode != read.Decode || !ok || !(low <= on.Decode && on.Decode <= high && low < high) {
		t.Errorf("assumed: onset %g in [%g, %g] (%v), want a's %g inside a band of some width", on.Decode, low, high, ok, read.Decode)
	}
	if _, _, ok := DecodeOnsetBand(formFleet(&DecodeGate{Form: GateFormScoreCredit, QueueThreshold: 5, KVThreshold: 0.8})); ok {
		t.Error("a read form: banded, want no band")
	}
	r := TTFTAt(formFleet(&g), 0.5, 0.9)
	tt, isTT := r.(TTFT)
	if !isTT || !slices.Contains(tt.Flags, GateFormAssumed) {
		t.Errorf("assumed: %#v, want flagged %s", r, GateFormAssumed)
	}
	for _, bad := range []DecodeGate{
		{Form: GateFormConcurrency},
		{Form: GateFormScoreCredit, QueueThreshold: 5},
		{Form: GateFormKVHold},
		{Form: GateFormScoreCredit, QueueThreshold: 5, KVThreshold: 0.8, Assumed: true},
		{Form: "c"},
	} {
		u, ok := FlowControlOnsets(formFleet(&bad)).(Unanswerable)
		if !ok || u.Reason != FlowControlUnknown {
			t.Errorf("%+v: %#v, want refused %s", bad, FlowControlOnsets(formFleet(&bad)), FlowControlUnknown)
		}
	}
}

// The closed share reads the same count as the onset: (a') is today's
// tail, the credit's is no lower, and a cap no pod reaches holds nothing.
func TestGateForms_TheClosedShareReadsTheFormsCount(t *testing.T) {
	fl := formFleet(nil)
	pl, u := fl.plan()
	if u != nil {
		t.Fatalf("plan: %#v", u)
	}
	rate := 0.5 * pl.onsets.Decode
	waiting := DecodeGate{Form: GateFormScoreWaiting, QueueThreshold: FlowControlQueueThreshold, KVThreshold: FlowControlKVThreshold}
	credit := waiting
	credit.Form = GateFormScoreCredit
	today := decodeScoreTail(*pl.d, rate, FlowControlQueueThreshold, FlowControlKVThreshold)
	if got := pl.decodeGateTail(waiting, rate); got != today {
		t.Errorf("a' tail %g, want today's %g", got, today)
	}
	if got := pl.decodeGateTail(credit, rate); !(got >= today) {
		t.Errorf("a tail %g, want at least a' %g", got, today)
	}
	if got := pl.decodeGateTail(DecodeGate{Form: GateFormConcurrency, Cap: 1e9}, rate); got != 0 {
		t.Errorf("a'' at an unreachable cap: tail %g, want 0", got)
	}
	// gateClosed reads the form the fleet carries.
	closedToday := pl.gateClosed(rate)
	pl.fc.Decode = &DecodeGate{Form: GateFormConcurrency, Cap: 1e9}
	if got := pl.gateClosed(rate); got != 0 || !(closedToday > 0) {
		t.Errorf("gateClosed: a'' at an unreachable cap %g, today %g; want 0 and above 0", got, closedToday)
	}
	pl.fc.Decode = &credit
	if got := pl.gateClosed(rate); !(got >= closedToday) {
		t.Errorf("gateClosed: a %g, want at least today's %g", got, closedToday)
	}
}
