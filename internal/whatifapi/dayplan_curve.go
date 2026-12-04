package whatifapi

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"sync"
	"time"
)

// errCurveMiss is a count a LimitCurve cannot give without pricing a fleet
// it has not priced (LimitCurve.Count).
var errCurveMiss = errors.New("the limit curve has not priced a fleet the search needs")

// ErrCurveMiss reports whether err is a LimitCurve count that needed a
// fleet the curve had not priced.
func ErrCurveMiss(err error) bool { return errors.Is(err, errCurveMiss) }

// bucketCapture is the one bucket's group a day plan's question stops at
// (DayPlanFit.Curve): the group, the bucket as far as it was built, and the
// rate the plan would have sized it for.
type bucketCapture struct {
	g    *dayGroup
	db   DayBucket
	rate float64
}

// LimitCurve is a day plan's sizing of one bucket held at that bucket's
// shape, with its rate left open: the group DayPlan sizes the bucket on
// (its probe, its refusals, decode's own limit by count, and the fleets'
// limits by counts as far as they were priced), so that the count at any
// rate is SmallestFleet's on those limits, the count DayPlan gives a bucket
// of that shape sized for that rate. Count prices nothing; Warm prices the
// fleets the searches at some rates need into a new curve. A curve is not
// changed once made, so Count may be called from any goroutine.
type LimitCurve struct {
	q *dayQuestion
	// g is the bucket's group, nil where the bucket is not sized whatever
	// the rate (Status).
	g *dayGroup
	// Status is the bucket's status where g is nil (too little data, no
	// data), "" otherwise.
	Status string
	// Flags are the bucket's flags as far as the group set them.
	Flags []string
	// Start is the bucket's aligned start; Cycles how many cycles its shape
	// was read from; PromptTokens and OutputTokens the shape priced, 0
	// where the window's.
	Start                      time.Time
	Cycles                     int
	PromptTokens, OutputTokens float64
	// warmed is the count at each rate the curve was priced at, by rate.
	warmed []warmedCount
}

// CurveCount is a LimitCurve's count at one rate.
type CurveCount struct {
	// Decode and Prefill are the fleet's counts, Prefill 0 where decode is
	// sized alone; at an unmet bucket, the bound.
	Decode, Prefill int
	// Status is the bucket's status at the rate: BucketSized, BucketUnmet,
	// BucketRefused, or the curve's own (LimitCurve.Status).
	Status string
	// Fallback says the fleet's limit is a fallback estimate (Figure.Estimate),
	// Band its band factor where it has one.
	Fallback bool
	Band     float64
}

// Curve is the limit curve of a bucket of samples, at their shape, on the
// fit: the bucket DayPlanFit.Bucket would size, up to its rate. samples
// are the cycles' own, oldest first; the bucket starts at the last one's
// aligned start. An aggregated fleet, priced at each bucket's own rate, has
// no curve.
func (f *DayPlanFit) Curve(ctx context.Context, samples []SeriesSample) (*LimitCurve, error) {
	if len(samples) == 0 {
		return nil, InputErrorf("no cycles to read a bucket's shape from")
	}
	e := *f.e
	e.series, e.latency = slices.Clone(samples), nil
	q, err := dayQuestionOf(&e, f.req)
	if err != nil {
		return nil, err
	}
	if q.agg != nil {
		return nil, InputErrorf("an aggregated fleet is priced at each bucket's own rate: it has no limit curve")
	}
	q.oneBucket = true
	c := &bucketCapture{}
	q.capture = c
	out, err := q.plan(ctx)
	if err != nil {
		return nil, err
	}
	lc := &LimitCurve{q: q, Cycles: len(samples), Start: samples[len(samples)-1].At.UTC().Truncate(q.step)}
	db := c.db
	if c.g == nil {
		if len(out.Buckets) != 1 {
			return nil, InputErrorf("read %d buckets of one", len(out.Buckets))
		}
		db = out.Buckets[0]
		lc.Status = db.Status
	}
	lc.g = c.g
	lc.Flags = slices.Clone(db.Flags)
	if c.g != nil {
		lc.Flags = appendNew(lc.Flags, c.g.flags...)
	}
	if p := db.Shape.PromptTokens; p != nil {
		lc.PromptTokens = *p
	}
	if o := db.Shape.OutputTokens; o != nil {
		lc.OutputTokens = *o
	}
	return lc, nil
}

