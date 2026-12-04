package whatifapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"
)

// Replay mode plays one recording back as if it were live (serve --replay):
// a cursor walks its cycles at a speed, and the page reads, at the cursor's
// cycle t, the figures the planner would have shown then. Every figure at t
// is a plain inputs request at a cycle (SourceRequest.Cycle, never
// self-checked), so the state is the one a direct request at that cycle
// rebuilds. The cursor does not resolve each cycle it passes: it reads the
// figures at snapshots, Snapshots of them spread over the recording, which
// one replay reads as it passes them (SnapshotResolver, the self-check's
// own way of reading its folds), and which are kept in the inputs cache
// under the request the page sends for each, so that the page's request is
// a reopen, a lookup.
//
// The replay is the one wait before the cursor plays. Each snapshot's fit
// (the models priced on it, then kept) runs after it, one at a time in the
// background: the snapshot at the cursor first, then the ones ahead of it,
// then the ones behind. The page names each snapshot's state, and a cursor
// on a snapshot not fitted yet waits for it, on the newest one held. A
// snapshot dropped from the cache is resolved again, on its own, when the
// cursor reaches it.

// The playback's defaults and bounds.
const (
	// DefaultPlaybackSnapshots is how many snapshots the recording is read
	// at when the configuration names none: every half hour of a day.
	DefaultPlaybackSnapshots = 48
	// MaxPlaybackSnapshots bounds them: each is a state held in memory.
	MaxPlaybackSnapshots = 400
	// DefaultPlaybackWindow is the window the Live graphs draw, ending at
	// the cursor.
	DefaultPlaybackWindow = 6 * time.Hour
	// MaxPlaybackSpeed is the fastest speed a request may set.
	MaxPlaybackSpeed = 600
	// playbackTick is how often the playback looks for a snapshot to
	// resolve again.
	playbackTick = 500 * time.Millisecond
)

// The playback's states (PlaybackState.Status).
const (
	// PlaybackWarming is a recording still being read at its snapshots.
	PlaybackWarming = "warming"
	// PlaybackReady is a cursor that plays.
	PlaybackReady = "ready"
	// PlaybackFailed is a recording that did not open; Detail says why.
	PlaybackFailed = "failed"
)

// The snapshots' states (SnapshotState.Status).
const (
	// SnapshotQueued is a snapshot read, its fit waiting its turn.
	SnapshotQueued = "queued"
	// SnapshotFitting is the snapshot being fitted, or read again.
	SnapshotFitting = "fitting"
	// SnapshotHeld is a snapshot fitted and held: its figures stand.
	SnapshotHeld = "held"
	// SnapshotDropped is a snapshot the cache dropped: it is read again,
	// on its own, when the cursor reaches it.
	SnapshotDropped = "dropped"
	// SnapshotFailed is a snapshot that could not be fitted; Detail says
	// why. It is not tried again.
	SnapshotFailed = "failed"
)

// SnapshotResolver is a Resolver that reads a recording at several cycles
// in one replay: req's own cycle (0 its last), and the earlier ones also
// picks given it, each resolved as Resolve resolves req at that cycle, and
// never self-checked. A cycle also picks at or past req's, or below 1, is
// absent from the answer.
type SnapshotResolver interface {
	ResolveCycles(ctx context.Context, req InputsRequest, also func(cycle int) []int) (*Resolved, map[int]*Resolved, error)
}

// playbackKey is the context key of a playback's own requests.
type playbackKey struct{}

// InPlayback reports whether ctx is the playback's: the requests it sends
// to read the recording at its snapshots, fit them and replay the
// controller. A Resolver names the fleet in its refusals by the flags that
// pick it in replay mode (serve --replay-model) rather than by the request
// fields a page or a client sets.
func InPlayback(ctx context.Context) bool {
	in, _ := ctx.Value(playbackKey{}).(bool)
	return in
}

