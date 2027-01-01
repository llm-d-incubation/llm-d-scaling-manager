package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// runSelfCheck is the fail-fast startup check, run before the listener
// accepts connections. It touches at most a few chunks (2-3 files typically)
// and fails on the first problem.
func runSelfCheck(ctx context.Context, qs *queryState, logw io.Writer) error {
	// Pick a counter metric with samples (suffix _total or _count), and fall
	// back to any metric with samples for the stored-value check.
	counterName, counterChunk, err := pickMetricChunk(qs, func(name string) bool {
		return strings.HasSuffix(name, "_total") || strings.HasSuffix(name, "_count")
	})
	if err != nil {
		return err
	}
	isCounter := counterName != ""
	if counterChunk == nil {
		counterName, counterChunk, err = pickMetricChunk(qs, func(string) bool { return true })
		if err != nil {
			return err
		}
		if counterChunk == nil {
			return errors.New("self-check: no metric in the export has any sample")
		}
		fmt.Fprintf(logw, "export-prom: self-check: no counter metric found; stored-value check uses %s\n", counterName)
	}

	// (1) Stored value: an instant query at one sample's timestamp returns
	// exactly that stored value (labels and float64 bits).
	if err := checkStoredValue(ctx, qs, counterName, counterChunk); err != nil {
		return fmt.Errorf("self-check (stored value): %w", err)
	}
	fmt.Fprintf(logw, "export-prom: self-check: stored-value check ok (%s)\n", counterName)

	// (2) rate(...[5m]) over 10 minutes returns without error and finite.
	if isCounter {
		if err := checkRate(ctx, qs, counterName, counterChunk); err != nil {
			return fmt.Errorf("self-check (rate): %w", err)
		}
		fmt.Fprintf(logw, "export-prom: self-check: rate check ok (%s)\n", counterName)
	} else {
		fmt.Fprintln(logw, "export-prom: self-check: no counter metric; rate check skipped")
	}

	// (2b) Stored-value check on every metric group, on its first and last
	// chunk by measured extents.
	if err := checkAllGroupsStoredValues(ctx, qs, logw); err != nil {
		return err
	}

	// (3) histogram_quantile over one _bucket metric if the export has one.
	bucketName, bucketChunk, err := pickMetricChunk(qs, func(name string) bool {
		return strings.HasSuffix(name, "_bucket")
	})
	if err != nil {
		return err
	}
	if bucketChunk == nil {
		fmt.Fprintln(logw, "export-prom: self-check: no _bucket metric with samples; histogram check skipped")
		return nil
	}
	if err := checkHistogram(ctx, qs, bucketName, bucketChunk, logw); err != nil {
		return fmt.Errorf("self-check (histogram): %w", err)
	}
	fmt.Fprintf(logw, "export-prom: self-check: histogram check ok (%s)\n", bucketName)
	return nil
}

// pickMetricChunk finds the first metric matching accept that has a chunk
// with at least one sample, decoding at most one non-empty chunk per metric.
func pickMetricChunk(qs *queryState, accept func(string) bool) (string, *decodedChunk, error) {
	idx := qs.store.idx
	for _, name := range idx.names {
		if !accept(name) {
			continue
		}
		mi := idx.metrics[name]
		if mi == nil {
			continue
		}
		for _, ref := range mi.chunks {
			ch, err := qs.store.getChunk(mi, ref)
			if err != nil {
				return "", nil, fmt.Errorf("self-check: decoding %s: %w", ref.raw, err)
			}
			if chunkHasSamples(ch) {
				return name, ch, nil
			}
		}
	}
	return "", nil, nil
}

func chunkHasSamples(ch *decodedChunk) bool {
	for i := range ch.series {
		if ch.series[i].numSamples > 0 {
			return true
		}
	}
	return false
}

func chunkBounds(ch *decodedChunk) (minT, maxT int64, ok bool) {
	if !chunkHasSamples(ch) {
		return 0, 0, false
	}
	return ch.minT, ch.maxT, true
}

