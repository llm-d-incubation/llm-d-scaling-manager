package itl

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
)

// The line by running sequences: ITL per accepted token = A_n*n + B, n the
// sequences a replica runs (issue llm-d-incubation/llm-d-scaling-manager#512,
// and the sequence axis of the expert review's item B3).
//
// The line by fill, ITL = A*k + B, needs readings that span the fill band
// (DefaultMinObservableK to DefaultMaxObservableK). An engine whose cache
// never fills there never fits one: multi-head latent attention holds a
// fraction of the KV a token, a batch cap may bind before the KV does, and a
// small model on a large GPU leaves most of the cache empty. Its step time
// still moves with the sequences it runs, and n carries the load signal.
//
// SequenceReadings keeps a variant's steady readings, and Fit groups them by
// one doubling of n (the groups BelowBandByCount reads) and draws the line
// through each group's mean n and mean ITL: means, not a low percentile, as
// the line prices a mean TPOT. Fit also reads the moments the collinearity
// check reads (SequenceLine.VIF): where fill and sequences move together, as
// they do at one request shape, no reading tells the two axes apart. The
// owner ages the readings out (Prune), as the line by fill's window is.
//
// A reading may carry the prefill tokens the replica computed a second, for
// an aggregated pod (one that serves both roles): its decode steps share the
// GPU with the prompts it prefills, so its ITL is the decode step's stretched
// by 1/(1 - rho), rho = R_p*b the prefill share, R_p the prefill tokens a
// second and b the seconds a prefill token costs at low load. Fit reads b
// from the readings of the fewest sequences, and fits a second line through
// the group means with the share taken out (SequenceLine.Deflated).

// The thresholds of the line by sequences. None is measured: they are first
// choices, named so a measurement can move them (#512's).
const (
	// SequenceLineMinGroups is how many groups of one doubling of n, each
	// of BelowBandMinReadings readings or more, the fit needs.
	SequenceLineMinGroups = 3
	// SequenceLineMinSpread is how far apart, as a ratio, the largest and
	// the smallest group's mean n must be: two doublings.
	SequenceLineMinSpread = 4.0
	// SequenceLineMaxVIF is the variance inflation factor of fill and
	// sequences, 1/(1 - r^2) over the readings, at or above which the two
	// are taken as collinear: the usual rule of thumb of 10 (r about 0.95).
	SequenceLineMaxVIF = 10.0
	// SequenceLineMaxPrefillShare is the most prefill share rho a reading
	// may carry and still be deflated: past it 1/(1 - rho) amplifies b's
	// error more than tenfold, and the reading is left out of the deflated
	// line.
	SequenceLineMaxPrefillShare = 0.9
)

// SequenceReading is one steady reading of a replica on the sequence axis.
type SequenceReading struct {
	// Sequences is n, the sequences the replica ran over the reading's
	// window; Fill its KV fill k, as the line by fill reads it; ITLSec the
	// ITL per accepted token.
	Sequences, Fill, ITLSec float64
	// PrefillTokenRate is R_p, the prompt tokens the replica computed a
	// second, and PrefillSecPerToken the engine's mean prefill time of a
	// request over the prompt tokens it computed, 0 where not read.
	// PrefillRead says R_p was read (it may be 0).
	PrefillTokenRate, PrefillSecPerToken float64
	PrefillRead                          bool
	// At is when the reading was read: Prune ages it out by it.
	At time.Time
}

// SequenceReadings keeps a variant's steady readings, oldest first. The zero
// value is empty and ready to use. Not safe for concurrent use.
type SequenceReadings struct {
	readings []SequenceReading
}

// sequenceSums is the readings as Fit reads them: each group of one
// doubling of n as sums, and the moments over every reading for the VIF and
// each axis's R^2.
type sequenceSums struct {
	groups                          map[int]*sequenceGroup
	count                           int
	sk, sn, st, skk, snn, stt       float64
	skn, skt, snt, minFill, maxFill float64
}

// sequenceGroup is one doubling of n's readings, as sums.
type sequenceGroup struct {
	readings int
	n, itl   float64
	// p1 sums each reading's pi1 (SingleStepFraction at its sequences, at
	// least one): the group's pi1 for the single-sequence share's refit
	// (SequenceLine.StepMoments).
	p1 float64
	// shared counts the readings with R_p read, and itlR sums ITL*R_p over
	// them: the deflated mean is (itl - b*itlR)/readings where every
	// reading of the group read R_p.
	shared int
	itlR   float64
	// costs is the per-token prefill costs read.
	costs []float64
}

