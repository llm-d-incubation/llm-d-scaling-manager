package whatif

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The fit window's evidence as the model window store keeps it
// (EncodeFitWindow): a window's steps (FitStep) and the cycles of its last
// steps not yet cut into one, packed. Only what the v2 fits read is kept,
// each reading whole (a float64), each histogram edge once in a table, each
// time to the nanosecond in UTC. KeptFitStep and KeptFitCycle cut a step or
// a cycle to what the encoding keeps, so a window kept so restores from its
// evidence bit for bit.

// fitWindowMagic opens an encoded window; its last byte is the format.
// v2w2 added the structural TTFT's token rows; a v2w1 window does not read,
// and the window starts again, as with no ConfigMap. v2w3
// (fitWindowMagicCoordinator) is v2w2 with each mixture step's and cycle's
// coordinator phases (CoordinatorParts) after its token rows. It is written
// only where some step or cycle holds them: a window outside a coordinator
// layout is written as v2w2, byte for byte as before, and either reads.
var (
	fitWindowMagic            = []byte("v2w2")
	fitWindowMagicCoordinator = []byte("v2w3")
)

// EncodeFitWindow is steps and cycles packed, gzipped and in base64.
func EncodeFitWindow(steps []FitStep, cycles []FitCycle) (string, error) {
	raw := encodeFitWindow(steps, cycles)
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return "", err
	}
	if _, err := zw.Write(raw); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// DecodeFitWindow is the steps and cycles EncodeFitWindow packed into s.
