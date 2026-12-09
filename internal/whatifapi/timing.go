package whatifapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Stage names a request's Server-Timing header reports. Each is the time
// spent in that stage alone: a stage inside another (the corners inside a
// curve set) is taken out of the outer one, so the entries add up to the
// handler's time. StageOther is what no stage named, and StageTotal the
// handler's whole time, which the others sum to.
const (
	// StageVersion is reading a source's version for the reopen lookup
	// (SourceIdentifier).
	StageVersion = "version"
	// StageWait is waiting on another request's resolve or pricing of the
	// same key (flight.doFor).
	StageWait = "wait"
	// StageResolve is the resolve outside the passes named below.
	StageResolve = "resolve"
	// StageSource is opening the source: a recording's file, or a
	// Prometheus window's capture and generation.
	StageSource = "source"
	// StageFetch is a Prometheus window's range queries asked before its
	// capture, each joined with what the server held of it; StageCapture
	// the capture after them (the collector's cycles, played from what
	// was fetched); StageGenerate the recording generated from it; and
	// StageSave writing the window and its learned state to the cache on
	// disk. All four run inside StageSource.
	StageFetch    = "fetch"
	StageCapture  = "capture"
	StageGenerate = "generate"
	StageSave     = "save"
	// StageCheck is the check pass: every line read and summed.
	StageCheck = "check"
	// StageReplay is the replay pass: the learners' state, and the series
	// the replay collects on the way.
	StageReplay = "replay"
	// StageFleets is pricing the recorded fleet for the inputs document.
	StageFleets = "fleets"
	// StageSeries is the series and latency samples.
	StageSeries = "series"
	// StageCosts is fitting the cached-token cost.
	StageCosts = "costs"
	// StageV2Series is the series the experimental models read.
	StageV2Series = "v2series"
	// StageFitTTFT is fitting the experimental TTFT model.
	StageFitTTFT = "fit-ttft"
	// StageFitTPOT is fitting the experimental TPOT model.
	StageFitTPOT = "fit-tpot"
	// StageSelfCheck is the self-check.
	StageSelfCheck = "selfcheck"
	// StagePlan is pricing a plan not cached, outside the curves, the
	// limits and the corners: the figures at the rate, the lines and the
	// steps.
	StagePlan = "plan"
	// StageCurves is pricing a curve set not cached.
	StageCurves = "curves"
	// StageCorners is pricing a figure at the corners of V_P and f, its
	// band.
	StageCorners = "corners"
	// StageLimits is pricing a limit entry not cached.
	StageLimits = "limits"
	// StageReport is a report: the whole of the pricer's Report, which
	// prices it without the curves, limits or corners stages, so none is
	// named inside it.
	StageReport = "report"
	// StageSearch is a size's search for the smallest fleet.
	StageSearch = "search"
	// StageOther is the handler's time no stage named.
	StageOther = "other"
	// StageTotal is the handler's time, from the request read to the
	// header written.
	StageTotal = "total"
)

// Timing is one request's time per stage, written as its Server-Timing
// header. A request runs its stages on its own goroutine, one inside
// another; Timing keeps them as a stack and charges each stage its own time
// alone. A nil Timing records nothing, so code that runs outside a request
// (the CLI, a background fit) calls it as it is.
type Timing struct {
	mu    sync.Mutex
	start time.Time
	now   func() time.Time
	// stack is the stages open, innermost last.
	stack []*timingFrame
	// spent and calls are each stage's own time and how often it ran;
	// order is the stages in the order first seen.
	spent map[string]time.Duration
	calls map[string]int
	order []string
	// written is set once the header is, and closes the record.
	written bool
}

// timingFrame is a stage open: its name, when it started, and the time its
// inner stages took.
type timingFrame struct {
	name  string
	start time.Time
	inner time.Duration
}

// newTiming is a Timing started now, read from now.
func newTiming(now func() time.Time) *Timing {
	return &Timing{start: now(), now: now, spent: map[string]time.Duration{}, calls: map[string]int{}}
}

// timingKey is the context key of a request's Timing.
type timingKey struct{}

// timingOf is the Timing a request's context carries, nil for none.
func timingOf(ctx context.Context) *Timing {
	t, _ := ctx.Value(timingKey{}).(*Timing)
	return t
}

// withTiming is ctx carrying t.
func withTiming(ctx context.Context, t *Timing) context.Context {
	return context.WithValue(ctx, timingKey{}, t)
}