// firstSeriesSample reads the first sample of a compact XOR series.
func firstSeriesSample(cs *compactSeries) (sample, error) {
	ch, err := chunkenc.FromData(chunkenc.EncXOR, cs.data)
	if err != nil {
		return sample{}, err
	}
	it := ch.Iterator(nil)
	if it.Next() == chunkenc.ValNone {
		if err := it.Err(); err != nil {
			return sample{}, err
		}
		return sample{}, errors.New("empty XOR chunk")
	}
	t, v := it.At()
	return sample{T: t, V: v}, nil
}

// seriesSelector renders a PromQL selector for exactly one series: the
// metric name and every other label as an equality matcher.
func seriesSelector(name string, lset labels.Labels) string {
	var b strings.Builder
	b.WriteString(name)
	first := true
	for _, l := range lset {
		if l.Name == "__name__" {
			continue
		}
		if first {
			b.WriteByte('{')
			first = false
		} else {
			b.WriteByte(',')
		}
		b.WriteString(l.Name)
		b.WriteByte('=')
		b.WriteString(strconv.Quote(l.Value))
	}
	if !first {
		b.WriteByte('}')
	}
	return b.String()
}

func checkStoredValue(ctx context.Context, qs *queryState, name string, ch *decodedChunk) error {
	var (
		lset  labels.Labels
		smp   sample
		found bool
	)
	for i := range ch.series {
		if ch.series[i].numSamples > 0 {
			s, err := firstSeriesSample(&ch.series[i])
			if err != nil {
				return fmt.Errorf("chunk of %s: %w", name, err)
			}
			lset = ch.series[i].lset.lset
			smp = s
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("chunk of %s has no samples", name)
	}
	return verifyStoredValue(ctx, qs, name, lset, smp)
}

func verifyStoredValue(ctx context.Context, qs *queryState, name string, lset labels.Labels, smp sample) error {
	sel := seriesSelector(name, lset)
	ts := time.UnixMilli(smp.T)
	qry, err := qs.eng.NewInstantQuery(ctx, qs.store, promql.NewPrometheusQueryOpts(false, 0), sel, ts)
	if err != nil {
		return fmt.Errorf("instant query %s: %w", sel, err)
	}
	defer qry.Close()
	res := qry.Exec(ctx)
	if res.Err != nil {
		return fmt.Errorf("instant query %s at %s: %w", sel, ts.UTC().Format(time.RFC3339Nano), res.Err)
	}
	vec, ok := res.Value.(promql.Vector)
	if !ok {
		return fmt.Errorf("instant query %s returned %s, not a vector", sel, res.Value.Type())
	}
	if len(vec) != 1 {
		return fmt.Errorf("instant query %s at %s returned %d samples, want 1", sel, ts.UTC().Format(time.RFC3339Nano), len(vec))
	}
	got := vec[0]
	if labels.Compare(got.Metric, lset) != 0 {
		return fmt.Errorf("instant query %s returned labels %s, want %s", sel, got.Metric.String(), lset.String())
	}
	if got.T != smp.T {
		return fmt.Errorf("instant query %s at %s returned timestamp %d, want %d", sel, ts.UTC().Format(time.RFC3339Nano), got.T, smp.T)
	}
	if math.Float64bits(got.F) != math.Float64bits(smp.V) {
		// A later-wins conflict (within a file or across chunks) can
		// legitimately return another stored value; accept it only when it
		// equals the effective merged stored value.
		eff, found, err := effectiveStoredValue(ctx, qs, name, lset, smp.T)
		if err != nil {
			return err
		}
		if found && math.Float64bits(eff) == math.Float64bits(got.F) {
			return nil
		}
		return fmt.Errorf("instant query %s at %s returned value %v (bits %#x), want stored %v (bits %#x)",
			sel, ts.UTC().Format(time.RFC3339Nano), got.F, math.Float64bits(got.F), smp.V, math.Float64bits(smp.V))
	}
	return nil
}

// effectiveStoredValue computes the value the later-wins merge rule yields at
// ts for lset across all indexed chunks of name that cover it.
func effectiveStoredValue(ctx context.Context, qs *queryState, name string, lset labels.Labels, ts int64) (float64, bool, error) {
	mi := qs.store.idx.metrics[name]
	if mi == nil {
		return 0, false, nil
	}
	var (
		val   float64
		found bool
	)
	for i := range mi.chunks {
		ref := mi.chunks[i]
		if ref.samples == 0 || ref.minT > ts || ref.maxT < ts {
			continue
		}
		ch, err := qs.store.getChunk(mi, ref)
		if err != nil {
			return 0, false, err
		}
		for si := range ch.series {
			cs := &ch.series[si]
			if cs.numSamples == 0 || labels.Compare(cs.lset.lset, lset) != 0 {
				continue
			}
			xc, err := chunkenc.FromData(chunkenc.EncXOR, cs.data)
			if err != nil {
				return 0, false, err
			}
			it := xc.Iterator(nil)
			if it.Seek(ts) == chunkenc.ValNone {
				if err := it.Err(); err != nil {
					return 0, false, err
				}
				continue
			}
			if t, v := it.At(); t == ts {
				val, found = v, true
			}
		}
	}
	return val, found, nil
}

// checkAllGroupsStoredValues runs the stored-value check on every metric
// group, on its first and last chunk by measured extents (minT and maxT).
func checkAllGroupsStoredValues(ctx context.Context, qs *queryState, logw io.Writer) error {
	idx := qs.store.idx
	checked := 0
	for _, name := range idx.names {
		mi := idx.metrics[name]
		if mi == nil {
			continue
		}
		var first, last *chunkRef
		for i := range mi.chunks {
			ref := &mi.chunks[i]
			if ref.samples == 0 {
				continue
			}
			if first == nil || ref.minT < first.minT ||
				(ref.minT == first.minT && ref.startMs < first.startMs) {
				first = ref
			}
			if last == nil || ref.maxT > last.maxT ||
				(ref.maxT == last.maxT && ref.startMs > last.startMs) {
				last = ref
			}
		}
		if first == nil {
			continue
		}
		chFirst, err := qs.store.getChunk(mi, *first)
		if err != nil {
			return fmt.Errorf("self-check: decoding %s: %w", first.raw, err)
		}
		if err := checkStoredValueAtExtent(ctx, qs, name, chFirst, true); err != nil {
			return fmt.Errorf("self-check (stored value, first chunk %s of %s): %w", first.raw, name, err)
		}
		chLast := chFirst
		if last.raw != first.raw {
			chLast, err = qs.store.getChunk(mi, *last)
			if err != nil {
				return fmt.Errorf("self-check: decoding %s: %w", last.raw, err)
			}
		}
		if err := checkStoredValueAtExtent(ctx, qs, name, chLast, false); err != nil {
			return fmt.Errorf("self-check (stored value, last chunk %s of %s): %w", last.raw, name, err)
		}
		checked++
	}
	if logw != nil {
		fmt.Fprintf(logw, "export-prom: self-check: stored-value check ok for %d metric groups (first and last chunks)\n", checked)
	}
	return nil
}

func extremeSeriesSample(cs *compactSeries, wantMin bool) (sample, error) {
	ch, err := chunkenc.FromData(chunkenc.EncXOR, cs.data)
	if err != nil {
		return sample{}, err
	}
	it := ch.Iterator(nil)
	target := cs.maxT
	if wantMin {
		target = cs.minT
	}
	if it.Seek(target) == chunkenc.ValNone {
		if err := it.Err(); err != nil {
			return sample{}, err
		}
		return sample{}, errors.New("empty XOR chunk")
	}
	t, v := it.At()
	return sample{T: t, V: v}, nil
}

// checkStoredValueAtExtent checks a stored value at a chunk's measured minT
// (wantMin) or maxT.
func checkStoredValueAtExtent(ctx context.Context, qs *queryState, name string, ch *decodedChunk, wantMin bool) error {
	target := ch.maxT
	if wantMin {
		target = ch.minT
	}
	var (
		lset  labels.Labels
		smp   sample
		found bool
	)
	for i := range ch.series {
		cs := &ch.series[i]
		if cs.numSamples == 0 {
			continue
		}
		if (wantMin && cs.minT != target) || (!wantMin && cs.maxT != target) {
			continue
		}
		s, err := extremeSeriesSample(cs, wantMin)
		if err != nil {
			return fmt.Errorf("chunk of %s: %w", name, err)
		}
		// Keep the last matching series entry: later entries win duplicates.
		lset = cs.lset.lset
		smp = s
		found = true
	}
	if !found {
		return fmt.Errorf("chunk of %s has no sample at measured extent %d", name, target)
	}
	return verifyStoredValue(ctx, qs, name, lset, smp)
}

func rangeWindow(ch *decodedChunk) (start, end time.Time, err error) {
	minT, maxT, ok := chunkBounds(ch)
	if !ok {
		return time.Time{}, time.Time{}, errors.New("chunk has no samples")
	}
	endT := minT + int64((10 * time.Minute / time.Millisecond))
	if endT > maxT {
		endT = maxT
	}
	if endT <= minT {
		return time.Time{}, time.Time{}, errors.New("chunk has no sample span for a range query")
	}
	return time.UnixMilli(minT), time.UnixMilli(endT), nil
}

func checkRate(ctx context.Context, qs *queryState, name string, ch *decodedChunk) error {
	start, end, err := rangeWindow(ch)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	query := fmt.Sprintf("rate(%s[5m])", name)
	qry, err := qs.eng.NewRangeQuery(ctx, qs.store, promql.NewPrometheusQueryOpts(false, 0), query, start, end, 30*time.Second)
	if err != nil {
		return fmt.Errorf("%s: %w", query, err)
	}
	defer qry.Close()
	res := qry.Exec(ctx)
	if res.Err != nil {
		return fmt.Errorf("%s: %w", query, res.Err)
	}
	mat, ok := res.Value.(promql.Matrix)
	if !ok {
		return fmt.Errorf("%s returned %s, not a matrix", query, res.Value.Type())
	}
	values := 0
	for i := range mat {
		for _, p := range mat[i].Floats {
			values++
			if math.IsNaN(p.F) || math.IsInf(p.F, 0) {
				return fmt.Errorf("%s produced a non-finite value %v for series %s at %d", query, p.F, mat[i].Metric.String(), p.T)
			}
		}
	}
	if values == 0 {
		return fmt.Errorf("%s over %s..%s returned no values", query, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	}
	return nil
}

func checkHistogram(ctx context.Context, qs *queryState, name string, ch *decodedChunk, logw io.Writer) error {
	start, end, err := rangeWindow(ch)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	query := fmt.Sprintf("histogram_quantile(0.95, sum by (le) (rate(%s[5m])))", name)
	qry, err := qs.eng.NewRangeQuery(ctx, qs.store, promql.NewPrometheusQueryOpts(false, 0), query, start, end, 30*time.Second)
	if err != nil {
		return fmt.Errorf("%s: %w", query, err)
	}
	defer qry.Close()
	res := qry.Exec(ctx)
	if res.Err != nil {
		return fmt.Errorf("%s: %w", query, res.Err)
	}
	mat, ok := res.Value.(promql.Matrix)
	if !ok {
		return fmt.Errorf("%s returned %s, not a matrix", query, res.Value.Type())
	}
	values := 0
	for i := range mat {
		for _, p := range mat[i].Floats {
			values++
			if math.IsNaN(p.F) || math.IsInf(p.F, 0) {
				return fmt.Errorf("%s produced a non-finite value %v for series %s at %d", query, p.F, mat[i].Metric.String(), p.T)
			}
		}
	}
	if values == 0 {
		if logw != nil {
			fmt.Fprintf(logw, "export-prom: self-check: histogram check returned no values for %s; empty result is ok\n", name)
		}
		return nil
	}
	return nil
}
