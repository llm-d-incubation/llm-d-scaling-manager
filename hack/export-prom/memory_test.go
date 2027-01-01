package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// chunkedReader returns at most max bytes per Read, to exercise buffer
// refills in the streaming parser.
type chunkedReader struct {
	data []byte
	max  int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.max
	if n > len(p) {
		n = len(p)
	}
	if n > len(r.data) {
		n = len(r.data)
	}
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

// failingReader returns data and then err (possibly together with the last
// data bytes).
type failingReader struct {
	data []byte
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, r.err
	}
	return n, nil
}

func compactSamples(t *testing.T, cs compactSeries) []sample {
	t.Helper()
	if cs.numSamples == 0 {
		return nil
	}
	ch, err := chunkenc.FromData(chunkenc.EncXOR, cs.data)
	if err != nil {
		t.Fatalf("FromData: %v", err)
	}
	it := ch.Iterator(nil)
	var out []sample
	for it.Next() != chunkenc.ValNone {
		ts, v := it.At()
		out = append(out, sample{T: ts, V: v})
	}
	if err := it.Err(); err != nil {
		t.Fatalf("iterator error: %v", err)
	}
	return out
}

func samplesEqual(a, b []sample) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].T != b[i].T || math.Float64bits(a[i].V) != math.Float64bits(b[i].V) {
			return false
		}
	}
	return true
}

func TestStreamParseParityAndBufferBoundaries(t *testing.T) {
	doc := synthDoc("m", []synthSeries{
		{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{
			{T: synthT0Ms, V: 1.5},
			{T: synthT0Ms + 5000, V: -2.25e-7},
			{T: synthT0Ms + 10000, V: math.Inf(1)},
		}},
		{Labels: map[string]string{"pod": "p2", "z": "last"}, Samples: []synthSample{
			{T: synthT0Ms + 1000, V: 3.0},
		}},
	})
	compact, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	pretty, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	escaped := []byte(`{"status":"success","data":{"resultType":"matrix","result":[` +
		`{"metric":{"__name__":"m","pod":"p\"1\\x\n","uni":"\u00e9\ud83d\ude00","bad":"\ud83d\u0041"},` +
		`"values":[[1700000000,"1.5"],[1700000010.5,"2.5e1"]]}]}}`)

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"compact", compact},
		{"pretty", pretty},
		{"escaped-and-unicode", escaped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldParsed, oldErr := parseExportFile(tc.data, parseOpts{wantSamples: true, wantLabels: true, expectedMetric: "m"})
			if oldErr != nil {
				t.Fatalf("old parser: %v", oldErr)
			}
			for _, step := range []int{1, 2, 7, 64, 4096} {
				res, err := parseMemberStream(&chunkedReader{data: append([]byte(nil), tc.data...), max: step},
					streamOptions{wantSamples: true, wantLabels: true, expectedMetric: "m"})
				if err != nil {
					t.Fatalf("step=%d parse error: %v", step, err)
				}
				if res.Metric != oldParsed.Metric || res.SeriesCount != oldParsed.SeriesCount || res.HasSamples != oldParsed.HasSamples {
					t.Errorf("step=%d header mismatch: got (%q,%d,%v), want (%q,%d,%v)", step,
						res.Metric, res.SeriesCount, res.HasSamples,
						oldParsed.Metric, oldParsed.SeriesCount, oldParsed.HasSamples)
				}
				if len(res.Series) != len(oldParsed.Series) {
					t.Fatalf("step=%d series count = %d, want %d", step, len(res.Series), len(oldParsed.Series))
				}
				for i := range res.Series {
					if labels.Compare(res.Series[i].lset.lset, oldParsed.Series[i].lset) != 0 {
						t.Errorf("step=%d series %d labels = %s, want %s", step, i,
							res.Series[i].lset.lset, oldParsed.Series[i].lset)
					}
					wantSamples := normalizeSamples(append([]sample(nil), oldParsed.Series[i].samples...))
					if got := compactSamples(t, res.Series[i]); !samplesEqual(got, wantSamples) {
						t.Errorf("step=%d series %d samples = %v, want %v", step, i, got, wantSamples)
					}
				}
			}
		})
	}

	// Gaps mode across buffer boundaries.
	gapsDoc := []byte(`{"status":"success","data":{"resultType":"matrix","result":[` +
		`{"metric":{"__name__":"m"},"values":[[1700000010,"1"],[1700000000,"2"],[1700000005,"3"],[1700000005,"4"]]}]}}`)
	oldGaps, err := parseExportFile(gapsDoc, parseOpts{wantGaps: true})
	if err != nil {
		t.Fatalf("old gaps parser: %v", err)
	}
	for _, step := range []int{1, 3, 32} {
		got, err := parseMemberStream(&chunkedReader{data: append([]byte(nil), gapsDoc...), max: step},
			streamOptions{wantGaps: true})
		if err != nil {
			t.Fatalf("step=%d gaps parse error: %v", step, err)
		}
		if len(got.Gaps) != len(oldGaps.Gaps) {
			t.Fatalf("step=%d gaps = %v, want %v", step, got.Gaps, oldGaps.Gaps)
		}
		for k, v := range oldGaps.Gaps {
			if got.Gaps[k] != v {
				t.Errorf("step=%d gap %d = %d, want %d", step, k, got.Gaps[k], v)
			}
		}
	}
}

