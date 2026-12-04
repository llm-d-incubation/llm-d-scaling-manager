package whatif

import (
	"math"
	"slices"
	"testing"
)

// chunkedHistogram is a heavy-tailed computed-prompt histogram: 980 prompts
// in (1000, 2000], 15 in (5000, 10000], 5 in (100000, 200000], cumulative as
// the engines count it.
func chunkedHistogram() map[float64]float64 {
	return map[float64]float64{1000: 0, 2000: 980, 5000: 980, 10000: 995, 20000: 995, 50000: 995, 100000: 995,
		200000: 1000, math.Inf(1): 1000}
}

// The body is every bucket up to the first bound at or above the cut: an
// 8192-token budget reads the (5000, 10000] bucket into it. The tokens are
// split on the side that prices more wait: the tail at its lower edges, the
// rest the body's, its spread the widest its buckets allow there.
func TestReadPromptBody_SplitsAtTheFirstBoundPastTheCut(t *testing.T) {
	mean := 2400.0 // 2.4M tokens over 1000 requests
	b, ok := ReadPromptBody(chunkedHistogram(), mean, 8192, 0)
	if !ok {
		t.Fatal("no body read")
	}
	if b.Cut != 10000 {
		t.Errorf("cut %g, want the bound 10000", b.Cut)
	}
	nearRel(t, "request share", b.RequestShare, 0.995, 1e-12)
	// The tail at its lower edges holds 5 * 100000 tokens of the 2.4M.
	nearRel(t, "work share", b.WorkShare, (2.4e6-5e5)/2.4e6, 1e-12)
	// The body's own second moment at its mean, by hand: 980 at 1000, 15 at
	// 5000 hold 1.055M; the 0.845M left go up top bucket first, 15*5000 to
	// 10000 then 0.77M on the (1000, 2000] bucket's mass.
	second := 15*10000.0*10000 + (770000/1000.0)*2000*2000 + (980-770)*1000.0*1000
	mb := 1.9e6 / 995
	nearRel(t, "body cv", b.CV, math.Sqrt(second/995/(mb*mb)-1), 1e-9)
	whole := ReadPromptSpread(chunkedHistogram(), mean)
	if !(b.CV < whole.CV) {
		t.Errorf("body cv %g not under the whole mix's %g", b.CV, whole.CV)
	}
	// The window reads the same pooled histogram.
	if _, ok := (*PromptWindow)(nil).BodyWithin(8192, 0); ok {
		t.Error("an empty window read a body")
	}
}

// No tail past the cut, no histogram, no mean or no cut is no body: the whole
// mix prices the wait as before.
func TestReadPromptBody_NoTailIsNoBody(t *testing.T) {
	h := chunkedHistogram()
	if _, ok := ReadPromptBody(h, 2400, 300000, 0); ok {
		t.Error("a cut past every request read a body")
	}
	if _, ok := ReadPromptBody(h, 2400, 1e7, 0); ok {
		t.Error("a cut past the last bound read a body")
	}
	for _, c := range []struct {
		h         map[float64]float64
		mean, cut float64
	}{{nil, 2400, 8192}, {h, 0, 8192}, {h, 2400, 0}, {h, 2400, math.Inf(1)}} {
		if _, ok := ReadPromptBody(c.h, c.mean, c.cut, 0); ok {
			t.Errorf("%v at mean %g, cut %g read a body", c.h, c.mean, c.cut)
		}
	}
	// Mass past the last bound is tail, read at its lower edge with no
	// context window to hold it.
	open := map[float64]float64{2000: 990, 10000: 995, math.Inf(1): 1000}
	if b, ok := ReadPromptBody(open, 2400, 8192, 0); !ok || b.RequestShare != 0.995 {
		t.Errorf("open tail: %+v %v", b, ok)
	}
}

// A body that is the whole mix prices as the switch off: no tail, no share
// of the pod, the same spread.
func TestChunkedTail_AWholeBodyPricesAsBefore(t *testing.T) {
	off := prefillOnly(2)
	on := off
	on.Prefill.ChunkedTail = PromptBody{Cut: 8192, CV: 2, RequestShare: 1, WorkShare: 1}
	knee := mustTTFT(t, TTFTAt(off, 1, 0)).PrefillKnee
	for _, q := range []float64{0, 0.9} {
		for _, r := range []float64{0.2 * knee, 0.6 * knee, 0.95 * knee} {
			a, b := mustTTFT(t, TTFTAt(off, r, q)), mustTTFT(t, TTFTAt(on, r, q))
			nearRel(t, "TTFT", b.Seconds, a.Seconds, 1e-12)
			if !slices.Contains(b.Flags, ChunkedTailShared) || slices.Contains(a.Flags, ChunkedTailShared) {
				t.Errorf("flags off %v on %v", a.Flags, b.Flags)
			}
		}
	}
}