// Note keeps r: a reading with no positive, finite n or ITL is dropped.
// Readings are noted in the order they were read.
func (s *SequenceReadings) Note(r SequenceReading) {
	n, t, k := r.Sequences, r.ITLSec, r.Fill
	if !finitePositive(n) || !finitePositive(t) || math.IsNaN(k) || math.IsInf(k, 0) || k < 0 {
		return
	}
	s.readings = append(s.readings, r)
}

// Prune drops the readings read more than maxAge before now, as
// Window.Prune ages the line by fill's: so a step late in a recording is
// priced on the shapes the fleet served last, not on every reading since
// the start.
func (s *SequenceReadings) Prune(now time.Time, maxAge time.Duration) {
	cutoff := now.Add(-maxAge)
	i := 0
	for i < len(s.readings) && s.readings[i].At.Before(cutoff) {
		i++
	}
	if i > 0 {
		s.readings = slices.Clone(s.readings[i:])
	}
}

// Len is how many readings are kept.
func (s *SequenceReadings) Len() int { return len(s.readings) }

// sums is the readings kept, summed in the order they were read.
func (s *SequenceReadings) sums() *sequenceSums {
	sm := &sequenceSums{groups: map[int]*sequenceGroup{}}
	for _, r := range s.readings {
		sm.add(r)
	}
	return sm
}

// add sums one reading Note kept.
func (s *sequenceSums) add(r SequenceReading) {
	n, t, k := r.Sequences, r.ITLSec, r.Fill
	g := int(math.Floor(math.Log2(n)))
	if s.groups[g] == nil {
		s.groups[g] = &sequenceGroup{}
	}
	gr := s.groups[g]
	gr.readings++
	gr.n += n
	gr.itl += t
	gr.p1 += SingleStepFraction(max(n, 1))
	if r.PrefillRead && r.PrefillTokenRate >= 0 && !math.IsInf(r.PrefillTokenRate, 0) {
		gr.shared++
		gr.itlR += t * r.PrefillTokenRate
	}
	if finitePositive(r.PrefillSecPerToken) {
		gr.costs = append(gr.costs, r.PrefillSecPerToken)
	}
	if s.count == 0 || k < s.minFill {
		s.minFill = k
	}
	if s.count == 0 || k > s.maxFill {
		s.maxFill = k
	}
	s.count++
	s.sk += k
	s.sn += n
	s.st += t
	s.skk += k * k
	s.snn += n * n
	s.stt += t * t
	s.skn += k * n
	s.skt += k * t
	s.snt += n * t
}

// SequenceLine is a variant's line by its running sequences.
type SequenceLine struct {
	// Line is ITL per token = A*n + B, n the sequences a replica runs; the
	// zero Model where it is not identified.
	Line Model
	// Groups is how many groups of one doubling of n the fit read, Readings
	// the readings in them, and FromSequences and ToSequences the smallest
	// and the largest group's mean n.
	Groups, Readings           int
	FromSequences, ToSequences float64
	// RowWeighted says each group's mean was weighted by its readings
	// (SequenceReadings.Fit's rowWeighted).
	RowWeighted bool
	// Why is why Line is not identified, "" where it is.
	Why string
	// VIF is 1/(1 - r^2), r the correlation of fill and sequences over every
	// reading kept: 1 where they move apart, +Inf where one is a multiple of
	// the other; 0 with fewer than three readings or one axis constant.
	// R2Fill and R2Sequences are the share of the ITL's variance over those
	// readings each axis alone explains.
	VIF, R2Fill, R2Sequences float64
	// FillFrom and FillTo are the least and the highest fill read.
	FillFrom, FillTo float64
	// PrefillSecPerToken is b, the median per-token prefill cost of the
	// group of the fewest sequences that read one (BelowBandMinReadings or
	// more), 0 with none. Deflated is the line through the group means with
	// the prefill share taken out, ITL*(1 - R_p*b), over the groups whose
	// every reading read R_p and none a share of SequenceLineMaxPrefillShare
	// or more on average; the zero Model where that is not identified, and
	// DeflatedWhy says why.
	PrefillSecPerToken float64
	Deflated           Model
	DeflatedWhy        string
	// StepMoments and DeflatedStepMoments are what Line and Deflated were
	// fitted on, each group mean at its readings' mean pi1 and weighed as
	// the fit weighed it: LineAt and DeflatedAt fit them again at a known
	// single-sequence share. Zero where the line is not identified.
	StepMoments, DeflatedStepMoments StepMoments
}

