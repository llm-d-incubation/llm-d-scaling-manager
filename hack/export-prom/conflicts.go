package main

import (
	"fmt"
	"math"
	"sort"

	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// compactChunk is one measured file's compact samples, kept only for the
// cross-chunk overlap window (bounded memory: at most the chunks whose
// measured ranges overlap the current one).
type compactChunk struct {
	ref        chunkRef
	byKey      map[string][]compactSeries
	minT, maxT int64
	hasSamples bool
}

func newCompactChunk(ref chunkRef, series []compactSeries, hasSamples bool, minT, maxT int64) *compactChunk {
	c := &compactChunk{ref: ref, minT: minT, maxT: maxT, hasSamples: hasSamples}
	if hasSamples {
		c.byKey = make(map[string][]compactSeries, len(series))
		for i := range series {
			s := series[i]
			if s.numSamples == 0 {
				continue
			}
			key := s.lset.key
			c.byKey[key] = append(c.byKey[key], s)
		}
	}
	return c
}

func firstInRange(it chunkenc.Iterator, from, to int64) (int64, float64, bool) {
	if it.Seek(from) == chunkenc.ValNone {
		return 0, 0, false
	}
	t, v := it.At()
	if t > to {
		return 0, 0, false
	}
	return t, v, true
}

func nextInRange(it chunkenc.Iterator, to int64) (int64, float64, bool) {
	if it.Next() == chunkenc.ValNone {
		return 0, 0, false
	}
	t, v := it.At()
	if t > to {
		return 0, 0, false
	}
	return t, v, true
}

// compareCompactSeries compares the overlapping timestamps of two compact
// series bit-for-bit within [from, to], counting identical values and
// reporting conflicting ones (later chunk wins, the converter's rule).
func compareCompactSeries(a, b compactSeries, aFile, bFile, key string, from, to int64,
	identical *int64, conflict *diagGroup) error {
	ca, err := chunkenc.FromData(chunkenc.EncXOR, a.data)
	if err != nil {
		return err
	}
	cb, err := chunkenc.FromData(chunkenc.EncXOR, b.data)
	if err != nil {
		return err
	}
	ia := ca.Iterator(nil)
	ib := cb.Iterator(nil)
	at, av, aok := firstInRange(ia, from, to)
	bt, bv, bok := firstInRange(ib, from, to)
	for aok && bok {
		switch {
		case at < bt:
			at, av, aok = nextInRange(ia, to)
		case bt < at:
			bt, bv, bok = nextInRange(ib, to)
		default:
			if math.Float64bits(av) == math.Float64bits(bv) {
				*identical++
			} else {
				conflict.observe(1, "%s and %s: series %s at %d ms: value %s vs %s (later chunk wins)",
					aFile, bFile, key, at, formatValueBits(av), formatValueBits(bv))
			}
			at, av, aok = nextInRange(ia, to)
			bt, bv, bok = nextInRange(ib, to)
		}
	}
	if err := ia.Err(); err != nil {
		return err
	}
	return ib.Err()
}

func compareCompactChunks(a, b *compactChunk, identical *int64, conflict *diagGroup) error {
	from := a.minT
	if b.minT > from {
		from = b.minT
	}
	to := a.maxT
	if b.maxT < to {
		to = b.maxT
	}
	if from > to {
		return nil
	}
	// Iterate over the smaller key map.
	outer, inner := a.byKey, b.byKey
	if len(b.byKey) < len(a.byKey) {
		outer, inner = b.byKey, a.byKey
	}
	for key, outerSeries := range outer {
		innerSeries := inner[key]
		if len(innerSeries) == 0 {
			continue
		}
		aSeries, bSeries := outerSeries, innerSeries
		if len(b.byKey) < len(a.byKey) {
			aSeries, bSeries = innerSeries, outerSeries
		}
		for i := range aSeries {
			for j := range bSeries {
				if err := compareCompactSeries(aSeries[i], bSeries[j], a.ref.raw, b.ref.raw, key, from, to,
					identical, conflict); err != nil {
					return fmt.Errorf("%s / %s: %w", a.ref.raw, b.ref.raw, err)
				}
			}
		}
	}
	return nil
}

// processWindow compares a new chunk with the previous chunks whose measured
// ranges overlap it, dropping predecessors whose maxT is before the new
// chunk's minT. If a later chunk arrives with a minT at or before an already
// dropped predecessor's maxT, the group is marked orderViolation so it is
// compared again in true measured minT order.
func processWindow(window *[]*compactChunk, droppedMaxMaxT *int64, orderViolation *bool,
	identical *int64, conflict *diagGroup, c *compactChunk) error {
	if !c.hasSamples {
		return nil
	}
	if c.minT <= *droppedMaxMaxT {
		*orderViolation = true
	}
	keep := (*window)[:0]
	for _, p := range *window {
		if c.minT > p.maxT {
			if p.maxT > *droppedMaxMaxT {
				*droppedMaxMaxT = p.maxT
			}
			continue
		}
		keep = append(keep, p)
	}
	*window = keep
	for _, p := range *window {
		if p.minT > c.maxT || p.maxT < c.minT {
			continue
		}
		if err := compareCompactChunks(p, c, identical, conflict); err != nil {
			return err
		}
	}
	*window = append(*window, c)
	return nil
}

// compareGroupChunks re-reads a group's chunks in true measured minT order
// and compares overlapping chunks; used only when file-name start order was
// not measured minT order.
func compareGroupChunks(src exportSource, chunks []chunkRef) (int64, diagGroup, error) {
	var sorted []chunkRef
	for _, ref := range chunks {
		if ref.samples > 0 {
			sorted = append(sorted, ref)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].minT != sorted[j].minT {
			return sorted[i].minT < sorted[j].minT
		}
		if sorted[i].startMs != sorted[j].startMs {
			return sorted[i].startMs < sorted[j].startMs
		}
		return sorted[i].raw < sorted[j].raw
	})
	var (
		window         []*compactChunk
		droppedMaxMaxT int64 = -1 << 62
		orderViolation bool
		identical      int64
		conflict       diagGroup
	)
	for _, ref := range sorted {
		res, err := scanIndexFile(src, ref.raw)
		if err != nil {
			return 0, diagGroup{}, fmt.Errorf("%s: %w", ref.raw, err)
		}
		c := newCompactChunk(ref, res.series, res.hasSamples, res.minT, res.maxT)
		if err := processWindow(&window, &droppedMaxMaxT, &orderViolation, &identical, &conflict, c); err != nil {
			return 0, diagGroup{}, err
		}
	}
	return identical, conflict, nil
}