func TestStreamParseErrorsMatchByteParser(t *testing.T) {
	cases := []struct {
		name string
		data string
	}{
		{"empty", ``},
		{"truncated", `{"status":"success","data":{"resultType":"matrix","result":[`},
		{"bad status type", `{"status":5}`},
		{"malformed colon", `{"status" "success"}`},
		{"no status", `{}`},
		{"no data", `{"status":"success"}`},
		{"status error", `{"status":"error","error":"boom","data":{"resultType":"matrix","result":[]}}`},
		{"vector", `{"status":"success","data":{"resultType":"vector","result":[]}}`},
		{"no resultType", `{"status":"success","data":{"result":[]}}`},
		{"no result", `{"status":"success","data":{"resultType":"matrix"}}`},
		{"missing name", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"p"},"values":[[1700000000,"1"]]}]}}`},
		{"name mismatch", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"other"},"values":[[1700000000,"1"]]}]}}`},
		{"native histogram", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"m"},"values":[],"histograms":[[1700000000,{"count":"1"}]]}]}}`},
		{"bad sample value", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"m"},"values":[[1700000000,"abc"]]}]}}`},
		{"bad timestamp", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"m"},"values":[[true,"1"]]}]}}`},
		{"control char", "{\"status\":\"a\nb\"}"},
		{"bad escape", `{"status":"\x"}`},
		{"bad unicode escape", `{"status":"\u12xz"}`},
		{"bad exponent", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"m"},"values":[[1e,"1"]]}]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, oldErr := parseExportFile([]byte(tc.data), parseOpts{wantSamples: true, wantLabels: true, expectedMetric: "m"})
			if oldErr == nil {
				t.Fatalf("old parser accepted %q", tc.data)
			}
			for _, step := range []int{1, 5, 4096} {
				_, newErr := parseMemberStream(&chunkedReader{data: []byte(tc.data), max: step},
					streamOptions{wantSamples: true, wantLabels: true, expectedMetric: "m"})
				if newErr == nil {
					t.Fatalf("step=%d stream parser accepted %q", step, tc.data)
				}
				if newErr.Error() != oldErr.Error() {
					t.Errorf("step=%d error = %q, want %q", step, newErr.Error(), oldErr.Error())
				}
			}
		})
	}
}

func TestStreamParseReaderError(t *testing.T) {
	valid := []byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"m"},"values":[[1700000000,"1"]]}]}}`)
	readErr := errors.New("read boom")

	// Error mid-member.
	for _, cut := range []int{1, 20, len(valid) - 5} {
		_, err := parseMemberStream(&failingReader{data: append([]byte(nil), valid[:cut]...), err: readErr},
			streamOptions{wantSamples: true, wantLabels: true, expectedMetric: "m"})
		if err == nil || !strings.Contains(err.Error(), "reading member: read boom") {
			t.Errorf("cut=%d error = %v, want reading member error", cut, err)
		}
	}
	// Error delivered with the final data bytes.
	_, err := parseMemberStream(&failingReader{data: append([]byte(nil), valid...), err: readErr},
		streamOptions{wantSamples: true, wantLabels: true, expectedMetric: "m"})
	if err == nil || !strings.Contains(err.Error(), "reading member: read boom") {
		t.Errorf("final-byte error = %v, want reading member error", err)
	}
	// io.EOF is normal completion.
	res, err := parseMemberStream(&chunkedReader{data: append([]byte(nil), valid...), max: 7},
		streamOptions{wantSamples: true, wantLabels: true, expectedMetric: "m"})
	if err != nil || !res.HasSamples {
		t.Errorf("normal EOF: res=%v err=%v", res, err)
	}
}