// PlaybackConfig is replay mode's configuration (Config.Playback).
type PlaybackConfig struct {
	// Source is the recording played back, a name the Resolver reads.
	Source string
	// Model, PrefillVariant and DecodeVariant pick the fleet where the
	// recording holds more than one; empty takes the only one.
	Model, PrefillVariant, DecodeVariant string
	// Snapshots is how many snapshots the recording is read at, evenly
	// spaced by cycle, the last cycle the last of them; 0 is
	// DefaultPlaybackSnapshots.
	Snapshots int
	// Window is the Live graphs' window; 0 is DefaultPlaybackWindow. Start
	// is where the cursor starts, past the recording's first cycle; 0 is
	// the window.
	Window, Start time.Duration
	// Now is the wall clock; time.Now when nil.
	Now func() time.Time
	// Log, when set, is told how long the replay and each snapshot's fit
	// took, one line each.
	Log func(line string)
}

// PlaybackRequest is POST /v1/replay's body: each field set moves the
// cursor, the seek first. Speed is recorded seconds a wall second, 0 to
// pause; SeekCycle a cycle from 1; SeekAt a time in the recording (RFC 3339).
type PlaybackRequest struct {
	Speed     *float64 `json:"speed,omitempty"`
	SeekCycle int      `json:"seekCycle,omitempty"`
	SeekAt    string   `json:"seekAt,omitempty"`
}

// SnapshotState is one snapshot's state (PlaybackState.SnapshotStates).
type SnapshotState struct {
	// Cycle is the snapshot's cycle, At its time.
	Cycle int       `json:"cycle"`
	At    time.Time `json:"at"`
	// Status is SnapshotQueued, SnapshotFitting, SnapshotHeld,
	// SnapshotDropped or SnapshotFailed; Detail says why it failed.
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	// FitSeconds is how long its fit took, once it is held.
	FitSeconds float64 `json:"fitSeconds,omitempty"`
}

// PlaybackState is GET and POST /v1/replay's answer: the cursor, and the
// snapshot whose figures stand at it.
type PlaybackState struct {
	SchemaVersion int    `json:"schemaVersion"`
	Source        string `json:"source"`
	Status        string `json:"status"`
	Detail        string `json:"detail,omitempty"`
	// WarmingSeconds is how long the recording has been read, while it
	// warms; ReadSeconds how long its replay took, once read.
	WarmingSeconds float64 `json:"warmingSeconds,omitempty"`
	ReadSeconds    float64 `json:"readSeconds,omitempty"`
	// Cycle is the cursor's cycle t, from 1, of TotalCycles; At its time.
	Cycle       int       `json:"cycle"`
	TotalCycles int       `json:"totalCycles"`
	At          time.Time `json:"at"`
	FirstAt     time.Time `json:"firstAt"`
	LastAt      time.Time `json:"lastAt"`
	// Speed is recorded seconds a wall second; Paused is a speed of 0 or a
	// cursor at the last cycle.
	Speed  float64 `json:"speed"`
	Paused bool    `json:"paused"`
	// Step is the cycles between two snapshots, Snapshots the cycles they
	// are at, SnapshotStates each one's state, and WindowSeconds the window
	// the Live graphs draw, ending at At.
	Step           int             `json:"step"`
	Snapshots      []int           `json:"snapshots"`
	SnapshotStates []SnapshotState `json:"snapshotStates"`
	WindowSeconds  float64         `json:"windowSeconds"`
	// FiguresCycle is the newest snapshot at or below the cursor that is
	// held, whose figures stand at t (0 while none is), and FiguresAt its
	// time. Inputs is the inputs request that reads it, a lookup; every view
	// of the page, the Live check among them, prices on it.
	FiguresCycle int            `json:"figuresCycle"`
	FiguresAt    *time.Time     `json:"figuresAt,omitempty"`
	Inputs       *InputsRequest `json:"inputs,omitempty"`
	// WaitingCycle is the snapshot at or below the cursor where it is not
	// held yet, its fit still to come (0 where it is held): the figures
	// wait for it on FiguresCycle's.
	WaitingCycle int `json:"waitingCycle,omitempty"`
	// NextCycle is the snapshot after the cursor's, whose figures stand
	// once the cursor reaches it, and NextAt its time; absent past the last.
	NextCycle int        `json:"nextCycle,omitempty"`
	NextAt    *time.Time `json:"nextAt,omitempty"`
	// Resolving is the snapshot being fitted or resolved again, 0 for none,
	// and Resolved how many are held.
	Resolving int `json:"resolving,omitempty"`
	Resolved  int `json:"resolved"`
}