// Count is the day plan's count at rate on the curve, pricing nothing. A
// search that needs a fleet the curve has not priced is read between the
// rates the curve was priced at, where their counts agree; otherwise it is
// an error ErrCurveMiss reports, with the count at the next rate priced up
// where there is one (Status "" where there is none).
func (c *LimitCurve) Count(ctx context.Context, rate float64) (CurveCount, error) {
	if c.g == nil {
		return CurveCount{Status: c.Status}, nil
	}
	g := *c.g
	z := *g.z
	z.cachedOnly = true
	g.z = &z
	n, err := c.table(&g, rate)
	if !ErrCurveMiss(err) {
		return n, err
	}
	// Off the fleets priced: between the rates priced, where their counts
	// agree; else the next rate's count up, with the miss.
	b, exact, ok := c.bracket(rate)
	switch {
	case ok && exact:
		return b, nil
	case ok:
		return b, err
	}
	return CurveCount{}, err
}

// table is the count at rate read off the limits the curve holds, the
// answer SmallestFleet gives where the limits rise with the counts, as the
// search takes them to: each role's count is the smallest whose limit
// reaches the rate with the one below it known not to (or 1), whatever
// counts the search would have probed on its way. A count it cannot place
// so is errCurveMiss.
func (c *LimitCurve) table(g *dayGroup, rate float64) (CurveCount, error) {
	q := c.q
	switch {
	case g.refused:
		return CurveCount{Status: BucketRefused}, nil
	case g.decodeOnly:
		d, ok, err := frontier(q.bound.Decode, func(d int) (bool, bool) {
			r, known := g.limits[d]
			return known && resultReaches(r, rate, false), known
		})
		switch {
		case err != nil:
			return CurveCount{}, err
		case !ok:
			return CurveCount{Decode: q.bound.Decode, Status: BucketUnmet}, nil
		}
		return countOf(FleetCounts{Decode: d}, figureOf(g.limits[d], unitRate, false)), nil
	}
	z := g.z
	z.rate = rate
	held := func(test func(sizeEval) bool) func(FleetCounts) (bool, bool) {
		return func(n FleetCounts) (bool, bool) {
			v, known := z.seen[n]
			return known && test(v), known
		}
	}
	decode, fleet := held(z.decodeMeets), held(z.meets)
	maxP, maxD := z.bound.Prefill, z.bound.Decode
	d0, ok, err := frontier(maxD, func(d int) (bool, bool) { return decode(FleetCounts{Prefill: 1, Decode: d}) })
	switch {
	case err != nil:
		return CurveCount{}, err
	case !ok:
		return CurveCount{Decode: maxD, Prefill: maxP, Status: BucketUnmet}, nil
	}
	cost, _ := z.cost()
	var n FleetCounts
	found, pMax := false, maxP
	for d := d0; d <= maxD; d++ {
		if found && !cheaper(FleetCounts{Prefill: 1, Decode: d}, n, cost) {
			break
		}
		p, ok, err := frontier(pMax, func(p int) (bool, bool) { return fleet(FleetCounts{Prefill: p, Decode: d}) })
		if err != nil {
			return CurveCount{}, err
		}
		if !ok {
			continue
		}
		if x := (FleetCounts{Prefill: p, Decode: d}); !found || cheaper(x, n, cost) {
			n, found = x, true
		}
		if p == 1 {
			break
		}
		pMax = p
	}
	if !found {
		return CurveCount{Decode: maxD, Prefill: maxP, Status: BucketUnmet}, nil
	}
	return countOf(n, figureOf(z.seen[n].fleet, unitRate, false)), nil
}

// frontier is the smallest n in [1, hi] that holds, read off the counts
// known (held reports whether n holds and whether it is known): the
// smallest known n that holds, where n-1 is known not to or n is 1. false
// where hi is known not to hold. Any other reading is errCurveMiss.
func frontier(hi int, held func(int) (holds, known bool)) (int, bool, error) {
	for n := 1; n <= hi; n++ {
		h, known := held(n)
		if !known || !h {
			continue
		}
		if n == 1 {
			return 1, true, nil
		}
		if h, known := held(n - 1); known && !h {
			return n, true, nil
		}
		return 0, false, errCurveMiss
	}
	if h, known := held(hi); known && !h {
		return 0, false, nil
	}
	return 0, false, errCurveMiss
}

