package main

import (
	"os"
	"regexp"
	"testing"
)

// TestShortNum holds the figures an assumed line prints to three
// significant figures: the live panel read "f 1.734712603781142 on 5 pods"
// and "slope 28.239905023285615 on ITL per token".
func TestShortNum(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want string
	}{
		{1.734712603781142, "1.73"},
		{28.239905023285615, "28.2"},
		{1.5, "1.5"},
		{2, "2"},
		{3, "3"},
		{0.0577, "0.0577"},
		{9040.4, "9040"},
		{0, "0"},
		{9.999, "10"},
		{-1.23456, "-1.23"},
	} {
		if got := shortNum(c.in); got != c.want {
			t.Errorf("shortNum(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestAssumedLinesUseShortNum holds the learned figures of the assumed
// lines (the f a prefill pod count reads, the decode TTFT's slope, the
// prompt cv read off the histogram) to shortNum: num prints every digit.
func TestAssumedLinesUseShortNum(t *testing.T) {
	src, err := os.ReadFile("ttft.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, re := range []string{`num\(p\.Imbalance\)`, `num\(t\.PerStep\)`, `num\(spread\.CV\)`, `num\(spread\.ClosedAt\)`} {
		for _, m := range regexp.MustCompile(`(?:^|[^A-Za-z])`+re).FindAll(src, -1) {
			t.Errorf("ttft.go prints a learned figure with num, every digit: %s", m)
		}
	}
}