func TestStreamParseReleasesLabelsOnError(t *testing.T) {
	cache := newChunkCache(1)
	data := []byte(`{"status":"success","data":{"resultType":"matrix","result":[` +
		`{"metric":{"__name__":"m","pod":"p1"},"values":[[1700000000,"1"]]},` +
		`{"metric":{"__name__":"m","pod":"p2"},"values":[[1700000000,"oops"]]}]}}`)
	_, err := parseMemberStream(&chunkedReader{data: data, max: 3},
		streamOptions{wantSamples: true, wantLabels: true, expectedMetric: "m", cache: cache})
	if err == nil {
		t.Fatal("parse succeeded, want error")
	}
	if cache.Bytes() != 0 || len(cache.labels) != 0 {
		t.Errorf("cache after failed parse: bytes=%d labels=%d, want 0 and 0", cache.Bytes(), len(cache.labels))
	}
}

func TestLRUByteAccounting(t *testing.T) {
	const maxBytes = 1 << 20
	c := newChunkCache(1)
	l1 := labels.FromStrings("__name__", "m", "pod", "p1")
	l2 := labels.FromStrings("__name__", "m", "pod", "p2")
	l3 := labels.FromStrings("__name__", "m", "pod", "p3")
	l4 := labels.FromStrings("__name__", "m", "pod", "p4")

	e1 := c.internLabels(l1)
	if got, want := e1.size, labelSetSize(l1, l1.String()); got != want {
		t.Fatalf("label size = %d, want %d", got, want)
	}
	if c.Bytes() != e1.size {
		t.Fatalf("after first intern bytes = %d, want %d", c.Bytes(), e1.size)
	}
	ch1 := &decodedChunk{size: 400 << 10, series: []compactSeries{{lset: e1, data: make([]byte, 16), numSamples: 1}}}
	c.Put("c1", ch1)
	if c.Bytes() != e1.size+ch1.size {
		t.Fatalf("after c1 bytes = %d, want %d", c.Bytes(), e1.size+ch1.size)
	}

	e1b := c.internLabels(l1)
	if e1b != e1 {
		t.Fatal("same labels got a different interned set")
	}
	if c.Bytes() != e1.size+ch1.size {
		t.Fatalf("shared label intern changed bytes to %d", c.Bytes())
	}
	ch2 := &decodedChunk{size: 400 << 10, series: []compactSeries{{lset: e1b, data: make([]byte, 16), numSamples: 1}}}
	c.Put("c2", ch2)
	if c.Bytes() != e1.size+ch1.size+ch2.size {
		t.Fatalf("after c2 bytes = %d, want %d", c.Bytes(), e1.size+ch1.size+ch2.size)
	}

	e2 := c.internLabels(l2)
	ch3 := &decodedChunk{size: 400 << 10, series: []compactSeries{{lset: e2, data: make([]byte, 16), numSamples: 1}}}
	c.Put("c3", ch3) // evicts c1; l1 still referenced by c2
	has := func(key string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, ok := c.items[key]
		return ok
	}
	if has("c1") || !has("c2") || !has("c3") {
		t.Fatalf("after c3: c1=%v c2=%v c3=%v", has("c1"), has("c2"), has("c3"))
	}
	if got, want := c.Bytes(), e1.size+e2.size+ch2.size+ch3.size; got != want {
		t.Fatalf("after evicting c1 bytes = %d, want %d (shared l1 still counted)", got, want)
	}

	// Adding c4 evicts c2 (the LRU); its label l1 loses its last reference,
	// while l2 stays with c3 and l3 is added with c4.
	e3 := c.internLabels(l3)
	ch4 := &decodedChunk{size: 400 << 10, series: []compactSeries{{lset: e3, data: make([]byte, 16), numSamples: 1}}}
	c.Put("c4", ch4)
	if has("c2") || !has("c3") || !has("c4") {
		t.Fatalf("after c4: c2=%v c3=%v c4=%v", has("c2"), has("c3"), has("c4"))
	}
	if got, want := c.Bytes(), e2.size+e3.size+ch3.size+ch4.size; got != want {
		t.Errorf("after evicting c2 bytes = %d, want %d", got, want)
	}
	if _, ok := c.labels[l1.String()]; ok {
		t.Errorf("l1 still interned after last reference evicted")
	}
	if _, ok := c.labels[l2.String()]; !ok {
		t.Errorf("l2 was released while c3 still holds it")
	}

	// Adding c5 evicts c3 and releases l2.
	e4 := c.internLabels(l4)
	ch5 := &decodedChunk{size: 400 << 10, series: []compactSeries{{lset: e4, data: make([]byte, 16), numSamples: 1}}}
	c.Put("c5", ch5)
	if has("c3") || !has("c4") || !has("c5") {
		t.Fatalf("after c5: c3=%v c4=%v c5=%v", has("c3"), has("c4"), has("c5"))
	}
	if got, want := c.Bytes(), e3.size+e4.size+ch4.size+ch5.size; got != want {
		t.Errorf("after evicting c3 bytes = %d, want %d", got, want)
	}
	if _, ok := c.labels[l2.String()]; ok {
		t.Errorf("l2 still interned after last reference evicted")
	}
	if c.Bytes() > maxBytes {
		t.Errorf("cache bytes %d exceeds max %d", c.Bytes(), maxBytes)
	}

	// Oversized chunk is not cached and releases its label reference.
	l5 := labels.FromStrings("__name__", "m", "pod", "p5")
	e5 := c.internLabels(l5)
	big := &decodedChunk{size: 2 << 20, series: []compactSeries{{lset: e5, data: make([]byte, 16), numSamples: 1}}}
	before := c.Bytes() - e5.size
	c.Put("big", big)
	if has("big") {
		t.Error("oversized chunk was cached")
	}
	if c.Bytes() != before {
		t.Errorf("oversized put changed bytes to %d, want %d", c.Bytes(), before)
	}
	if _, ok := c.labels[l5.String()]; ok {
		t.Error("oversized chunk's label set stayed interned")
	}

	// Disabled cache releases everything.
	zero := newChunkCache(0)
	zl := labels.FromStrings("__name__", "z")
	ze := zero.internLabels(zl)
	if zero.Bytes() != ze.size {
		t.Fatalf("zero cache intern bytes = %d, want %d", zero.Bytes(), ze.size)
	}
	zero.Put("z", &decodedChunk{size: 10, series: []compactSeries{{lset: ze, numSamples: 1}}})
	if zero.Get("z") != nil || zero.Bytes() != 0 || len(zero.labels) != 0 {
		t.Errorf("zero cache: get=%v bytes=%d labels=%d", zero.Get("z"), zero.Bytes(), len(zero.labels))
	}
}