// Warm is a new curve with the fleets the counts at rates need priced, and
// this one's kept: c is not changed. Priced is how many fleets it holds.
func (c *LimitCurve) Warm(ctx context.Context, rates []float64) (*LimitCurve, error) {
	out := *c
	if c.g == nil {
		return &out, nil
	}
	g := *c.g
	z := *g.z
	z.seen, z.plain, g.limits = maps.Clone(z.seen), maps.Clone(z.plain), maps.Clone(g.limits)
	z.cachedOnly = false
	g.z = &z
	out.warmed = slices.Clone(c.warmed)
	// Each rate's search runs at once over the caches, shared through a
	// memo: a fleet's limits do not depend on the rate, so the caches and
	// the counts are those of one search after another.
	z.memo = newSharedMemo()
	counts := make([]CurveCount, len(rates))
	errs := make([]error, len(rates))
	var wg sync.WaitGroup
	for i, r := range rates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gi, zi := g, z
			gi.z = &zi
			counts[i], errs[i] = c.count(ctx, &gi, r)
		}()
	}
	wg.Wait()
	z.memo = nil
	for i, r := range rates {
		if errs[i] != nil {
			return nil, errs[i]
		}
		out.warmed = append(out.warmed, warmedCount{rate: r, n: counts[i]})
	}
	slices.SortStableFunc(out.warmed, func(a, b warmedCount) int { return cmp.Compare(a.rate, b.rate) })
	out.g = &g
	return &out, nil
}

// warmedCount is the count the search gave at one rate a curve was priced
// at.
type warmedCount struct {
	rate float64
	n    CurveCount
}

// bracket is the count at rate between the two rates priced around it:
// theirs where they agree (the count rises with the rate, so it is theirs
// between them), else the higher rate's, which asks no fewer. Above every
// rate priced, the highest one's counts scaled up by the rate over it, as
// a limit that grows with the count in proportion would need them; ok
// false where none was priced.
func (c *LimitCurve) bracket(rate float64) (n CurveCount, exact, ok bool) {
	i, _ := slices.BinarySearchFunc(c.warmed, rate, func(w warmedCount, r float64) int { return cmp.Compare(w.rate, r) })
	if i == len(c.warmed) {
		if i == 0 || c.warmed[i-1].n.Status != BucketSized || !(c.warmed[i-1].rate > 0) {
			return CurveCount{}, false, false
		}
		top := c.warmed[i-1]
		f := rate / top.rate
		n = top.n
		n.Decode = int(math.Ceil(float64(n.Decode) * f))
		if n.Prefill > 0 {
			n.Prefill = int(math.Ceil(float64(n.Prefill) * f))
		}
		return n, false, true
	}
	hi := c.warmed[i].n
	if i > 0 {
		lo := c.warmed[i-1].n
		return hi, lo.Decode == hi.Decode && lo.Prefill == hi.Prefill && lo.Status == hi.Status, true
	}
	return hi, c.warmed[i].rate == rate, true
}

// Priced is how many fleets and decode limits the curve holds.
func (c *LimitCurve) Priced() int {
	if c.g == nil {
		return 0
	}
	return len(c.g.z.seen) + len(c.g.z.plain) + len(c.g.limits)
}

// count is the day plan's count at rate on g, as sizeBucket sizes it; the
// fleet a fleet's count was not met by is the bound.
func (c *LimitCurve) count(ctx context.Context, g *dayGroup, rate float64) (CurveCount, error) {
	q := c.q
	switch {
	case g.refused:
		return CurveCount{Status: BucketRefused}, nil
	case g.decodeOnly:
		d, ok, err := smallest(1, q.bound.Decode, func(d int) (bool, error) {
			r, err := q.decodeLimit(ctx, g, d)
			return err == nil && resultReaches(r, rate, false), err
		})
		if err != nil {
			return CurveCount{}, err
		}
		if !ok {
			return CurveCount{Decode: q.bound.Decode, Status: BucketUnmet}, nil
		}
		return countOf(FleetCounts{Decode: d}, figureOf(g.z.memo.readLimit(g.limits, d), unitRate, false)), nil
	}
	z := g.z
	z.rate = rate
	cost, _ := z.cost()
	n, unmet, err := SmallestFleet(z.bound, cost, func(n FleetCounts) (bool, error) {
		v, err := z.atDecode(ctx, n)
		return err == nil && z.decodeMeets(v), err
	}, func(n FleetCounts) (bool, error) {
		v, err := z.at(ctx, n)
		return err == nil && z.meets(v), err
	})
	switch {
	case err != nil:
		return CurveCount{}, err
	case unmet != "":
		return CurveCount{Decode: z.bound.Decode, Prefill: z.bound.Prefill, Status: BucketUnmet}, nil
	}
	return countOf(n, figureOf(z.memo.readEval(z.seen, n).fleet, unitRate, false)), nil
}

// countOf is the sized count n on its limit lim.
func countOf(n FleetCounts, lim Figure) CurveCount {
	out := CurveCount{Decode: n.Decode, Prefill: n.Prefill, Status: BucketSized}
	if e := lim.Estimate; e != nil {
		out.Fallback = true
		if e.Band != nil {
			out.Band = e.Band.Factor
		}
	}
	return out
}
