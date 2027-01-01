package main

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

type lookbackResult struct {
	Delta           time.Duration
	HasIntervals    bool
	FastestName     string
	SlowestName     string
	FastestInterval float64
	SlowestInterval float64
}

// metricFamily is the converter's family rule: a histogram's _bucket, _sum
// and _count series share one family (promjson-to-openmetrics.py:109-115).
func metricFamily(name string) string {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(name, suffix) {
			return strings.TrimSuffix(name, suffix)
		}
	}
	return name
}

// computeLookback reproduces the converter's lookback rule
// (promjson-to-openmetrics.py:118-137) from the pooled gap histogram measured
// over ALL files during the startup index pass: 4 x round(median scrape
// interval of the slowest family).
func computeLookback(_ exportSource, idx *exportIndex) (lookbackResult, error) {
	fam, ok := fastestSlowest(idx.familyIntervals)
	if !ok {
		return lookbackResult{Delta: 5 * time.Minute}, nil
	}
	// Python round() is round-half-to-even (converter :137).
	secs := int64(math.RoundToEven(fam.slowest.median))
	if secs < 1 {
		secs = 1
	}
	return lookbackResult{
		Delta:           time.Duration(4*secs) * time.Second,
		HasIntervals:    true,
		FastestName:     fam.fastest.name,
		SlowestName:     fam.slowest.name,
		FastestInterval: fam.fastest.median,
		SlowestInterval: fam.slowest.median,
	}, nil
}

type famInterval struct {
	name   string
	median float64
}

type fastestSlowestResult struct {
	fastest famInterval
	slowest famInterval
}

func fastestSlowest(intervals map[string]float64) (fastestSlowestResult, bool) {
	var list []famInterval
	for name, med := range intervals {
		list = append(list, famInterval{name: name, median: med})
	}
	if len(list) == 0 {
		return fastestSlowestResult{}, false
	}
	fastest, slowest := list[0], list[0]
	for _, it := range list[1:] {
		if it.median < fastest.median || (it.median == fastest.median && it.name < fastest.name) {
			fastest = it
		}
		if it.median > slowest.median || (it.median == slowest.median && it.name > slowest.name) {
			slowest = it
		}
	}
	return fastestSlowestResult{fastest: fastest, slowest: slowest}, true
}

// warnLookback prints a warning (never refuses) when the lookback in use is
// below 2x the slowest measured family interval.
func warnLookback(w io.Writer, idx *exportIndex, lookback time.Duration) {
	fam, ok := fastestSlowest(idx.familyIntervals)
	if !ok {
		return
	}
	if lookback.Seconds() < 2*fam.slowest.median {
		fmt.Fprintf(w, "export-prom: warning: lookback %s is below 2x the slowest measured family interval %ss (%s); "+
			"series may disappear between samples\n",
			lookback, formatG(fam.slowest.median), fam.slowest.name)
	}
}

// medianSeconds returns the median of a gap histogram in seconds, using the
// converter's statistics.median arithmetic: the middle element for an odd
// count, the float average of the two middle elements for an even count
// (promjson-to-openmetrics.py:126).
func medianSeconds(gaps map[int64]int64) (float64, int64, bool) {
	var total int64
	for _, n := range gaps {
		total += n
	}
	if total == 0 {
		return 0, 0, false
	}
	keys := make([]int64, 0, len(gaps))
	for k := range gaps {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool { return keys[a] < keys[b] })
	var i1, i2 int64
	if total%2 == 1 {
		i1 = total / 2
		i2 = i1
	} else {
		i1 = total/2 - 1
		i2 = total / 2
	}
	var g1, g2 int64
	var cum int64
	found1, found2 := false, false
	for _, k := range keys {
		cum += gaps[k]
		if !found1 && i1 < cum {
			g1 = k
			found1 = true
		}
		if !found2 && i2 < cum {
			g2 = k
			found2 = true
			break
		}
	}
	f1 := float64(g1) / 1000
	f2 := float64(g2) / 1000
	if total%2 == 1 {
		return f1, total, true
	}
	return (f1 + f2) / 2, total, true
}

// printLookback prints the converter's line plus the lookback in use.
func printLookback(w io.Writer, res lookbackResult) {
	secs := int64(res.Delta / time.Second)
	if !res.HasIntervals {
		fmt.Fprintf(w, "export-prom: no scrape intervals found in the measured files; using default lookback %ds\n", secs)
		return
	}
	fmt.Fprintf(w, "export-prom: scrape interval about %s at the fastest (%s), %s at the slowest (%s); serve with lookback %ds\n",
		formatG(res.FastestInterval), res.FastestName,
		formatG(res.SlowestInterval), res.SlowestName, secs)
}

func formatG(f float64) string {
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func parseLookbackFlag(s string) (time.Duration, error) {
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			return 0, fmt.Errorf("lookback must be a positive duration, got %q", s)
		}
		return time.Duration(f * float64(time.Second)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid lookback %q: %w", s, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("lookback must be positive, got %q", s)
	}
	return d, nil
}