func DecodeFitWindow(s string) ([]FitStep, []FitCycle, error) {
	z, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, nil, fmt.Errorf("the fit window's evidence: %w", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(z))
	if err != nil {
		return nil, nil, fmt.Errorf("the fit window's evidence: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxFitWindowBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("the fit window's evidence: %w", err)
	}
	if len(raw) > maxFitWindowBytes {
		return nil, nil, fmt.Errorf("the fit window's evidence unpacks past %d bytes", maxFitWindowBytes)
	}
	return decodeFitWindow(raw)
}

// maxFitWindowBytes bounds a window's evidence unpacked: a window of a
// thousand steps of the largest fleet the controller keeps is under it.
const maxFitWindowBytes = 64 << 20

// KeptFitStep is s as its evidence restores it.
func KeptFitStep(s FitStep) FitStep {
	steps, _, err := decodeFitWindow(encodeFitWindow([]FitStep{s}, nil))
	if err != nil || len(steps) != 1 {
		// The encoding of a step it wrote always reads back.
		panic(fmt.Sprintf("whatif: a step's evidence did not read back: %v", err))
	}
	return steps[0]
}

// KeptFitCycle is c as its evidence restores it.
func KeptFitCycle(c FitCycle) FitCycle {
	_, cycles, err := decodeFitWindow(encodeFitWindow(nil, []FitCycle{c}))
	if err != nil || len(cycles) != 1 {
		panic(fmt.Sprintf("whatif: a cycle's evidence did not read back: %v", err))
	}
	return cycles[0]
}

// fitWindowWriter packs a window: a body, and the tables of edges and
// strings it indexes, written ahead of it.
type fitWindowWriter struct {
	body    []byte
	edges   map[float64]uint64
	edgeOf  []float64
	strs    map[string]uint64
	strOf   []string
	last    int64
	scratch [binary.MaxVarintLen64]byte
	// coordinator writes v2w3: each mixture step and cycle with its
	// coordinator phases.
	coordinator bool
}

// holdsCoordinator says some mixture step or cycle of the window holds
// coordinator phases, which only v2w3 keeps.
func holdsCoordinator(steps []FitStep, cycles []FitCycle) bool {
	for i := range steps {
		if steps[i].Mixture.Coordinator != nil {
			return true
		}
	}
	for i := range cycles {
		if cycles[i].Mixture.Coordinator != nil {
			return true
		}
	}
	return false
}

// coordinatorParts writes p, v2w3 only.
func (w *fitWindowWriter) coordinatorParts(p *CoordinatorParts) {
	if !w.coordinator {
		return
	}
	w.bool(p != nil)
	if p == nil {
		return
	}
	for _, v := range [...]float64{p.Overhead, p.PrefillPhase, p.DecodePhase, p.KVTransfer} {
		w.float(v)
	}
	w.bool(p.KVKnown)
}

// coordinatorParts reads what the writer's coordinatorParts wrote: nil in a
// v2w2 window.
func (r *fitWindowReader) coordinatorParts() *CoordinatorParts {
	if !r.coordinator || !r.bool() {
		return nil
	}
	p := &CoordinatorParts{Overhead: r.float(), PrefillPhase: r.float(), DecodePhase: r.float(), KVTransfer: r.float()}
	p.KVKnown = r.bool()
	return p
}

func encodeFitWindow(steps []FitStep, cycles []FitCycle) []byte {
	w := &fitWindowWriter{edges: map[float64]uint64{}, strs: map[string]uint64{}, coordinator: holdsCoordinator(steps, cycles)}
	w.uint(uint64(len(steps)))
	for i := range steps {
		w.step(&steps[i])
	}
	w.uint(uint64(len(cycles)))
	for i := range cycles {
		w.cycle(&cycles[i])
	}
	body := w.body
	w.body = append([]byte(nil), fitWindowMagic...)
	if w.coordinator {
		w.body = append([]byte(nil), fitWindowMagicCoordinator...)
	}
	w.uint(uint64(len(w.edgeOf)))
	for _, e := range w.edgeOf {
		w.body = binary.LittleEndian.AppendUint64(w.body, math.Float64bits(e))
	}
	w.uint(uint64(len(w.strOf)))
	for _, s := range w.strOf {
		w.uint(uint64(len(s)))
		w.body = append(w.body, s...)
	}
	return append(w.body, body...)
}

func (w *fitWindowWriter) uint(v uint64) {
	n := binary.PutUvarint(w.scratch[:], v)
	w.body = append(w.body, w.scratch[:n]...)
}

func (w *fitWindowWriter) int(v int64) {
	n := binary.PutVarint(w.scratch[:], v)
	w.body = append(w.body, w.scratch[:n]...)
}

func (w *fitWindowWriter) bool(v bool) {
	if v {
		w.body = append(w.body, 1)
		return
	}
	w.body = append(w.body, 0)
}

// float is v, all 64 bits: a float32 moved an ill-conditioned TTFT slope
// by 7 % on the Qwen3-32B warm-up (slo/model_window_evidence.go).
func (w *fitWindowWriter) float(v float64) {
	w.body = binary.LittleEndian.AppendUint64(w.body, math.Float64bits(v))
}

// time is t to the nanosecond, as its distance from the last time written;
// the zero time is its own mark.
func (w *fitWindowWriter) time(t time.Time) {
	if t.IsZero() {
		w.bool(false)
		return
	}
	w.bool(true)
	ns := t.UnixNano()
	w.int(ns - w.last)
	w.last = ns
}

func (w *fitWindowWriter) edge(e float64) {
	i, ok := w.edges[e]
	if !ok {
		i = uint64(len(w.edgeOf))
		w.edges[e] = i
		w.edgeOf = append(w.edgeOf, e)
	}
	w.uint(i)
}

func (w *fitWindowWriter) str(s string) {
	i, ok := w.strs[s]
	if !ok {
		i = uint64(len(w.strOf))
		w.strs[s] = i
		w.strOf = append(w.strOf, s)
	}
	w.uint(i)
}

// count is a slice's or a map's length, 0 for nil and one more otherwise.
func (w *fitWindowWriter) count(n int, isNil bool) {
	if isNil {
		w.uint(0)
		return
	}
	w.uint(uint64(n) + 1)
}

// hist is a histogram by edge, its edges in order.
func (w *fitWindowWriter) hist(h map[float64]float64) {
	w.count(len(h), h == nil)
	for _, e := range slices.Sorted(maps.Keys(h)) {
		w.edge(e)
		w.float(h[e])
	}
}

func (w *fitWindowWriter) buckets(bs []domain.LatencyBucket) {
	w.count(len(bs), bs == nil)
	for _, b := range bs {
		w.edge(b.UpperBound)
		w.float(b.Rate)
	}
}

func (w *fitWindowWriter) edgeList(es []float64) {
	w.count(len(es), es == nil)
	for _, e := range es {
		w.edge(e)
	}
}

func (w *fitWindowWriter) floats(vs []float64) {
	w.count(len(vs), vs == nil)
	for _, v := range vs {
		w.float(v)
	}
}

func (w *fitWindowWriter) rank(r *MixtureRank) {
	for _, v := range [...]float64{r.Rate, r.PrefillTime, r.QueueTime, r.TTFT, r.Computed, r.Prompt, r.Frontend, r.Render, r.RenderRate} {
		w.float(v)
	}
}

// tokenRows writes the structural TTFT's token rows (TokenRow).
func (w *fitWindowWriter) tokenRows(rs []TokenRow) {
	w.count(len(rs), rs == nil)
	for _, r := range rs {
		for _, v := range [...]float64{r.Rate, r.Engine, r.Uncached, r.Device, r.Host} {
			w.float(v)
		}
	}
}

func (w *fitWindowWriter) mixtureStep(s *MixtureStep) {
	w.time(s.At)
	w.float(s.Rate)
	w.count(len(s.Ranks), s.Ranks == nil)
	for i := range s.Ranks {
		w.rank(&s.Ranks[i])
	}
	for _, h := range [...]map[float64]float64{s.Computed, s.Prompt, s.Queue, s.PrefillTTFTHist, s.DecodeTTFTHist, s.RouterProcessingHist} {
		w.hist(h)
	}
	for _, v := range [...]float64{s.PrefillTTFT, s.DecodeTTFT, s.PromptMean, s.RouterMean, s.RouterP90, s.RouterProcessingMean,
		s.RouterRenderMean} {
		w.float(v)
	}
	w.bool(s.Aggregated)
	w.float(s.Arrival)
	w.bool(s.ArrivalKnown)
	w.tokenRows(s.TokenRows)
	w.coordinatorParts(s.Coordinator)
}

// step writes s. The step's output lengths by group (TPOTDistStep.Law) are
// left out: only the per-length mixture reads them, which the controller
// does not fit.
func (w *fitWindowWriter) step(s *FitStep) {
	w.time(s.Start)
	w.time(s.First)
	w.time(s.At)
	w.uint(uint64(s.Cycles))
	w.uint(uint64(s.MixtureSkip))
	if s.MixtureSkip == MixtureStepFitted {
		w.mixtureStep(&s.Mixture)
		w.uint(uint64(s.Even))
	}
	w.hist(s.Computed)
	w.hist(s.Prompt)
	w.bool(s.TPOTOK)
	if s.TPOTOK {
		t := &s.TPOT
		w.float(t.Mean)
		w.float(t.Inv)
		w.float(t.GroupCV2)
		w.edgeList(t.Edges)
		w.floats(t.Counts)
		w.edgeList(t.EngineEdges)
		w.floats(t.EngineCum)
	}
	w.float(s.RateSum)
	w.uint(uint64(s.RateN))
	w.float(s.MeanRunning)
	w.bool(s.AcceptedOK)
	w.float(s.Accepted)
	w.hist(s.Output)
	w.float(s.GroupCV2)
	w.uint(uint64(s.GroupN))
	w.bool(s.RouterTPOTOK)
	if s.RouterTPOTOK {
		r := &s.RouterTPOT
		w.count(len(r.Buckets), r.Buckets == nil)
		for _, b := range r.Buckets {
			w.edge(b.UpperEdge)
			w.float(b.Count)
		}
		w.float(r.Sum)
		w.float(r.Count)
		w.float(r.Fill)
		w.bool(r.FillKnown)
		w.bool(r.SumMeasured)
	}
}

// cycle writes c: what the fits read of it (FitStepsOf). Of the router's
// reading that is its window, its TTFT and TPOT histograms and its
// request-processing buckets, which the slo analyzer's window keeps in
// place of the mixture cycle's map (slo.windowCycle); the mixture cycle's
// histograms are kept as maps or as buckets (MixtureCycle.Compact),
// whichever it holds. The aggregated
// pods' decode sides (MixtureCycle.RankDecodes) are left out: only the
// aggregated model reads them, and the slo analyzer drops them from the
// window it keeps (slo.windowCycle). The prefill pods' token rows
// (MixtureCycle.TokenRows) are kept where the cycle holds them: the
// structural TTFT reads them, and the window keeps them only with its
// switches on (slo.windowCycle).
func (w *fitWindowWriter) cycle(c *FitCycle) {
	w.time(c.At)
	w.float(c.Rate)
	w.bool(c.RateKnown)
	w.float(c.EngineRate)
	w.bool(c.Latency)
	w.bool(c.Router != nil)
	if r := c.Router; r != nil {
		w.float(r.WindowSeconds)
		w.buckets(r.TTFTBuckets)
		w.float(r.TTFTSumRate)
		w.float(r.TTFTCountRate)
		w.buckets(r.TPOTBuckets)
		w.float(r.TPOTSumRate)
		w.float(r.TPOTCountRate)
		w.buckets(r.ProcessingBuckets)
	}
	m := &c.Mixture
	w.time(m.At)
	w.count(len(m.Ranks), m.Ranks == nil)
	for i := range m.Ranks {
		w.str(m.Ranks[i].Key)
		w.rank(&m.Ranks[i].MixtureRank)
	}
	for _, h := range [...]map[float64]float64{m.Computed, m.Prompt, m.Queue, m.PrefillTTFTHist, m.DecodeTTFTHist, m.RouterProcessingHist} {
		w.hist(h)
	}
	for _, bs := range [...][]domain.LatencyBucket{m.ComputedBuckets, m.PromptBuckets, m.QueueBuckets, m.RouterProcessingBuckets} {
		w.buckets(bs)
	}
	for _, v := range [...]float64{m.PrefillTTFT, m.DecodeTTFT, m.RouterProcessingMean, m.RouterRenderMean} {
		w.float(v)
	}
	w.uint(uint64(m.EvenWithinRows))
	w.bool(m.Aggregated)
	w.tokenRows(m.TokenRows)
	w.coordinatorParts(m.Coordinator)
	d := &c.Decode
	w.time(d.At)
	w.hist(d.Output)
	w.count(len(d.Groups), d.Groups == nil)
	for _, g := range d.Groups {
		w.float(g.Rate)
		w.float(g.TokenTime)
		w.float(g.Accepted)
		w.bool(g.AcceptedKnown)
	}
	w.float(d.MeanRunning)
	w.float(d.MostRunning)
	w.uint(uint64(d.RanksReported))
	w.buckets(d.EngineTPOT)
}

// errFitWindowShort is evidence that ends before what it says it holds.
var errFitWindowShort = errors.New("the fit window's evidence ends early")

// fitWindowReader reads what fitWindowWriter wrote.
type fitWindowReader struct {
	r     *bytes.Reader
	edges []float64
	strs  []string
	last  int64
	err   error
	// coordinator reads v2w3 (fitWindowMagicCoordinator).
	coordinator bool
}

func decodeFitWindow(raw []byte) ([]FitStep, []FitCycle, error) {
	coordinator := bytes.HasPrefix(raw, fitWindowMagicCoordinator)
	if !bytes.HasPrefix(raw, fitWindowMagic) && !coordinator {
		return nil, nil, errors.New("the fit window's evidence is not of this format")
	}
	r := &fitWindowReader{r: bytes.NewReader(raw[len(fitWindowMagic):]), coordinator: coordinator}
	n := r.length()
	for range n {
		var b [8]byte
		if _, err := io.ReadFull(r.r, b[:]); err != nil {
			return nil, nil, errFitWindowShort
		}
		r.edges = append(r.edges, math.Float64frombits(binary.LittleEndian.Uint64(b[:])))
	}
	n = r.length()
	for range n {
		l := r.length()
		if r.err != nil {
			break
		}
		b := make([]byte, l)
		if _, err := io.ReadFull(r.r, b); err != nil {
			return nil, nil, errFitWindowShort
		}
		r.strs = append(r.strs, string(b))
	}
	var steps []FitStep
	for range r.length() {
		if r.err != nil {
			break
		}
		steps = append(steps, r.step())
	}
	var cycles []FitCycle
	for range r.length() {
		if r.err != nil {
			break
		}
		cycles = append(cycles, r.cycle())
	}
	if r.err == nil && r.r.Len() != 0 {
		r.err = fmt.Errorf("the fit window's evidence has %d bytes past its end", r.r.Len())
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	return steps, cycles, nil
}

func (r *fitWindowReader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

func (r *fitWindowReader) uint() uint64 {
	if r.err != nil {
		return 0
	}
	v, err := binary.ReadUvarint(r.r)
	if err != nil {
		r.fail(errFitWindowShort)
	}
	return v
}

// length is a count, bounded by the bytes left: every element takes one at
// least.
func (r *fitWindowReader) length() int {
	v := r.uint()
	if v > uint64(r.r.Len()) {
		r.fail(errFitWindowShort)
		return 0
	}
	return int(v)
}

func (r *fitWindowReader) int() int64 {
	if r.err != nil {
		return 0
	}
	v, err := binary.ReadVarint(r.r)
	if err != nil {
		r.fail(errFitWindowShort)
	}
	return v
}

func (r *fitWindowReader) bool() bool {
	if r.err != nil {
		return false
	}
	b, err := r.r.ReadByte()
	if err != nil {
		r.fail(errFitWindowShort)
	}
	return b == 1
}

func (r *fitWindowReader) float() float64 {
	if r.err != nil {
		return 0
	}
	var b [8]byte
	if _, err := io.ReadFull(r.r, b[:]); err != nil {
		r.fail(errFitWindowShort)
		return 0
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(b[:]))
}

func (r *fitWindowReader) time() time.Time {
	if !r.bool() {
		return time.Time{}
	}
	r.last += r.int()
	return time.Unix(0, r.last).UTC()
}

func (r *fitWindowReader) edge() float64 {
	i := r.uint()
	if i >= uint64(len(r.edges)) {
		r.fail(fmt.Errorf("the fit window's evidence names edge %d of %d", i, len(r.edges)))
		return 0
	}
	return r.edges[i]
}

func (r *fitWindowReader) str() string {
	i := r.uint()
	if i >= uint64(len(r.strs)) {
		r.fail(fmt.Errorf("the fit window's evidence names string %d of %d", i, len(r.strs)))
		return ""
	}
	return r.strs[i]
}

// count reads what fitWindowWriter.count wrote: the length, and whether
// the slice or map is nil.
func (r *fitWindowReader) count() (int, bool) {
	v := r.uint()
	if v == 0 || r.err != nil {
		return 0, true
	}
	if v-1 > uint64(r.r.Len()) {
		r.fail(errFitWindowShort)
		return 0, true
	}
	return int(v - 1), false
}

func (r *fitWindowReader) hist() map[float64]float64 {
	n, isNil := r.count()
	if isNil {
		return nil
	}
	h := make(map[float64]float64, n)
	for range n {
		e := r.edge()
		h[e] = r.float()
	}
	return h
}

func (r *fitWindowReader) buckets() []domain.LatencyBucket {
	n, isNil := r.count()
	if isNil {
		return nil
	}
	out := make([]domain.LatencyBucket, n)
	for i := range out {
		out[i].UpperBound = r.edge()
		out[i].Rate = r.float()
	}
	return out
}

func (r *fitWindowReader) edgeList() []float64 {
	n, isNil := r.count()
	if isNil {
		return nil
	}
	out := make([]float64, n)
	for i := range out {
		out[i] = r.edge()
	}
	return out
}

func (r *fitWindowReader) floats() []float64 {
	n, isNil := r.count()
	if isNil {
		return nil
	}
	out := make([]float64, n)
	for i := range out {
		out[i] = r.float()
	}
	return out
}

func (r *fitWindowReader) rank() MixtureRank {
	return MixtureRank{Rate: r.float(), PrefillTime: r.float(), QueueTime: r.float(), TTFT: r.float(), Computed: r.float(),
		Prompt: r.float(), Frontend: r.float(), Render: r.float(), RenderRate: r.float()}
}

func (r *fitWindowReader) mixtureStep() MixtureStep {
	s := MixtureStep{At: r.time(), Rate: r.float()}
	if n, isNil := r.count(); !isNil {
		s.Ranks = make([]MixtureRank, n)
		for i := range s.Ranks {
			s.Ranks[i] = r.rank()
		}
	}
	s.Computed, s.Prompt, s.Queue = r.hist(), r.hist(), r.hist()
	s.PrefillTTFTHist, s.DecodeTTFTHist, s.RouterProcessingHist = r.hist(), r.hist(), r.hist()
	s.PrefillTTFT, s.DecodeTTFT, s.PromptMean, s.RouterMean, s.RouterP90 = r.float(), r.float(), r.float(), r.float(), r.float()
	s.RouterProcessingMean, s.RouterRenderMean = r.float(), r.float()
	s.Aggregated, s.Arrival, s.ArrivalKnown = r.bool(), r.float(), r.bool()
	s.TokenRows = r.tokenRows()
	s.Coordinator = r.coordinatorParts()
	return s
}

func (r *fitWindowReader) tokenRows() []TokenRow {
	n, isNil := r.count()
	if isNil {
		return nil
	}
	out := make([]TokenRow, n)
	for i := range out {
		out[i] = TokenRow{Rate: r.float(), Engine: r.float(), Uncached: r.float(), Device: r.float(), Host: r.float()}
	}
	return out
}

func (r *fitWindowReader) step() FitStep {
	s := FitStep{Start: r.time(), First: r.time(), At: r.time(), Cycles: int(r.uint()), MixtureSkip: MixtureSkip(r.uint())}
	if s.MixtureSkip == MixtureStepFitted {
		s.Mixture = r.mixtureStep()
		s.Even = int(r.uint())
	}
	s.Computed, s.Prompt = r.hist(), r.hist()
	if s.TPOTOK = r.bool(); s.TPOTOK {
		s.TPOT = TPOTDistStep{Mean: r.float(), Inv: r.float(), GroupCV2: r.float(), Edges: r.edgeList(), Counts: r.floats(),
			EngineEdges: r.edgeList(), EngineCum: r.floats()}
	}
	s.RateSum, s.RateN, s.MeanRunning = r.float(), int(r.uint()), r.float()
	s.AcceptedOK, s.Accepted = r.bool(), r.float()
	s.Output, s.GroupCV2, s.GroupN = r.hist(), r.float(), int(r.uint())
	if s.RouterTPOTOK = r.bool(); s.RouterTPOTOK {
		t := &s.RouterTPOT
		if n, isNil := r.count(); !isNil {
			t.Buckets = make([]HistogramBucket, n)
			for i := range t.Buckets {
				t.Buckets[i].UpperEdge = r.edge()
				t.Buckets[i].Count = r.float()
			}
		}
		t.Sum, t.Count, t.Fill, t.FillKnown, t.SumMeasured = r.float(), r.float(), r.float(), r.bool(), r.bool()
	}
	return s
}

func (r *fitWindowReader) cycle() FitCycle {
	c := FitCycle{At: r.time(), Rate: r.float(), RateKnown: r.bool(), EngineRate: r.float(), Latency: r.bool()}
	if r.bool() {
		c.Router = &domain.RouterLatency{WindowSeconds: r.float(), TTFTBuckets: r.buckets(), TTFTSumRate: r.float(),
			TTFTCountRate: r.float(), TPOTBuckets: r.buckets(), TPOTSumRate: r.float(), TPOTCountRate: r.float(),
			ProcessingBuckets: r.buckets()}
	}
	m := &c.Mixture
	m.At = r.time()
	if n, isNil := r.count(); !isNil {
		m.Ranks = make([]MixtureRankReading, n)
		for i := range m.Ranks {
			m.Ranks[i].Key = r.str()
			m.Ranks[i].MixtureRank = r.rank()
		}
	}
	m.Computed, m.Prompt, m.Queue = r.hist(), r.hist(), r.hist()
	m.PrefillTTFTHist, m.DecodeTTFTHist, m.RouterProcessingHist = r.hist(), r.hist(), r.hist()
	m.ComputedBuckets, m.PromptBuckets, m.QueueBuckets, m.RouterProcessingBuckets = r.buckets(), r.buckets(), r.buckets(), r.buckets()
	m.PrefillTTFT, m.DecodeTTFT, m.RouterProcessingMean, m.RouterRenderMean = r.float(), r.float(), r.float(), r.float()
	m.EvenWithinRows = int(r.uint())
	m.Aggregated = r.bool()
	m.TokenRows = r.tokenRows()
	m.Coordinator = r.coordinatorParts()
	d := &c.Decode
	d.At = r.time()
	d.Output = r.hist()
	if n, isNil := r.count(); !isNil {
		d.Groups = make([]DecodeGroup, n)
		for i := range d.Groups {
			d.Groups[i] = DecodeGroup{Rate: r.float(), TokenTime: r.float(), Accepted: r.float(), AcceptedKnown: r.bool()}
		}
	}
	d.MeanRunning, d.MostRunning, d.RanksReported = r.float(), r.float(), int(r.uint())
	d.EngineTPOT = r.buckets()
	return c
}