// LineAt is Line fitted with the single-sequence share eps known
// (StepMoments.LineAt): B is then the batched intercept, as the price
// B (1 - eps pi1(n)) + A n reads it. Line itself where eps is 0.
func (l SequenceLine) LineAt(eps float64) Model { return l.StepMoments.LineAt(l.Line, eps) }

// DeflatedAt is Deflated fitted with the single-sequence share eps known, as
// LineAt.
func (l SequenceLine) DeflatedAt(eps float64) Model {
	return l.DeflatedStepMoments.LineAt(l.Deflated, eps)
}

// Identified reports whether the line prices.
func (l SequenceLine) Identified() bool { return l.Why == "" && ValidModel(l.Line.A, l.Line.B) }

// DeflatedIdentified reports whether the deflated line prices.
func (l SequenceLine) DeflatedIdentified() bool {
	return l.DeflatedWhy == "" && l.PrefillSecPerToken > 0 && ValidModel(l.Deflated.A, l.Deflated.B)
}

// Collinear reports fill and sequences moving together over the readings:
// a VIF at or above SequenceLineMaxVIF, where no reading tells the two
// axes apart.
func (l SequenceLine) Collinear() bool { return l.VIF >= SequenceLineMaxVIF }

// Fit is the line by sequences from every reading kept. rowWeighted weights
// each group's mean by the readings in it when Fit draws the line (and the
// deflated line) through the means: the line through every reading's group
// mean, where a sparse end group otherwise pulls the line as hard as the
// busy centre (saturation.SwitchITLLineRowWeighted; FitWeighted). Without
// it every group weighs one, as before.
func (s *SequenceReadings) Fit(rowWeighted bool) SequenceLine {
	sm := s.sums()
	var out SequenceLine
	out.FillFrom, out.FillTo = sm.minFill, sm.maxFill
	out.VIF, out.R2Fill, out.R2Sequences = sm.collinearity()
	var pts []Observation
	var counts, p1s []float64
	keys := slices.Sorted(maps.Keys(sm.groups))
	for _, g := range keys {
		gr := sm.groups[g]
		if gr.readings < BelowBandMinReadings {
			continue
		}
		pts = append(pts, Observation{K: gr.n / float64(gr.readings), ITLSec: gr.itl / float64(gr.readings)})
		counts = append(counts, float64(gr.readings))
		p1s = append(p1s, gr.p1/float64(gr.readings))
		out.Readings += gr.readings
	}
	out.RowWeighted = rowWeighted
	out.Groups = len(pts)
	if len(pts) > 0 {
		out.FromSequences, out.ToSequences = pts[0].K, pts[len(pts)-1].K
	}
	switch {
	case len(pts) < SequenceLineMinGroups:
		out.Why = fmt.Sprintf("its steady readings fill %d groups of one doubling of the running sequences with %d or more readings, "+
			"%d needed", len(pts), BelowBandMinReadings, SequenceLineMinGroups)
		return out
	case out.ToSequences < SequenceLineMinSpread*out.FromSequences:
		out.Why = fmt.Sprintf("its readings span %.3g to %.3g running sequences a pod, under %gx", out.FromSequences, out.ToSequences, SequenceLineMinSpread)
		return out
	}
	m, ok := fitMeans(pts, counts, rowWeighted)
	if !ok {
		out.Why = fmt.Sprintf("the ITL does not rise with the running sequences over %.3g to %.3g a pod", out.FromSequences, out.ToSequences)
		return out
	}
	out.Line = m
	out.StepMoments = meansMoments(pts, counts, p1s, rowWeighted)
	out.PrefillSecPerToken, out.Deflated, out.DeflatedStepMoments, out.DeflatedWhy = sm.deflated(keys, rowWeighted)
	return out
}