func TestDecodedChunkCacheAccounting(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	ls := map[string]string{"pod": "p1"}
	writeExportFile(t, dir, "m", startSec, []synthSeries{{Labels: ls, Samples: []synthSample{{T: synthT0Ms, V: 1}}}})
	writeExportFile(t, dir, "m", startSec+900, []synthSeries{{Labels: ls, Samples: []synthSample{{T: synthT0Ms + 900_000, V: 2}}}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	store := newExportStoreWithDecodes(src, idx, 64, time.Minute, 4)
	mi := idx.metrics["m"]
	ch0, err := store.getChunk(mi, mi.chunks[0])
	if err != nil {
		t.Fatal(err)
	}
	ch1, err := store.getChunk(mi, mi.chunks[1])
	if err != nil {
		t.Fatal(err)
	}
	if len(ch0.series) != 1 || len(ch1.series) != 1 {
		t.Fatalf("series counts %d and %d, want 1", len(ch0.series), len(ch1.series))
	}
	if ch0.series[0].lset != ch1.series[0].lset {
		t.Error("same labels across chunks were not interned to one labelSet")
	}
	if len(store.cache.labels) != 1 {
		t.Errorf("interned label sets = %d, want 1", len(store.cache.labels))
	}
	lset := ch0.series[0].lset
	if lset.size != labelSetSize(lset.lset, lset.key) {
		t.Errorf("label size = %d, want %d", lset.size, labelSetSize(lset.lset, lset.key))
	}
	wantBytes := lset.size + ch0.size + ch1.size
	if store.cache.Bytes() != wantBytes {
		t.Errorf("cache bytes = %d, want %d (chunk sizes %d+%d + shared labels %d)",
			store.cache.Bytes(), wantBytes, ch0.size, ch1.size, lset.size)
	}
	for _, ch := range []*decodedChunk{ch0, ch1} {
		var dataBytes int64
		for i := range ch.series {
			dataBytes += int64(len(ch.series[i].data))
		}
		if dataBytes == 0 || ch.size <= dataBytes {
			t.Errorf("chunk size %d does not exceed XOR data bytes %d", ch.size, dataBytes)
		}
	}
}

func TestSingleflightSameChunkDecodedOnce(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "m", startSec, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{{T: synthT0Ms, V: 1}}}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	// Disable the cache so only singleflight can collapse concurrent decodes.
	store := newExportStoreWithDecodes(src, idx, 0, time.Minute, 4)
	orig := store.decodeFn
	entered := make(chan struct{})
	gate := make(chan struct{})
	var once sync.Once
	var calls int32
	store.decodeFn = func(src exportSource, ref chunkRef, metric string, cache *chunkCache) (*decodedChunk, error) {
		atomic.AddInt32(&calls, 1)
		once.Do(func() { close(entered) })
		<-gate
		return orig(src, ref, metric, cache)
	}
	mi := idx.metrics["m"]
	ref := mi.chunks[0]
	const n = 16
	results := make([]*decodedChunk, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = store.getChunk(mi, ref)
		}(i)
	}
	close(start)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("decode never started")
	}
	// The leader is blocked in decodeFn, so the other callers join the
	// in-flight call.
	time.Sleep(100 * time.Millisecond)
	close(gate)
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("decode calls = %d, want 1 (singleflight)", got)
	}
	for i := range results {
		if errs[i] != nil {
			t.Errorf("caller %d error: %v", i, errs[i])
			continue
		}
		if results[i] == nil || results[i] != results[0] {
			t.Errorf("caller %d got a different chunk result", i)
		}
	}
}