// StageOf starts the stage name on ctx's Timing and returns the call that
// ends it: defer whatifapi.StageOf(ctx, name)().
func StageOf(ctx context.Context, name string) func() {
	return timingOf(ctx).Stage(name)
}

// Stage starts the stage name and returns the call that ends it. Ending a
// stage ends any stage opened inside it and left open.
func (t *Timing) Stage(name string) func() {
	if t == nil {
		return func() {}
	}
	t.mu.Lock()
	f := &timingFrame{name: name, start: t.now()}
	t.stack = append(t.stack, f)
	t.mu.Unlock()
	return func() { t.end(f) }
}

// end closes f and every stage opened inside it, charging each its own
// time and its parent the whole.
func (t *Timing) end(f *timingFrame) {
	t.mu.Lock()
	defer t.mu.Unlock()
	at := -1
	for i := len(t.stack) - 1; i >= 0; i-- {
		if t.stack[i] == f {
			at = i
			break
		}
	}
	if at < 0 {
		return
	}
	now := t.now()
	for len(t.stack) > at {
		top := t.stack[len(t.stack)-1]
		t.stack = t.stack[:len(t.stack)-1]
		whole := now.Sub(top.start)
		t.charge(top.name, whole-top.inner)
		if len(t.stack) > 0 {
			t.stack[len(t.stack)-1].inner += whole
		}
	}
}

// clock is the time on t's clock, the zero time on a nil Timing.
func (t *Timing) clock() time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.now()
}

// Add charges d to the stage name, as a stage of that length that ended
// now: for a wait measured by its caller.
func (t *Timing) Add(name string, d time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.charge(name, d)
	if len(t.stack) > 0 {
		t.stack[len(t.stack)-1].inner += d
	}
}

// charge adds d to name's own time and one to its calls. The caller holds
// the lock; nothing is charged once the header is written.
func (t *Timing) charge(name string, d time.Duration) {
	if t.written {
		return
	}
	if _, ok := t.spent[name]; !ok {
		t.order = append(t.order, name)
	}
	t.spent[name] += d
	t.calls[name]++
}

// header is the Server-Timing value at now: each stage's own time in
// milliseconds and its calls, then other and total. Stages still open are
// charged up to now as other, as the handler's time not yet in a stage: other
// is total less the closed stages' time, so an open stage needs no entry of
// its own. Once written, the record is closed: a stage that closes later is
// not in the header.
func (t *Timing) header() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.written = true
	total := t.now().Sub(t.start)
	named := time.Duration(0)
	parts := make([]string, 0, len(t.order)+2)
	for _, name := range t.order {
		named += t.spent[name]
		parts = append(parts, fmt.Sprintf("%s;dur=%s;desc=\"n=%d\"", name, ms(t.spent[name]), t.calls[name]))
	}
	parts = append(parts, fmt.Sprintf("%s;dur=%s", StageOther, ms(max(total-named, 0))), fmt.Sprintf("%s;dur=%s", StageTotal, ms(total)))
	return strings.Join(parts, ", ")
}

// ms is d in milliseconds, to the microsecond.
func ms(d time.Duration) string {
	return fmt.Sprintf("%.3f", float64(d.Microseconds())/1000)
}

// timed is next with a Timing on each request's context, written as the
// Server-Timing header when the response's header is.
func timed(next http.Handler, now func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := newTiming(now)
		next.ServeHTTP(&timingWriter{ResponseWriter: w, t: t}, r.WithContext(withTiming(r.Context(), t)))
	})
}

// timingWriter sets the Server-Timing header before the first status or
// byte written.
type timingWriter struct {
	http.ResponseWriter
	t     *Timing
	wrote bool
}

// stamp sets the header once.
func (w *timingWriter) stamp() {
	if w.wrote {
		return
	}
	w.wrote = true
	w.Header().Set("Server-Timing", w.t.header())
}

// WriteHeader stamps the header, then writes the status.
func (w *timingWriter) WriteHeader(status int) {
	w.stamp()
	w.ResponseWriter.WriteHeader(status)
}

// Write stamps the header, then writes b.
func (w *timingWriter) Write(b []byte) (int, error) {
	w.stamp()
	return w.ResponseWriter.Write(b)
}

// Unwrap is the writer underneath, for http.ResponseController: the long
// requests move their write deadline through it.
func (w *timingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