// cursor is the playback's position: the recorded time pos at the wall
// clock anchor, moving at speed recorded seconds a wall second, within
// [first, last].
type cursor struct {
	pos, anchor time.Time
	speed       float64
	first, last time.Time
}

// at is the cursor's recorded time at the wall clock now.
func (c cursor) at(now time.Time) time.Time {
	p := c.pos
	if c.speed > 0 && now.After(c.anchor) {
		// Capped at the last cycle before the conversion: a long play at a
		// high speed overflows a Duration, which would wrap to the first.
		moved := float64(now.Sub(c.anchor)) * c.speed
		if left := float64(c.last.Sub(p)); moved > left {
			moved = max(left, 0)
		}
		p = p.Add(time.Duration(moved))
	}
	return clampTime(p, c.first, c.last)
}

// setSpeed is the cursor moving at speed from now.
func (c cursor) setSpeed(now time.Time, speed float64) cursor {
	c.pos, c.anchor, c.speed = c.at(now), now, speed
	return c
}

// seek is the cursor at the recorded time to, from now, at its speed.
func (c cursor) seek(now, to time.Time) cursor {
	c.pos, c.anchor = clampTime(to, c.first, c.last), now
	return c
}

// clampTime is t within [lo, hi].
func clampTime(t, lo, hi time.Time) time.Time {
	if t.Before(lo) {
		return lo
	}
	if t.After(hi) {
		return hi
	}
	return t
}

// cycleAt is the cycle, from 1, whose time is the latest at or before t in
// times, the cycles' times in order; 1 before the first.
func cycleAt(times []time.Time, t time.Time) int {
	i := sort.Search(len(times), func(i int) bool { return times[i].After(t) })
	return max(i, 1)
}

// snapshotStep is the cycles between two of n snapshots of total cycles.
func snapshotStep(total, n int) int {
	return max((total+n-1)/max(n, 1), 1)
}

// snapshotCycles is the cycles the snapshots are at: every step, and the
// last.
func snapshotCycles(total, step int) []int {
	var out []int
	for c := step; c < total; c += step {
		out = append(out, c)
	}
	return append(out, total)
}

// snapshotOf is the snapshot at or below cycle: the last cycle itself, else
// the latest multiple of step; 0 below the first.
func snapshotOf(cycle, step, total int) int {
	if cycle >= total {
		return total
	}
	return cycle / max(step, 1) * max(step, 1)
}

// fitOrder is the order the snapshots in pending are fitted in, for a
// cursor whose snapshot is at: that one first, then the ones ahead of it,
// nearest first, then the ones behind it, nearest first.
func fitOrder(pending []int, at int) []int {
	out := slices.Clone(pending)
	rank := func(c int) (int, int) {
		switch {
		case c == at:
			return 0, 0
		case c > at:
			return 1, c - at
		}
		return 2, at - c
	}
	slices.SortFunc(out, func(a, b int) int {
		ga, da := rank(a)
		gb, db := rank(b)
		if ga != gb {
			return ga - gb
		}
		return da - db
	})
	return out
}

// snapshotFit fits one snapshot the replay read and keeps it: its inputs
// id.
type snapshotFit func(ctx context.Context) (string, error)

// snapshotPass is the recording read at its snapshots in one replay: each
// cycle's time, in order, and each snapshot's fit. A snapshot with no fit
// (or a nil one) is read again on its own when its turn comes.
type snapshotPass struct {
	times []time.Time
	fits  map[int]snapshotFit
}