func TestMaxConcurrentDecodes(t *testing.T) {
	const maxDecodes = 2
	store := newExportStoreWithDecodes(nil, &exportIndex{}, 0, time.Minute, maxDecodes)
	var active, maxActive, calls int32
	entered := make(chan struct{}, 8)
	gate := make(chan struct{})
	store.decodeFn = func(src exportSource, ref chunkRef, metric string, cache *chunkCache) (*decodedChunk, error) {
		a := atomic.AddInt32(&active, 1)
		for {
			cur := atomic.LoadInt32(&maxActive)
			if a <= cur || atomic.CompareAndSwapInt32(&maxActive, cur, a) {
				break
			}
		}
		atomic.AddInt32(&calls, 1)
		entered <- struct{}{}
		<-gate
		atomic.AddInt32(&active, -1)
		return &decodedChunk{metric: metric, startMs: ref.startMs}, nil
	}
	mi := &metricIndex{name: "m"}
	const n = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _ = store.getChunk(mi, chunkRef{raw: fmt.Sprintf("m.%d.json", i), startMs: int64(i)})
		}(i)
	}
	close(start)
	for i := 0; i < maxDecodes; i++ {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("decodes never started")
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := atomic.LoadInt32(&active); got != maxDecodes {
		t.Errorf("active decodes = %d, want %d", got, maxDecodes)
	}
	close(gate)
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != n {
		t.Errorf("decode calls = %d, want %d", got, n)
	}
	if got := atomic.LoadInt32(&maxActive); got > maxDecodes {
		t.Errorf("max concurrent decodes = %d, want at most %d", got, maxDecodes)
	}
	if got := atomic.LoadInt32(&maxActive); got != maxDecodes {
		t.Errorf("max concurrent decodes = %d, want %d", got, maxDecodes)
	}
}