// meansMoments is the StepMoments of the group means pts at their mean pi1
// p1s, each weighing its readings, counts, where rowWeighted, and one
// without, as fitMeans weighs them.
func meansMoments(pts []Observation, counts, p1s []float64, rowWeighted bool) StepMoments {
	var m StepMoments
	for i, p := range pts {
		w := 1.0
		if rowWeighted {
			w = counts[i]
		}
		m.add(p.K, p1s[i], p.ITLSec, w)
	}
	return m
}

// deflated is b and the line through the group means with the prefill share
// taken out, and the moments it was fitted on.
func (s *sequenceSums) deflated(keys []int, rowWeighted bool) (float64, Model, StepMoments, string) {
	var b float64
	for _, g := range keys {
		gr := s.groups[g]
		if gr.readings >= BelowBandMinReadings && len(gr.costs) >= BelowBandMinReadings {
			b = median(gr.costs)
			break
		}
	}
	if !(b > 0) {
		return 0, Model{}, StepMoments{}, fmt.Sprintf("no group of one doubling of the running sequences read %d or more prefill costs a token", BelowBandMinReadings)
	}
	var pts []Observation
	var counts, p1s []float64
	for _, g := range keys {
		gr := s.groups[g]
		if gr.readings < BelowBandMinReadings {
			continue
		}
		if gr.shared < gr.readings {
			return b, Model{}, StepMoments{}, fmt.Sprintf("%d of %d readings at %.3g running sequences a pod read no prefill token rate",
				gr.readings-gr.shared, gr.readings, gr.n/float64(gr.readings))
		}
		mean := gr.itl / float64(gr.readings)
		d := (gr.itl - b*gr.itlR) / float64(gr.readings)
		if !(d > (1-SequenceLineMaxPrefillShare)*mean) {
			return b, Model{}, StepMoments{}, fmt.Sprintf("the prefill share at %.3g running sequences a pod is %.2f, at or above %.2f",
				gr.n/float64(gr.readings), 1-d/mean, SequenceLineMaxPrefillShare)
		}
		pts = append(pts, Observation{K: gr.n / float64(gr.readings), ITLSec: d})
		counts = append(counts, float64(gr.readings))
		p1s = append(p1s, gr.p1/float64(gr.readings))
	}
	m, ok := fitMeans(pts, counts, rowWeighted)
	if !ok {
		return b, Model{}, StepMoments{}, "the ITL with the prefill share taken out does not rise with the running sequences"
	}
	return b, m, meansMoments(pts, counts, p1s, rowWeighted), ""
}

// fitMeans is the line through the group means pts, each weighted by its
// readings, counts, where rowWeighted, and every one weighing one without.
func fitMeans(pts []Observation, counts []float64, rowWeighted bool) (Model, bool) {
	if rowWeighted {
		return FitWeighted(pts, counts)
	}
	return Fit(pts)
}

// collinearity is the VIF of fill and sequences and each axis's R^2 over
// the readings summed.
func (s *sequenceSums) collinearity() (vif, r2Fill, r2Seq float64) {
	if s.count < 3 {
		return 0, 0, 0
	}
	c := float64(s.count)
	vk := s.skk - s.sk*s.sk/c
	vn := s.snn - s.sn*s.sn/c
	vt := s.stt - s.st*s.st/c
	if !(vk > 0) || !(vn > 0) {
		return 0, 0, 0
	}
	ckn := s.skn - s.sk*s.sn/c
	r2 := ckn * ckn / (vk * vn)
	switch {
	case r2 >= 1:
		vif = math.Inf(1)
	default:
		vif = 1 / (1 - r2)
	}
	if vt > 0 {
		ckt := s.skt - s.sk*s.st/c
		cnt := s.snt - s.sn*s.st/c
		r2Fill = min(ckt*ckt/(vk*vt), 1)
		r2Seq = min(cnt*cnt/(vn*vt), 1)
	}
	return vif, r2Fill, r2Seq
}

// finitePositive reports x > 0 and finite.
func finitePositive(x float64) bool { return x > 0 && !math.IsInf(x, 0) }

// median is the median of xs, which must not be empty; xs is not changed.
func median(xs []float64) float64 {
	s := slices.Sorted(slices.Values(xs))
	if n := len(s); n%2 == 1 {
		return s[n/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}