// playback is replay mode's state.
type playback struct {
	cfg PlaybackConfig
	now func() time.Time
	// open resolves an inputs request as POST /v1/inputs does; snapshots
	// reads the recording at every snapshot (Server.openSnapshots); held
	// reports whether an inputs id is still in the cache, and seriesOf the
	// cycles it holds.
	open      func(ctx context.Context, req InputsRequest) ([]byte, error)
	snapshots func(ctx context.Context, p *playback) (snapshotPass, error)
	held      func(id string) bool
	seriesOf  func(id string) []SeriesSample
	// replayer replays the controller over the recording (nil: the
	// resolver cannot), and ctl is each replay a day plan asked for, a
	// switch set at an SLO (controller_replay.go), the least recently asked
	// dropped past controllerReplaysKept. ctlGone is each replay dropped
	// whose stepper the work goroutine has yet to close. Both are touched
	// under mu.
	replayer ControllerReplayer
	ctl      *lru[*controllerReplay]
	ctlGone  []*controllerReplay
	// fitTurn says the next piece of work goes to a fit or a resolve
	// before the controller replay. Only the work goroutine reads it.
	fitTurn bool

	mu     sync.Mutex
	status string
	detail string
	since  time.Time
	// read is how long the replay took.
	read  time.Duration
	times []time.Time
	step  int
	cur   cursor
	// fits is each snapshot read and not yet fitted; resolved each one
	// fitted, by id; resolving the one being fitted or read again, and
	// fitTook how long each fit took.
	fits      map[int]snapshotFit
	resolved  map[int]string
	resolving int
	fitTook   map[int]time.Duration
	// failed is each snapshot that did not fit or resolve again, with why:
	// it is not tried again.
	failed map[int]string
}

// count is the snapshots asked for.
func (p *playback) count() int {
	n := p.cfg.Snapshots
	if n <= 0 {
		n = DefaultPlaybackSnapshots
	}
	return min(n, MaxPlaybackSnapshots)
}

// window is the Live graphs' window.
func (p *playback) window() time.Duration {
	return orDefault(p.cfg.Window, DefaultPlaybackWindow)
}

// logf tells the configured log a line, if any.
func (p *playback) logf(format string, args ...any) {
	if p.cfg.Log != nil {
		p.cfg.Log(fmt.Sprintf(format, args...))
	}
}

// request is the inputs request that reads the recording at cycle, never
// self-checked: the request the page sends for it, so that the page's is a
// reopen.
func (p *playback) request(cycle int) InputsRequest {
	off := false
	return InputsRequest{Model: p.cfg.Model, PrefillVariant: p.cfg.PrefillVariant, DecodeVariant: p.cfg.DecodeVariant,
		SelfCheck: &off, Source: &SourceRequest{Kind: SourceRecording, Name: p.cfg.Source, Cycle: cycle}}
}