func TestSelectClipsSamplesToRange(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	var samples []synthSample
	for off := int64(0); off <= 300_000; off += 5_000 {
		samples = append(samples, synthSample{T: synthT0Ms + off, V: float64(off / 1000)})
	}
	writeExportFile(t, dir, "m", startSec, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: samples}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	lookback := 60 * time.Second
	store := newExportStore(src, idx, 64, lookback)
	hints := &storage.SelectHints{Start: synthT0Ms + 100_000, End: synthT0Ms + 200_000}
	from := hints.Start - lookback.Milliseconds()
	to := hints.End
	q, err := store.Querier(hints.Start, hints.End)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	m, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "m")
	ss := q.Select(context.Background(), true, hints, m)
	if !ss.Next() {
		t.Fatalf("no series: %v", ss.Err())
	}
	s := ss.At()
	it := s.Iterator(nil)
	var got []sample
	for it.Next() != chunkenc.ValNone {
		ts, v := it.At()
		got = append(got, sample{T: ts, V: v})
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	// Offsets 40s..200s inclusive, every 5s.
	if len(got) != 33 {
		t.Fatalf("clipped sample count = %d, want 33 (first %v, last %v)", len(got), got[0], got[len(got)-1])
	}
	if got[0].T != from || got[len(got)-1].T != to {
		t.Errorf("clipped span = %d..%d, want %d..%d", got[0].T, got[len(got)-1].T, from, to)
	}
	for i, smp := range got {
		if smp.T != from+int64(i)*5_000 {
			t.Fatalf("sample %d timestamp = %d, want %d", i, smp.T, from+int64(i)*5_000)
		}
		if smp.V != float64((smp.T-synthT0Ms)/1000) {
			t.Errorf("sample %d value = %v", i, smp.V)
		}
	}
	if ss.Next() {
		t.Error("more than one series returned")
	}
	if err := ss.Err(); err != nil {
		t.Error(err)
	}

	// Seek below the clip starts at from; Seek past the clip is empty.
	it = s.Iterator(nil)
	if vt := it.Seek(from - 10_000); vt != chunkenc.ValFloat || it.AtT() != from {
		t.Errorf("Seek(before from) = %v at %d, want sample at %d", vt, it.AtT(), from)
	}
	if vt := it.Seek(synthT0Ms + 150_000); vt != chunkenc.ValFloat || it.AtT() != synthT0Ms+150_000 {
		t.Errorf("Seek(mid) = %v at %d, want %d", vt, it.AtT(), synthT0Ms+150_000)
	}
	if vt := it.Seek(synthT0Ms + 149_000); vt != chunkenc.ValFloat || it.AtT() != synthT0Ms+150_000 {
		t.Errorf("Seek(no-op) = %v at %d, want current sample", vt, it.AtT())
	}
	if vt := it.Seek(synthT0Ms + 150_500); vt != chunkenc.ValFloat || it.AtT() != synthT0Ms+155_000 {
		t.Errorf("Seek(150.5s) = %v at %d, want %d", vt, it.AtT(), synthT0Ms+155_000)
	}
	if vt := it.Next(); vt != chunkenc.ValFloat || it.AtT() != synthT0Ms+160_000 {
		t.Errorf("Next after Seek = %v at %d, want %d", vt, it.AtT(), synthT0Ms+160_000)
	}
	it = s.Iterator(nil)
	if vt := it.Seek(to + 1); vt != chunkenc.ValNone {
		t.Errorf("Seek(after to) = %v, want ValNone", vt)
	}
}

