package main

import (
	"context"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A Prometheus source that names no window reads the live one: the last
// hour (defaultWindow), ending liveSettle back, rounded down to the capture
// step, so that its last step's scrapes have landed and its ends are on
// the step grid every read shares. The window is held for the namespace
// (liveWindow): while it is read, and for liveFreshness after its read
// ended, the same window is asked again, so that a page reload is a
// lookup of the inputs it answered (SourceVersion); past that the next ask
// moves it on, and reads only the cycles since (heldWindow).

// liveSettle is how far back of now the live window ends.
const liveSettle = 30 * time.Second

// defaultStep is the capture step where serve's --step is not set.
const defaultStep = 15 * time.Second

// minLiveFreshness is the shortest time a live window is answered again
// as read; the capture step where that is longer (liveFreshness).
const minLiveFreshness = time.Minute

// liveWindow is the live window of a namespace: its ends, and when its
// read ended (zero while it is read).
type liveWindow struct {
	from, to time.Time
	readAt   time.Time
	// chosenAt is when it was chosen: a read that never ended (a request
	// refused busy before it read) holds it for maxLiveRead at most.
	chosenAt time.Time
}

// maxLiveRead is how long a live window whose read has not ended is held:
// past it the next ask moves it on.
const maxLiveRead = 10 * time.Minute

// liveWindows is the server's live windows and what it read of each
// Prometheus window, by namespace and windowKeyOf.
type liveWindows struct {
	mu   sync.Mutex
	live map[string]*liveWindow
	held map[string]*heldWindow
	// anchors is each Prometheus window's anchor, by windowKeyOf: where
	// its live window learns from (serve_learned.go).
	anchors map[string]time.Time
	// warmed is each Prometheus window's warm-up, by windowKeyOf: its
	// learned states loaded once (warmWindow).
	warmed map[string]*sync.Once
	// slots bounds the range queries asked at once (maxRangeQueries).
	slots chan struct{}
}

// step is serve's capture step.
func (s *servedSources) step() time.Duration {
	if s.window.step > 0 {
		return s.window.step
	}
	return defaultStep
}

// liveFreshness is how long a live window is answered again as read once
// its read ended.
func (s *servedSources) liveFreshness() time.Duration { return max(s.step(), minLiveFreshness) }

// clock is the server's clock.
func (s *servedSources) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// liveEnds is the live window of namespace: the one held while it is read
// and for liveFreshness after, else, with advance, the one ending now
// (liveSettle back, on the step grid), held from now on. Without advance
// nothing moves: the window held, or the one advance would hold.
func (s *servedSources) liveEnds(namespace string, advance bool) (from, to time.Time) {
	now := s.clock()
	end := now.Add(-liveSettle).UTC().Truncate(s.step())
	l := &s.lives
	l.mu.Lock()
	defer l.mu.Unlock()
	// A window that would not move is kept as it is: a new one with the
	// same ends would wait for a read that a lookup of its inputs never
	// makes.
	if w, ok := l.live[namespace]; ok && (!advance || w.to.Equal(end) || (w.readAt.IsZero() && now.Sub(w.chosenAt) < maxLiveRead) ||
		(!w.readAt.IsZero() && now.Sub(w.readAt) < s.liveFreshness())) {
		return w.from, w.to
	}
	w := &liveWindow{from: end.Add(-s.liveSpan()), to: end, chosenAt: now}
	if advance {
		if l.live == nil {
			l.live = map[string]*liveWindow{}
		}
		l.live[namespace] = w
	}
	return w.from, w.to
}

// liveDone ends the read of namespace's live window: read (ok, over from
// to to), it is answered again for liveFreshness from now; failed, the
// window being read is dropped, and the next ask reads the window then.
// A window read already is left as it is.
func (s *servedSources) liveDone(namespace string, from, to time.Time, ok bool) {
	l := &s.lives
	l.mu.Lock()
	defer l.mu.Unlock()
	w, held := l.live[namespace]
	if !held || !w.readAt.IsZero() {
		return
	}
	switch {
	case !ok:
		delete(l.live, namespace)
	case w.from.Equal(from) && w.to.Equal(to):
		w.readAt = s.clock()
	}
}

// heldFor is what the server read of the window of prom and namespace,
// kept in the window cache on disk where serve keeps one (cacheDir), once
// the learned states kept for it are loaded (warmWindow).
func (s *servedSources) heldFor(prom, namespace string) *heldWindow {
	h := s.heldWindowOf(prom, namespace)
	s.warmWindow(prom, namespace, h)
	return h
}

// heldWindowOf is heldFor before the window's warm-up.
func (s *servedSources) heldWindowOf(prom, namespace string) *heldWindow {
	l := &s.lives
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held == nil {
		l.held = map[string]*heldWindow{}
	}
	k := windowKeyOf(prom, namespace)
	h, ok := l.held[k]
	if !ok {
		file := ""
		if s.cacheDir != "" {
			file = windowFileOf(s.cacheDir, prom, namespace)
		}
		h = newHeldWindow(file, s.clock)
		l.held[k] = h
	}
	return h
}

// rangeSlots is the server's range queries in flight, made on first use.
func (s *servedSources) rangeSlots() chan struct{} {
	l := &s.lives
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.slots == nil {
		l.slots = make(chan struct{}, maxRangeQueries)
	}
	return l.slots
}

// prometheusVersion is SourceVersion of a Prometheus source: the window
// it reads, by its Prometheus, namespace and ends, once the namespace is
// one the request may read (checkNamespace). A live window is the one
// liveEnds holds; given previous, nothing moves, so the server's check
// that the resolve read the version it looked up sees the same window. A
// window that ends within liveSettle of now is still moving, and has none.
func (s *servedSources) prometheusVersion(ctx context.Context, src whatifapi.SourceRequest, previous string) (string, bool) {
	if s.window.prometheus == "" || src.Name != "" || src.Cycle != 0 || (src.From == "") != (src.To == "") {
		return "", false
	}
	ns := s.window.namespace
	if src.Namespace != "" {
		ns = src.Namespace
	}
	if s.checkNamespace(ctx, ns) != nil {
		return "", false
	}
	var from, to time.Time
	if src.From == "" {
		from, to = s.liveEnds(ns, previous == "")
	} else {
		var ferr, terr error
		from, ferr = parseTime(src.From)
		to, terr = parseTime(src.To)
		if ferr != nil || terr != nil || to.After(s.clock().Add(-liveSettle)) {
			return "", false
		}
	}
	return "prometheus\x00" + windowKeyOf(s.window.prometheus, ns) + "\x00" + from.Format(time.RFC3339Nano) + "\x00" + to.Format(time.RFC3339Nano), true
}
