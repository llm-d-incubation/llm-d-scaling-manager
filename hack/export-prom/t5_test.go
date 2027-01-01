package main

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
)

func TestLargeSeriesSplitIntoXORChunks(t *testing.T) {
	startSec := synthT0Ms / 1000
	const n = 70000
	samples := make([]synthSample, n)
	for i := range samples {
		samples[i] = synthSample{T: synthT0Ms + int64(i)*1000, V: float64(i)}
	}
	dir := t.TempDir()
	writeExportFile(t, dir, "split_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: samples,
	}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatalf("buildIndex refused a series with %d samples: %v", n, err)
	}
	mi := idx.metrics["split_gauge"]
	if mi == nil || len(mi.chunks) != 1 {
		t.Fatalf("metric index = %+v, want one chunk", mi)
	}
	store := newExportStore(src, idx, 64, 240*time.Second)
	ch, err := store.getChunk(mi, mi.chunks[0])
	if err != nil {
		t.Fatalf("decode large series: %v", err)
	}
	if len(ch.series) != 2 {
		t.Fatalf("decoded series entries = %d, want 2 XOR chunks", len(ch.series))
	}
	if ch.series[0].numSamples != maxSamplesPerXORChunk || ch.series[1].numSamples != n-maxSamplesPerXORChunk {
		t.Errorf("split sizes = %d, %d; want %d, %d",
			ch.series[0].numSamples, ch.series[1].numSamples, maxSamplesPerXORChunk, n-maxSamplesPerXORChunk)
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	lastT := synthT0Ms + int64(n-1)*1000
	if got := instantScalar(t, qs, "split_gauge", lastT); got != float64(n-1) {
		t.Errorf("last stored value = %v, want %v", got, float64(n-1))
	}
	if got := instantScalar(t, qs, "count_over_time(split_gauge[20h])", lastT); got != float64(n) {
		t.Errorf("count_over_time = %v, want %d across the split XOR chunks", got, n)
	}
}

func TestSeriesLabelsInRangeConsistent(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "labels_gauge", startSec, []synthSeries{
		{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{{T: synthT0Ms, V: 1}}},
		{Labels: map[string]string{"pod": "ghost", "ghost_label": "x"}, Samples: nil},
	})
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	q, err := qs.store.Querier(synthT0Ms, synthT0Ms+900_000)
	if err != nil {
		t.Fatal(err)
	}
	m, err := labels.NewMatcher(labels.MatchEqual, "__name__", "labels_gauge")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	names, _, err := q.LabelNames(ctx, nil, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n == "ghost_label" {
			t.Errorf("LabelNames = %v, want zero-sample series labels absent (consistent with Select)", names)
		}
	}
	vals, _, err := q.LabelValues(ctx, "pod", nil, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vals {
		if v == "ghost" {
			t.Errorf("LabelValues = %v, want zero-sample series pod absent", vals)
		}
	}
	if len(vals) != 1 || vals[0] != "p1" {
		t.Errorf("LabelValues = %v, want [p1]", vals)
	}
}