func TestIteratorCrossChunkDedupeAndSeek(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	ls := map[string]string{"pod": "p1"}
	writeExportFile(t, dir, "m", startSec, []synthSeries{{Labels: ls, Samples: []synthSample{
		{T: synthT0Ms, V: 1},
		{T: synthT0Ms + 5_000, V: 2},
		{T: synthT0Ms + 900_000, V: 3},
	}}})
	writeExportFile(t, dir, "m", startSec+900, []synthSeries{{Labels: ls, Samples: []synthSample{
		{T: synthT0Ms + 900_000, V: 4}, // duplicate edge sample; later chunk wins
		{T: synthT0Ms + 905_000, V: 5},
	}}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	store := newExportStore(src, idx, 64, 0)
	hints := &storage.SelectHints{Start: synthT0Ms, End: synthT0Ms + 910_000}
	q, err := store.Querier(hints.Start, hints.End)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	m, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "m")
	ss := q.Select(context.Background(), true, hints, m)
	if !ss.Next() {
		t.Fatalf("no series: %v", ss.Err())
	}
	s := ss.At()
	it := s.Iterator(nil)
	var got []sample
	for it.Next() != chunkenc.ValNone {
		ts, v := it.At()
		got = append(got, sample{T: ts, V: v})
	}
	want := []sample{
		{T: synthT0Ms, V: 1},
		{T: synthT0Ms + 5_000, V: 2},
		{T: synthT0Ms + 900_000, V: 4},
		{T: synthT0Ms + 905_000, V: 5},
	}
	if !samplesEqual(got, want) {
		t.Errorf("merged samples = %v, want %v", got, want)
	}
	if ss.Next() {
		t.Error("more than one series returned")
	}

	// Seeking directly to the duplicated timestamp returns the later chunk's
	// value.
	it = s.Iterator(nil)
	if vt := it.Seek(synthT0Ms + 900_000); vt != chunkenc.ValFloat {
		t.Fatalf("Seek(edge) = %v, want ValFloat", vt)
	}
	if ts, v := it.At(); ts != synthT0Ms+900_000 || v != 4 {
		t.Errorf("Seek(edge) = (%d,%v), want (%d,4)", ts, v, synthT0Ms+900_000)
	}
	if vt := it.Next(); vt != chunkenc.ValFloat {
		t.Fatalf("Next after edge = %v, want ValFloat", vt)
	}
	if ts, v := it.At(); ts != synthT0Ms+905_000 || v != 5 {
		t.Errorf("sample after edge = (%d,%v), want (%d,5)", ts, v, synthT0Ms+905_000)
	}
	if vt := it.Seek(synthT0Ms + 2_000_000); vt != chunkenc.ValNone {
		t.Errorf("Seek(past end) = %v, want ValNone", vt)
	}
}

func TestApplyMemoryLimit(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	gomem := func(k string) (string, bool) {
		if k == "GOMEMLIMIT" {
			return "1GiB", true
		}
		return "", false
	}
	var got int64 = -1
	set := func(v int64) int64 { got = v; return 0 }
	var buf bytes.Buffer
	applyMemoryLimit(2560, noEnv, set, &buf)
	if got != 2560<<20 {
		t.Errorf("set limit = %d, want %d", got, 2560<<20)
	}
	if !strings.Contains(buf.String(), "memory limit 2560 MiB") {
		t.Errorf("output = %q, want 2560 MiB note", buf.String())
	}

	got = -1
	buf.Reset()
	applyMemoryLimit(2560, gomem, set, &buf)
	if got != -1 {
		t.Errorf("GOMEMLIMIT set: set called with %d, want no call", got)
	}
	if !strings.Contains(buf.String(), "GOMEMLIMIT") {
		t.Errorf("output = %q, want GOMEMLIMIT note", buf.String())
	}

	got = -1
	buf.Reset()
	applyMemoryLimit(0, noEnv, set, &buf)
	if got != -1 {
		t.Errorf("mem-limit-mb 0: set called with %d, want no call", got)
	}
	if !strings.Contains(buf.String(), "disabled") {
		t.Errorf("output = %q, want disabled note", buf.String())
	}
}