// run reads the recording at its snapshots, then fits them one at a time,
// the cursor's first, and resolves again any the cursor reaches that the
// cache dropped, until ctx ends.
func (p *playback) run(ctx context.Context) {
	ctx = context.WithValue(ctx, playbackKey{}, true)
	defer p.closeController()
	if !p.warm(ctx) {
		return
	}
	t := time.NewTicker(playbackTick)
	defer t.Stop()
	for ctx.Err() == nil {
		if p.work(ctx) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// warm reads the recording at every snapshot, in one replay, and starts
// the cursor, paused, at Start. The snapshots are fitted after it (work).
func (p *playback) warm(ctx context.Context) bool {
	start := p.now()
	pass, err := p.snapshots(ctx, p)
	if err == nil && len(pass.times) == 0 {
		err = fmt.Errorf("%s holds no cycles to play back", p.cfg.Source)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.status, p.detail = PlaybackFailed, err.Error()
		return false
	}
	p.read = p.now().Sub(start)
	p.times = pass.times
	p.step = snapshotStep(len(p.times), p.count())
	first, end := p.times[0], p.times[len(p.times)-1]
	p.cur = cursor{first: first, last: end}.seek(p.now(), first.Add(orDefault(p.cfg.Start, p.window())))
	for _, c := range snapshotCycles(len(p.times), p.step) {
		p.fits[c] = pass.fits[c]
	}
	p.status = PlaybackReady
	p.logf("--replay: read %s at %d snapshots in %.1f s; fitting each, the cursor's first", p.cfg.Source, len(p.fits), p.read.Seconds())
	return true
}

// timesOf is each cycle's time, as the inputs' series gives them; with no
// series of one sample a cycle, the cycles spread evenly over the source's
// span.
func (p *playback) timesOf(doc InputsResponse) ([]time.Time, error) {
	n := doc.Source.TotalCycles
	if n < 1 {
		return nil, fmt.Errorf("%s holds no cycles to play back", p.cfg.Source)
	}
	if series := p.seriesOf(doc.InputsID); len(series) == n {
		times := make([]time.Time, n)
		for i, s := range series {
			times[i] = s.At
		}
		if slices.IsSortedFunc(times, func(a, b time.Time) int { return a.Compare(b) }) {
			return times, nil
		}
	}
	times := make([]time.Time, n)
	span := doc.Source.LastAt.Sub(doc.Source.FirstAt)
	for i := range times {
		if n > 1 {
			times[i] = doc.Source.FirstAt.Add(span * time.Duration(i) / time.Duration(n-1))
		} else {
			times[i] = doc.Source.LastAt
		}
	}
	return times, nil
}

// cursorSnapshot is the snapshot at or below the cursor at the wall clock
// now, 0 before the first. The caller holds the lock.
func (p *playback) cursorSnapshot() int {
	return snapshotOf(cycleAt(p.times, p.cur.at(p.now())), p.step, len(p.times))
}

// work does one piece of the playback's background work: a chunk of the
// replayed controller toward the cursor, or a fit of the next snapshot in
// fitOrder, else a resolve again of the cursor's snapshot where the cache
// dropped it. The two take turns: a replay far behind the cursor (at the
// start, after a seek, at a high speed) would otherwise hold every fit,
// and the cursor's figures, until it caught up. Before either, the
// cursor's own snapshot where it waits for its fit: the page's figures wait
// on it. It reports whether it did any.
func (p *playback) work(ctx context.Context) bool {
	if c, fit, ok := p.cursorFit(); ok {
		p.fit(ctx, c, fit)
		return true
	}
	// The controller's turn first: the cursor's snapshot, the one the page
	// waits on, has just been fitted, or needs none.
	ctlTurn := !p.fitTurn
	p.fitTurn = !p.fitTurn
	if ctlTurn && p.stepController(ctx) {
		return true
	}
	if c, fit, ok := p.nextFit(); ok {
		p.fit(ctx, c, fit)
		return true
	}
	if c, ok := p.next(); ok {
		p.resolve(ctx, c)
		return true
	}
	return !ctlTurn && p.stepController(ctx)
}

// cursorFit is the cursor's snapshot and its fit, where it still waits for
// one; false where it does not.
func (p *playback) cursorFit() (int, snapshotFit, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status != PlaybackReady {
		return 0, nil, false
	}
	c := p.cursorSnapshot()
	fit, ok := p.fits[c]
	if !ok {
		return 0, nil, false
	}
	delete(p.fits, c)
	p.resolving = c
	return c, fit, true
}

// nextFit is the next snapshot to fit, in fitOrder from the cursor's, and
// its fit (nil: read it on its own); false with none left.
func (p *playback) nextFit() (int, snapshotFit, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status != PlaybackReady || len(p.fits) == 0 {
		return 0, nil, false
	}
	c := fitOrder(slices.Collect(maps.Keys(p.fits)), p.cursorSnapshot())[0]
	fit := p.fits[c]
	delete(p.fits, c)
	p.resolving = c
	return c, fit, true
}

// fit fits snapshot cycle with fit, or reads it on its own where fit is
// nil, and keeps its id.
func (p *playback) fit(ctx context.Context, cycle int, fit snapshotFit) {
	if fit == nil {
		p.resolve(ctx, cycle)
		return
	}
	start := p.now()
	id, err := fit(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resolving = 0
	took := p.now().Sub(start)
	if err != nil {
		if ctx.Err() == nil {
			p.failed[cycle] = err.Error()
			p.logf("--replay: the snapshot at cycle %d did not fit: %v", cycle, err)
		}
		return
	}
	p.resolved[cycle], p.fitTook[cycle] = id, took
	p.logf("--replay: the snapshot at cycle %d is held: fitted in %.1f s", cycle, took.Seconds())
}

// next is a snapshot to resolve again: the cursor's, where the cache
// dropped it; false with none.
func (p *playback) next() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status != PlaybackReady {
		return 0, false
	}
	s := p.cursorSnapshot()
	if _, bad := p.failed[s]; bad || s < 1 {
		return 0, false
	}
	if _, waits := p.fits[s]; waits {
		return 0, false
	}
	if id, ok := p.resolved[s]; !ok || !p.held(id) {
		delete(p.resolved, s)
		p.resolving = s
		return s, true
	}
	return 0, false
}

// resolve resolves snapshot cycle again, on its own, and keeps its id.
func (p *playback) resolve(ctx context.Context, cycle int) {
	start := p.now()
	body, err := p.openRetrying(ctx, p.request(cycle))
	var doc InputsResponse
	if err == nil {
		err = json.Unmarshal(body, &doc)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resolving = 0
	if err != nil {
		if ctx.Err() == nil {
			p.failed[cycle] = err.Error()
		}
		return
	}
	p.resolved[cycle], p.fitTook[cycle] = doc.InputsID, p.now().Sub(start)
}

// openRetrying is open, retried while the server is busy.
func (p *playback) openRetrying(ctx context.Context, req InputsRequest) ([]byte, error) {
	for {
		body, err := p.open(ctx, req)
		if !errors.Is(err, errBusy) {
			return body, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// snapshotStates is each snapshot's state. The caller holds the lock.
func (p *playback) snapshotStates() []SnapshotState {
	cycles := snapshotCycles(len(p.times), p.step)
	out := make([]SnapshotState, 0, len(cycles))
	for _, c := range cycles {
		s := SnapshotState{Cycle: c, At: p.times[c-1], Status: SnapshotQueued}
		id, ok := p.resolved[c]
		switch why, bad := p.failed[c]; {
		case bad:
			s.Status, s.Detail = SnapshotFailed, why
		case p.resolving == c:
			s.Status = SnapshotFitting
		case ok && p.held(id):
			s.Status, s.FitSeconds = SnapshotHeld, p.fitTook[c].Seconds()
		case ok:
			s.Status = SnapshotDropped
		}
		out = append(out, s)
	}
	return out
}

// state is the playback's state at the wall clock now.
func (p *playback) state() PlaybackState {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := PlaybackState{SchemaVersion: SchemaVersion, Source: p.cfg.Source, Status: p.status, Detail: p.detail,
		WindowSeconds: p.window().Seconds(), Snapshots: []int{}, SnapshotStates: []SnapshotState{}, Resolving: p.resolving}
	if p.status == PlaybackWarming {
		st.WarmingSeconds = p.now().Sub(p.since).Seconds()
	}
	if p.status != PlaybackReady {
		return st
	}
	n := len(p.times)
	now := p.cur.at(p.now())
	st.ReadSeconds = p.read.Seconds()
	st.Cycle, st.TotalCycles, st.At, st.FirstAt, st.LastAt = cycleAt(p.times, now), n, now, p.times[0], p.times[n-1]
	st.Speed, st.Step, st.Snapshots = p.cur.speed, p.step, snapshotCycles(n, p.step)
	st.SnapshotStates = p.snapshotStates()
	st.Paused = p.cur.speed == 0 || !now.Before(p.times[n-1])
	held := 0
	for s, id := range p.resolved {
		if !p.held(id) {
			continue
		}
		held++
		if s <= st.Cycle && s > st.FiguresCycle {
			st.FiguresCycle = s
		}
	}
	st.Resolved = held
	cs := snapshotOf(st.Cycle, p.step, n)
	if cs > 0 && cs != st.FiguresCycle {
		st.WaitingCycle = cs
	}
	if i := slices.IndexFunc(st.Snapshots, func(c int) bool { return c > cs }); i >= 0 {
		st.NextCycle = st.Snapshots[i]
		next := p.times[st.NextCycle-1]
		st.NextAt = &next
	}
	if st.FiguresCycle > 0 {
		at := p.times[st.FiguresCycle-1]
		st.FiguresAt = &at
		req := p.request(st.FiguresCycle)
		st.Inputs = &req
	}
	return st
}

// move applies a request to the cursor.
func (p *playback) move(req PlaybackRequest) error {
	if req.Speed != nil && (*req.Speed < 0 || *req.Speed > MaxPlaybackSpeed) {
		return InputErrorf("speed %g, want 0 (paused) up to %d", *req.Speed, MaxPlaybackSpeed)
	}
	if req.SeekCycle < 0 {
		return InputErrorf("seekCycle %d, want a cycle from 1", req.SeekCycle)
	}
	var seekAt time.Time
	if req.SeekAt != "" {
		var err error
		if seekAt, err = time.Parse(time.RFC3339, req.SeekAt); err != nil {
			return InputErrorf("seekAt %q, want an RFC 3339 time", req.SeekAt)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status != PlaybackReady {
		return InputErrorf("the recording is %s: the cursor moves once it is open", p.status)
	}
	now := p.now()
	switch {
	case req.SeekCycle > 0:
		p.cur = p.cur.seek(now, p.times[min(req.SeekCycle, len(p.times))-1])
	case !seekAt.IsZero():
		p.cur = p.cur.seek(now, seekAt)
	}
	if req.Speed != nil {
		p.cur = p.cur.setSpeed(now, *req.Speed)
	}
	return nil
}

// orDefault is d, or def where d is 0 or less.
func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// errNoPlayback is a replay request to a server not in replay mode.
var errNoPlayback = errors.New("this server plays no recording back: start it with --replay NAME")

// handlePlayback is GET and POST /v1/replay: the cursor, moved first by a
// POST's body.
func (s *Server) handlePlayback(w http.ResponseWriter, r *http.Request) {
	if s.playback == nil {
		writeError(w, http.StatusNotFound, errNoPlayback)
		return
	}
	if r.Method == http.MethodPost {
		var req PlaybackRequest
		if !readJSONUpTo(w, r, &req, maxBody) {
			return
		}
		if err := s.playback.move(req); err != nil {
			writeErr(w, err)
			return
		}
	}
	body, err := marshal(s.playback.state())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, body)
}

// RunPlayback plays the configured recording back until ctx ends: it reads
// the recording at its snapshots, fits them one at a time, the cursor's
// first, then resolves again any the cursor reaches that the cache
// dropped. It returns at once on a server not in replay mode.
func (s *Server) RunPlayback(ctx context.Context) {
	if s.playback != nil {
		s.playback.run(ctx)
	}
}

// newPlayback is the server's playback for cfg; nil without one. The
// inputs and the opens kept grow to hold every snapshot beside what they
// held.
func (s *Server) newPlayback(cfg *PlaybackConfig) *playback {
	if cfg == nil || cfg.Source == "" {
		return nil
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	p := &playback{cfg: *cfg, now: now, status: PlaybackWarming, since: now(), resolved: map[int]string{}, failed: map[int]string{},
		fits: map[int]snapshotFit{}, fitTook: map[int]time.Duration{},
		open: s.openInputs, snapshots: s.openSnapshots,
		held: func(id string) bool { _, ok := s.inputs.get(id); return ok },
		seriesOf: func(id string) []SeriesSample {
			if e, ok := s.inputs.get(id); ok {
				return e.series
			}
			return nil
		}, ctl: newLRU[*controllerReplay](controllerReplaysKept)}
	// Only the work goroutine steps a replay, so a dropped one is closed
	// there, never under the request that dropped it.
	p.ctl.evicted = func(c *controllerReplay) { p.ctlGone = append(p.ctlGone, c) }
	p.replayer, _ = s.resolver.(ControllerReplayer)
	s.inputs.grow(defaultInputs + p.count() + 1)
	s.opens.grow(defaultOpens + p.count() + 1)
	return p
}

// resolveOnASlot is the resolver's Resolve of req on one of the server's
// input slots, waiting for one until ctx ends.
func (s *Server) resolveOnASlot(ctx context.Context, req InputsRequest) (*Resolved, error) {
	for !acquire(s.inputSlots) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	defer func() { <-s.inputSlots }()
	return s.resolver.Resolve(ctx, req)
}

// openSnapshots reads p's recording at every snapshot in one replay where
// the resolver can (SnapshotResolver), else at its last cycle alone. Each
// snapshot read is fitted later, by its fit, and kept under the request the
// page sends for it, so that the page's is a reopen.
func (s *Server) openSnapshots(ctx context.Context, p *playback) (snapshotPass, error) {
	sr, ok := s.resolver.(SnapshotResolver)
	if !ok {
		body, err := p.openRetrying(ctx, p.request(0))
		if err != nil {
			return snapshotPass{}, err
		}
		var doc InputsResponse
		if err := json.Unmarshal(body, &doc); err != nil {
			return snapshotPass{}, err
		}
		times, err := p.timesOf(doc)
		if err != nil {
			return snapshotPass{}, err
		}
		id := doc.InputsID
		return snapshotPass{times: times, fits: map[int]snapshotFit{doc.Source.TotalCycles: func(context.Context) (string, error) { return id, nil }}}, nil
	}
	prep, err := s.prepareInputs(p.request(0))
	if err != nil {
		return snapshotPass{}, err
	}
	for !acquire(s.inputSlots) {
		select {
		case <-ctx.Done():
			return snapshotPass{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	main, early, err := func() (*Resolved, map[int]*Resolved, error) {
		defer func() { <-s.inputSlots }()
		return sr.ResolveCycles(ctx, prep.req, func(total int) []int {
			return snapshotCycles(total, snapshotStep(total, p.count()))
		})
	}()
	if err != nil {
		return snapshotPass{}, err
	}
	total := main.Inputs.Source.Cycle
	if len(main.Series) != total {
		return snapshotPass{}, fmt.Errorf("%s: the replay read %d cycles' times of %d", p.cfg.Source, len(main.Series), total)
	}
	times := make([]time.Time, total)
	for i, x := range main.Series {
		times[i] = x.At
	}
	all := map[int]*Resolved{total: main}
	for c, res := range early {
		all[c] = res
	}
	_, version := s.openKey(ctx, p.request(total), "")
	pass := snapshotPass{times: times, fits: make(map[int]snapshotFit, len(all))}
	for c, res := range all {
		pass.fits[c] = func(ctx context.Context) (string, error) {
			return s.keepSnapshot(ctx, p, prep, version, c, res)
		}
	}
	return pass, nil
}

// keepSnapshot fits res, the recording read at snapshot cycle, as an
// inputs request at that cycle is fitted (resolveInputs), and keeps it under
// the request the page sends for it, at the source's version: its id. As
// there, a model the cycle's fleet class earns and nothing asked is read
// in: the cycle is read again with it, since its series are read only then.
func (s *Server) keepSnapshot(ctx context.Context, p *playback, prep preparedInputs, version string, cycle int, res *Resolved) (string, error) {
	at := prep
	src := *prep.req.Source
	src.Cycle = cycle
	at.req.Source = &src
	at, again, err := s.classed(at, &res.Inputs)
	if err == nil && again {
		res, err = s.resolveOnASlot(ctx, at.req)
	}
	if err != nil {
		return "", fmt.Errorf("snapshot at cycle %d: %w", cycle, err)
	}
	body, id, keep, err := s.admitInputs(ctx, at, res)
	if err != nil {
		return "", fmt.Errorf("snapshot at cycle %d: %w", cycle, err)
	}
	if version != "" && keep {
		if key, _ := s.openKey(ctx, p.request(cycle), version); key != "" {
			s.opens.add(key, &openEntry{id: id, body: body})
		}
	}
	return id, nil
}