// The mean is the body's first-come queue behind the tail's share of the
// pod, against Pollaczek-Khinchine for a server at speed 1 - rho_t worked by
// hand: W_b = lambda_b E[S_b^2] / (2 (1 - rho_t)(1 - rho)), every own time
// stretched by 1/(1 - rho_t), the tail's by 1/(1 - rho).
func TestChunkedTail_MeanIsTheBodyQueueBehindTheTail(t *testing.T) {
	fl := prefillOnly(3)
	body := PromptBody{Cut: 8192, CV: 1.2, RequestShare: 0.99, WorkShare: 0.7}
	fl.Prefill.ChunkedTail = body
	p := fl.Prefill
	vp, mean := p.VP, p.PromptTokens
	knee := mustTTFT(t, TTFTAt(fl, 1, 0)).PrefillKnee
	for _, share := range []float64{0.1, 0.5, 0.9} {
		rate := share * knee
		got := mustTTFT(t, TTFTAt(fl, rate, 0))
		rho := rate * mean / vp
		rhoT := rho * (1 - body.WorkShare)
		lb := rate * body.RequestShare
		sb := mean * body.WorkShare / body.RequestShare / vp
		wait := lb * sb * sb * (1 + body.CV*body.CV) / (2 * (1 - rhoT) * (1 - rho))
		own := mean / vp
		stretch := own*body.WorkShare/(1-rhoT) + own*(1-body.WorkShare)/(1-rho) - own
		// The stretch beyond the own work is the time a prompt waits on its
		// pod: EngineWait holds both.
		nearRel(t, "engine wait", got.Parts.EngineWait, wait+stretch, 1e-9)
		nearRel(t, "mean TTFT", got.Seconds, p.FixedLatency+own+wait+stretch, 1e-9)
		whole := mustTTFT(t, TTFTAt(prefillOnly(3), rate, 0))
		if !(got.Seconds < whole.Seconds) {
			t.Errorf("rate %g: %g not under the whole mix's %g", rate, got.Seconds, whole.Seconds)
		}
	}
	// It saturates with the pod, not before it.
	if _, ok := TTFTAt(fl, 0.999*knee, 0).(TTFT); !ok {
		t.Error("refused under the knee")
	}
}

// The percentiles stretch every own time by the tail's share: with no wait
// (a pod at rate 0+) the p90 is the own time's; with load it is the body's
// wait plus the stretched own time, above the unstretched one.
func TestChunkedTail_PercentilesStretchTheOwnTime(t *testing.T) {
	fl := prefillOnly(3)
	fl.Prefill.ChunkedTail = PromptBody{Cut: 8192, CV: 1.2, RequestShare: 0.99, WorkShare: 0.7}
	knee := mustTTFT(t, TTFTAt(fl, 1, 0)).PrefillKnee
	rate := 0.5 * knee
	got := mustTTFT(t, TTFTAt(fl, rate, 0.9))
	pl, u := fl.Prefill.check()
	if u != nil {
		t.Fatal(u)
	}
	rho := pl.utilization(rate)
	ct, ok := pl.chunkedTail(rho)
	if !ok {
		t.Fatal("no chunked plan")
	}
	nearRel(t, "stretch", ct.scale, 1/(1-rho*(1-0.7)), 1e-12)
	w, _ := ct.queue.engineWait(ct.rho)
	want := fl.Prefill.FixedLatency + block{wait: w, own: pl.own().scaled(ct.scale)}.quantile(0.1)
	nearRel(t, "p90", got.Seconds, want, 1e-9)
	o := newOwnTime(2, 0.5)
	s := o.scaled(1.5)
	nearRel(t, "scaled quantile", s.quantile(0.9), 1.5*o.quantile(0.9), 1e-12)
	nearRel(t, "scaled mean", s.mean, 3, 1e-12)
}

// Processor sharing's own price does not read the body: past MaxPSPromptCV
// the larger of the two is taken, and it is processor sharing's where the
// body's first-come price falls under it.
func TestChunkedTail_ProcessorSharingPriceUnmoved(t *testing.T) {
	off := prefillOnly(3)
	off.ProcessorSharing = true
	on := off
	on.Prefill.ChunkedTail = PromptBody{Cut: 8192, CV: 0.3, RequestShare: 0.999, WorkShare: 0.98}
	knee := mustTTFT(t, TTFTAt(off, 1, 0)).PrefillKnee
	ps := off
	ps.Prefill.Queue = QueueChoice{Model: QueueProcessorSharing}
	for _, r := range []float64{0.3 * knee, 0.8 * knee} {
		a, b, c := mustTTFT(t, TTFTAt(off, r, 0)), mustTTFT(t, TTFTAt(on, r, 0)), mustTTFT(t, TTFTAt(ps, r, 0))
		if !(b.Seconds <= a.Seconds) || !(b.Seconds >= c.Seconds*(1-1e-12)) {
			t.Errorf("rate %g: on %g, want between processor sharing's %g and off's %g", r, b.Seconds, c.Seconds, a.Seconds)
		}
	}
}

// A body no histogram could read is the caller's mistake.
func TestChunkedTail_RefusesAnInvalidBody(t *testing.T) {
	for _, b := range []PromptBody{
		{CV: -1, RequestShare: 1, WorkShare: 1}, {CV: 11, RequestShare: 1, WorkShare: 1},
		{CV: 1, RequestShare: 0, WorkShare: 0.5}, {CV: 1, RequestShare: 1.5, WorkShare: 0.5},
		{CV: 1, RequestShare: 0.9, WorkShare: math.NaN()}, {Cut: math.Inf(1), CV: 1, RequestShare: 0.9, WorkShare: 0.5},
	} {
		fl := prefillOnly(1)
		fl.Prefill.ChunkedTail = b
		u, ok := TTFTAt(fl, 1, 0).(Unanswerable)
		if !ok || u.Reason != InvalidInput {
			t.Errorf("%+v: %v", b, TTFTAt(fl, 1, 0))
		}
	}
}
