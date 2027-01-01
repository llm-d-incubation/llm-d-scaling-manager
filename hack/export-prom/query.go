package main

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/annotations"
)

// queryState holds the shared PromQL engine and the export store.
type queryState struct {
	eng   *promql.Engine
	store *exportStore
	slice time.Duration
}

// newQueryState creates the engine with the Prometheus 2.54.1 server defaults
// (cmd/prometheus/main.go:463-474, 630, 771-784; config/config.go:148):
// MaxSamples 50,000,000, Timeout 2m, NoStepSubqueryIntervalFn 1m,
// EnableAtModifier and EnableNegativeOffset true, per-step stats off.
func newQueryState(store *exportStore, lookback, slice time.Duration) *queryState {
	opts := promql.EngineOpts{
		Logger:                   log.NewNopLogger(),
		MaxSamples:               50000000,
		Timeout:                  2 * time.Minute,
		LookbackDelta:            lookback,
		NoStepSubqueryIntervalFn: func(int64) int64 { return int64(time.Minute / time.Millisecond) },
		EnableAtModifier:         true,
		EnableNegativeOffset:     true,
	}
	return &queryState{eng: promql.NewEngine(opts), store: store, slice: slice}
}

// queryParamError marks an error from parsing the query (bad_data, 400), as
// opposed to an execution error.
type queryParamError struct{ err error }

func (e *queryParamError) Error() string { return e.err.Error() }
func (e *queryParamError) Unwrap() error { return e.err }

func (qs *queryState) evalInstant(ctx context.Context, query string, ts time.Time, opts promql.QueryOpts) (parser.Value, annotations.Annotations, func(), error) {
	qry, err := qs.eng.NewInstantQuery(ctx, qs.store, opts, query, ts)
	if err != nil {
		return nil, nil, nil, &queryParamError{err: err}
	}
	res := qry.Exec(ctx)
	if res.Err != nil {
		qry.Close()
		return nil, res.Warnings, nil, res.Err
	}
	return res.Value, res.Warnings, qry.Close, nil
}

type mergedSeries struct {
	metric labels.Labels
	floats []promql.FPoint
}

// evalRange evaluates a range query in step-aligned slices of at most
// qs.slice (0 = one query), merging the slices' matrices by label set.
// The caller must call the returned cleanup function only after it has
// finished using the matrix (for example after encoding the response): it
// releases the engine query's pooled point slices. For sliced queries each
// slice's query is closed as soon as its points have been copied into the
// merged matrix, so the cleanup is nil.
// exprUsesStartOrEnd reports whether the parsed expression uses @ start() or
// @ end(); such a query must not be sliced because @ refers to the whole
// range's bounds, not each slice's.
func exprUsesStartOrEnd(expr parser.Expr) bool {
	found := false
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		switch n := node.(type) {
		case *parser.VectorSelector:
			if n.StartOrEnd != 0 {
				found = true
			}
		case *parser.SubqueryExpr:
			if n.StartOrEnd != 0 {
				found = true
			}
		}
		return nil
	})
	return found
}

func (qs *queryState) evalRange(ctx context.Context, query string, start, end time.Time, step time.Duration, opts promql.QueryOpts) (promql.Matrix, annotations.Annotations, func(), error) {
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()
	stepMs := step.Milliseconds()
	sliceMs := qs.slice.Milliseconds()
	useSlice := sliceMs > 0 && endMs-startMs >= sliceMs
	if useSlice {
		expr, err := parser.ParseExpr(query)
		if err != nil {
			return nil, nil, nil, &queryParamError{err: err}
		}
		if exprUsesStartOrEnd(expr) {
			useSlice = false
		}
	}
	if !useSlice {
		qry, err := qs.eng.NewRangeQuery(ctx, qs.store, opts, query, start, end, step)
		if err != nil {
			return nil, nil, nil, &queryParamError{err: err}
		}
		res := qry.Exec(ctx)
		if res.Err != nil {
			qry.Close()
			return nil, res.Warnings, nil, res.Err
		}
		mat, ok := res.Value.(promql.Matrix)
		if !ok {
			qry.Close()
			return nil, res.Warnings, nil, fmt.Errorf("range query returned %s, not a matrix", res.Value.Type())
		}
		return mat, res.Warnings, qry.Close, nil
	}

	lastIdx := (endMs - startMs) / stepMs
	ptsPerSlice := sliceMs / stepMs
	if ptsPerSlice < 1 {
		ptsPerSlice = 1
	}
	var (
		merged      = map[string]*mergedSeries{}
		order       []string
		allWarnings annotations.Annotations
	)
	for i0 := int64(0); i0 <= lastIdx; i0 += ptsPerSlice {
		i1 := i0 + ptsPerSlice - 1
		if i1 > lastIdx {
			i1 = lastIdx
		}
		sStart := time.UnixMilli(startMs + i0*stepMs)
		sEnd := time.UnixMilli(startMs + i1*stepMs)
		qry, err := qs.eng.NewRangeQuery(ctx, qs.store, opts, query, sStart, sEnd, step)
		if err != nil {
			return nil, allWarnings, nil, &queryParamError{err: err}
		}
		res := qry.Exec(ctx)
		if res.Warnings != nil {
			allWarnings.Merge(res.Warnings)
		}
		if res.Err != nil {
			qry.Close()
			return nil, allWarnings, nil, res.Err
		}
		mat, ok := res.Value.(promql.Matrix)
		if !ok {
			qry.Close()
			return nil, allWarnings, nil, fmt.Errorf("range query returned %s, not a matrix", res.Value.Type())
		}
		for i := range mat {
			ser := &mat[i]
			key := ser.Metric.String()
			ms := merged[key]
			if ms == nil {
				ms = &mergedSeries{metric: ser.Metric}
				merged[key] = ms
				order = append(order, key)
			}
			ms.floats = append(ms.floats, ser.Floats...)
		}
		qry.Close()
	}
	out := make(promql.Matrix, 0, len(order))
	for _, key := range order {
		ms := merged[key]
		out = append(out, promql.Series{Metric: ms.metric, Floats: ms.floats})
	}
	sort.Sort(out)
	return out, allWarnings, nil, nil
}
