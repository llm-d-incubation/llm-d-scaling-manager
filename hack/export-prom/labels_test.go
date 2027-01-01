package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/promql"
)

func instantVector(t *testing.T, qs *queryState, expr string, tsMs int64) promql.Vector {
	t.Helper()
	v, _, closeV, err := qs.evalInstant(context.Background(), expr, time.UnixMilli(tsMs), nil)
	if err != nil {
		t.Fatalf("%s at %d: %v", expr, tsMs, err)
	}
	if closeV != nil {
		defer closeV()
	}
	vec, ok := v.(promql.Vector)
	if !ok {
		t.Fatalf("%s returned %s, want a vector", expr, v.Type())
	}
	return vec
}

func TestReplaceInvalidUTF8MatchesPython(t *testing.T) {
	cases := []struct {
		in   string
		want string
		n    int
	}{
		{"\xff", "\uFFFD", 1},
		{"\xff\xfe", "\uFFFD\uFFFD", 2},
		{"a\xffb", "a\uFFFDb", 1},
		{"\xe2\x82", "\uFFFD", 1},
		{"\xe2\x82\xac", "\u20ac", 0},
		{"\xe2(\xa1", "\uFFFD(\uFFFD", 2},
		{"\xf0\x9f\x98", "\uFFFD", 1},
		{"\xed\xa0\x80", "\uFFFD\uFFFD\uFFFD", 3},
		{"\xc0\xaf", "\uFFFD\uFFFD", 2},
		{"\xf5\x80\x80\x80", "\uFFFD\uFFFD\uFFFD\uFFFD", 4},
		{"\x80\x80", "\uFFFD\uFFFD", 2},
		{"\xf0\x9f\x98A", "\uFFFDA", 1},
		{"\xe2\x82A", "\uFFFDA", 1},
		{"\xf0\x9fA", "\uFFFDA", 1},
		{"\xe0\x80\x80", "\uFFFD\uFFFD\uFFFD", 3},
		{"ok", "ok", 0},
	}
	for _, tc := range cases {
		got, n := replaceInvalidUTF8(tc.in)
		if got != tc.want || n != tc.n {
			t.Errorf("replaceInvalidUTF8(%q) = %q, %d; want %q, %d", tc.in, got, n, tc.want, tc.n)
		}
	}
}

func TestDuplicateJSONLabelKeysLastWinsReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// e18: duplicate key "a" inside one metric object.
	raw := rawMatrix("dupkey_gauge", `{"metric":{"__name__":"dupkey_gauge","a":"1","a":"2"},"values":[[1700000000,"1"]]}`)
	writeRawMember(t, dir, exportFileName("dupkey_gauge", startSec), raw)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	for _, want := range []string{
		"duplicate JSON label keys (last key wins): 1",
		`duplicate label key "a": "1" -> "2"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	vec := instantVector(t, qs, "dupkey_gauge", synthT0Ms)
	if len(vec) != 1 || vec[0].Metric.Get("a") != "2" {
		t.Fatalf("vector = %v, want one series with a=2 (last key wins)", vec)
	}
	count := 0
	for _, l := range vec[0].Metric {
		if l.Name == "a" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("series has %d labels named a, want 1", count)
	}
}

func TestEmptyValuedLabelsDroppedAndCollisionReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// e7: bar{ns="a"} and bar{ns="a",x=""} are the same Prometheus series.
	raw := rawMatrix("empty_label_gauge",
		`{"metric":{"__name__":"empty_label_gauge","ns":"a"},"values":[[1700000000,"1"]]}`,
		`{"metric":{"__name__":"empty_label_gauge","ns":"a","x":""},"values":[[1700000000,"3"]]}`)
	writeRawMember(t, dir, exportFileName("empty_label_gauge", startSec), raw)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	if !strings.Contains(out, "label collisions after dropping empty-valued labels: 1") ||
		!strings.Contains(out, "collide as") {
		t.Errorf("report = %q, want empty-label collision reported", out)
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	vec := instantVector(t, qs, "empty_label_gauge", synthT0Ms)
	if len(vec) != 1 {
		t.Fatalf("vector len = %d, want 1 series after dropping empty label", len(vec))
	}
	if got := vec[0].Metric.Get("x"); got != "" {
		t.Errorf("x label = %q, want dropped or empty", got)
	}
	if got := instantScalar(t, qs, "count(empty_label_gauge)", synthT0Ms); got != 1 {
		t.Errorf("count = %v, want 1", got)
	}
}

func TestInvalidUTF8LabelValueNormalizedAndReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	raw := []byte("{\"status\":\"success\",\"data\":{\"resultType\":\"matrix\",\"result\":[{\"metric\":{\"__name__\":\"utf8_gauge\",\"pod\":\"a\xffb\"},\"values\":[[1700000000,\"1\"]]}]}}")
	writeRawMember(t, dir, exportFileName("utf8_gauge", startSec), raw)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	if !strings.Contains(report.String(), "invalid UTF-8 label strings normalized: 1") {
		t.Errorf("report = %q, want one invalid UTF-8 normalization", report.String())
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	vec := instantVector(t, qs, "utf8_gauge", synthT0Ms)
	if len(vec) != 1 || vec[0].Metric.Get("pod") != "a\uFFFDb" {
		t.Fatalf("vector = %v, want pod=a\\uFFFDb (converter errors=replace semantics)", vec)
	}
}

func TestMalformedSeriesReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	raw := rawMatrix("malformed_gauge",
		`{"metric":{"__name__":"malformed_gauge","pod":"ok"},"values":[[1700000000,"1"]]}`,
		`{"metric":{"__name__":"malformed_gauge","pod":"using_value"},"value":[[1700000000,"2"]]}`,
		`{"metric":{"__name__":"malformed_gauge","pod":"no_values"}}`)
	writeRawMember(t, dir, exportFileName("malformed_gauge", startSec), raw)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	for _, want := range []string{
		"malformed series (missing values or using value): 2",
		`series has "value" instead of "values"`,
		`series has no "values" key`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	if got := instantScalar(t, qs, "count(malformed_gauge)", synthT0Ms); got != 1 {
		t.Errorf("count = %v, want 1 (only the series with values)", got)
	}
}
