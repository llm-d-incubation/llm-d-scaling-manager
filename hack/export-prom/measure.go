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

// maxDiagExamples is the number of examples kept for each diagnostic class.
const maxDiagExamples = 5

// diagGroup counts events of one diagnostic class and keeps up to
// maxDiagExamples formatted examples.
type diagGroup struct {
	Count    int64
	Examples []string
}

func (d *diagGroup) inc() { d.Count++ }

func (d *diagGroup) addExample(format string, args ...any) {
	if len(d.Examples) >= maxDiagExamples {
		return
	}
	d.Examples = append(d.Examples, fmt.Sprintf(format, args...))
}

func (d *diagGroup) observe(n int64, format string, args ...any) {
	if n <= 0 {
		return
	}
	d.Count += n
	d.addExample(format, args...)
}

// ignoredMember is one export member the index did not read as a metric file.
type ignoredMember struct {
	Name   string
	Size   int64
	Reason string
}

// fileMeasure is what one measuring scan records for one metric file.
type fileMeasure struct {
	fileName    string
	sampleCount int64
	minT        int64
	maxT        int64
	hasSamples  bool

	// familyGaps is the within-file gap histogram (ms gap -> count) per
	// metric family, pooled over this file's series exactly like the
	// converter's scrape_intervals (sorted unique per-series timestamps).
	familyGaps map[string]map[int64]int64

	// subMs counts sample timestamps whose f*1000 is not an integer within 1e-6.
	subMs int64

	// Within-file conflict and duplicate statistics.
	dupTSIdentical  diagGroup
	dupTSConflict   diagGroup
	outOfOrder      diagGroup
	dupLabelSets    diagGroup
	dupJSONKeys     diagGroup
	invalidUTF8     diagGroup
	labelCollisions diagGroup
	malformedSeries diagGroup
	seenSeries      map[string]string // canonical labels -> raw labels signature
}

func newFileMeasure(fileName string) *fileMeasure {
	return &fileMeasure{
		fileName:   fileName,
		familyGaps: map[string]map[int64]int64{},
		seenSeries: map[string]string{},
	}
}

func formatValueBits(v float64) string {
	return fmt.Sprintf("%s (bits %#x)", strconv.FormatFloat(v, 'g', -1, 64), math.Float64bits(v))
}

// observeSeriesSamples records raw-order and duplicate-timestamp statistics
// for one series entry before normalization (later-wins is kept unchanged).
func (m *fileMeasure) observeSeriesSamples(raw []sample, labelsStr string) {
	if len(raw) == 0 {
		return
	}
	maxT := raw[0].T
	for i := 1; i < len(raw); i++ {
		if raw[i].T < maxT {
			m.outOfOrder.observe(1, "%s: series %s sample at %d ms (%s) is out of order (previous maximum %d ms)",
				m.fileName, labelsStr, raw[i].T, formatValueBits(raw[i].V), maxT)
		} else {
			maxT = raw[i].T
		}
	}
	diag := make([]sample, len(raw))
	copy(diag, raw)
	sort.SliceStable(diag, func(i, j int) bool { return diag[i].T < diag[j].T })
	for i := 0; i < len(diag); {
		j := i + 1
		for j < len(diag) && diag[j].T == diag[i].T {
			j++
		}
		if j-i > 1 {
			same := true
			for k := i + 1; k < j; k++ {
				if math.Float64bits(diag[k].V) != math.Float64bits(diag[i].V) {
					same = false
					break
				}
			}
			if same {
				m.dupTSIdentical.observe(1, "%s: series %s duplicate timestamp %d ms with identical value %s",
					m.fileName, labelsStr, diag[i].T, formatValueBits(diag[i].V))
			} else {
				k := i + 1
				for k < j && math.Float64bits(diag[k].V) == math.Float64bits(diag[i].V) {
					k++
				}
				m.dupTSConflict.observe(1, "%s: series %s duplicate timestamp %d ms: value %s vs %s (later wins)",
					m.fileName, labelsStr, diag[i].T, formatValueBits(diag[i].V), formatValueBits(diag[k].V))
			}
		}
		i = j
	}
}

// observeLabelSet counts duplicate label sets within one file and series that
// collide after empty-valued labels are dropped (different raw label sets,
// same canonical label set).
func (m *fileMeasure) observeLabelSet(rawSig, labelsStr string) {
	if prev, ok := m.seenSeries[labelsStr]; ok {
		if prev == rawSig {
			m.dupLabelSets.observe(1, "%s: duplicate label set %s", m.fileName, labelsStr)
		} else {
			m.labelCollisions.observe(1, "%s: label sets %s and %s collide as %s after dropping empty-valued labels",
				m.fileName, prev, rawSig, labelsStr)
		}
		return
	}
	m.seenSeries[labelsStr] = rawSig
}

func (m *fileMeasure) addGap(family string, gapMs int64) {
	if gapMs <= 0 {
		return
	}
	fg := m.familyGaps[family]
	if fg == nil {
		fg = map[int64]int64{}
		m.familyGaps[family] = fg
	}
	fg[gapMs]++
}

func (m *fileMeasure) noteSample(f float64, t int64) {
	if m == nil {
		return
	}
	if diff := f*1000 - float64(t); diff > 1e-6 || diff < -1e-6 {
		m.subMs++
	}
	m.sampleCount++
	if !m.hasSamples {
		m.minT, m.maxT, m.hasSamples = t, t, true
		return
	}
	if t < m.minT {
		m.minT = t
	}
	if t > m.maxT {
		m.maxT = t
	}
}

// pooledFamilyGaps adds this file's gap histograms into pool.
func (m *fileMeasure) pooledFamilyGaps(pool map[string]map[int64]int64) {
	for fam, gaps := range m.familyGaps {
		dst := pool[fam]
		if dst == nil {
			dst = map[int64]int64{}
			pool[fam] = dst
		}
		for gap, n := range gaps {
			dst[gap] += n
		}
	}
}

// ownMedian returns the median gap in seconds for the file's metric's family.
func (m *fileMeasure) ownMedian(family string) (float64, bool) {
	gaps := m.familyGaps[family]
	med, total, ok := medianSeconds(gaps)
	if !ok || total == 0 {
		return 0, false
	}
	return med, true
}

// indexDiagnostics is collected across the whole startup measuring pass and
// printed at startup.
type indexDiagnostics struct {
	ignored          []ignoredMember
	zeroSampleGroups []string
	subMs            int64
	earlyFiles       diagGroup

	// Within-file and cross-chunk duplicate/conflict statistics.
	dupTSIdentical      diagGroup
	dupTSConflict       diagGroup
	outOfOrder          diagGroup
	dupLabelSets        diagGroup
	dupJSONKeys         diagGroup
	invalidUTF8         diagGroup
	labelCollisions     diagGroup
	malformedSeries     diagGroup
	crossChunkIdentical int64
	crossChunkConflict  diagGroup
}

func mergeDiag(dst *diagGroup, src diagGroup) {
	if src.Count == 0 {
		return
	}
	dst.Count += src.Count
	for _, ex := range src.Examples {
		if len(dst.Examples) >= maxDiagExamples {
			break
		}
		dst.Examples = append(dst.Examples, ex)
	}
}

// banner prints the startup banner: supported endpoints and the real counts
// measured by the full index pass.
func (idx *exportIndex) banner(w io.Writer) {
	cov := "none"
	if idx.hasCoverage {
		cov = fmt.Sprintf("%s .. %s",
			time.UnixMilli(idx.coverageFrom).UTC().Format(time.RFC3339),
			time.UnixMilli(idx.coverageTo).UTC().Format(time.RFC3339))
	}
	fmt.Fprintln(w, "export-prom: endpoints: /api/v1/query, /api/v1/query_range")
	fmt.Fprintf(w, "export-prom: export: %d metrics, %d files, %d chunks, %d series, %d samples; coverage %s\n",
		len(idx.names), idx.totalFiles, len(idx.chunkStarts), idx.totalSeries, idx.totalSamples, cov)
}

func writeDiagGroup(w io.Writer, label string, d diagGroup) {
	fmt.Fprintf(w, "export-prom: %s: %d\n", label, d.Count)
	for _, ex := range d.Examples {
		fmt.Fprintf(w, "  %s\n", ex)
	}
}

// report prints the startup measuring-pass diagnostics. It is written after
// the index pass, before the server starts serving, and by --preflight.
func (idx *exportIndex) report(w io.Writer) {
	fams := make([]string, 0, len(idx.familyIntervals))
	for fam := range idx.familyIntervals {
		fams = append(fams, fam)
	}
	sort.Strings(fams)
	if len(fams) == 0 {
		fmt.Fprintln(w, "export-prom: measured scrape intervals: none")
	} else {
		parts := make([]string, 0, len(fams))
		for _, fam := range fams {
			parts = append(parts, fmt.Sprintf("%s=%ss", fam, formatG(idx.familyIntervals[fam])))
		}
		fmt.Fprintf(w, "export-prom: measured scrape intervals: %s\n", strings.Join(parts, " "))
	}

	// Chunks whose own median interval differs from their family's pooled
	// median by more than a factor of two.
	var deviations []string
	keys := make([]string, 0, len(idx.groups))
	for k := range idx.groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, ref := range idx.groups[k].chunks {
			if !ref.hasOwnMedian {
				continue
			}
			pooled, ok := idx.familyIntervals[ref.family]
			if !ok || pooled <= 0 {
				continue
			}
			if ref.ownMedian > 2*pooled || pooled > 2*ref.ownMedian {
				deviations = append(deviations, fmt.Sprintf("  %s: own median %ss vs pooled %ss for family %s (>2x)",
					ref.raw, formatG(ref.ownMedian), formatG(pooled), ref.family))
			}
		}
	}
	if len(deviations) > 0 {
		fmt.Fprintf(w, "export-prom: chunks whose median scrape interval differs from the pooled one by >2x (%d):\n", len(deviations))
		for _, d := range deviations {
			fmt.Fprintln(w, d)
		}
	}

	if len(idx.diagnostics.ignored) > 0 {
		fmt.Fprintf(w, "export-prom: ignored members (%d):\n", len(idx.diagnostics.ignored))
		for _, im := range idx.diagnostics.ignored {
			fmt.Fprintf(w, "  %s (%d bytes): %s\n", im.Name, im.Size, im.Reason)
		}
	}
	if len(idx.diagnostics.zeroSampleGroups) > 0 {
		fmt.Fprintf(w, "export-prom: metric groups with zero samples (%d): %s\n",
			len(idx.diagnostics.zeroSampleGroups), strings.Join(idx.diagnostics.zeroSampleGroups, ", "))
	}
	if idx.diagnostics.subMs > 0 {
		fmt.Fprintf(w, "export-prom: sub-millisecond sample timestamps: %d\n", idx.diagnostics.subMs)
	}
	if idx.diagnostics.earlyFiles.Count > 0 {
		fmt.Fprintf(w, "export-prom: files with samples before their file-name start: %d\n", idx.diagnostics.earlyFiles.Count)
		for _, ex := range idx.diagnostics.earlyFiles.Examples {
			fmt.Fprintf(w, "  %s\n", ex)
		}
	}

	// Conflict and duplicate surface: totals always, examples up to 5 each.
	writeDiagGroup(w, "within-file duplicate timestamps (identical values)", idx.diagnostics.dupTSIdentical)
	writeDiagGroup(w, "within-file duplicate timestamps (conflicting values)", idx.diagnostics.dupTSConflict)
	writeDiagGroup(w, "out-of-order samples", idx.diagnostics.outOfOrder)
	writeDiagGroup(w, "duplicate label sets within a file", idx.diagnostics.dupLabelSets)
	fmt.Fprintf(w, "export-prom: cross-chunk overlapping samples (identical values): %d\n", idx.diagnostics.crossChunkIdentical)
	writeDiagGroup(w, "cross-chunk overlapping samples (conflicting values)", idx.diagnostics.crossChunkConflict)
	writeDiagGroup(w, "duplicate JSON label keys (last key wins)", idx.diagnostics.dupJSONKeys)
	writeDiagGroup(w, "label collisions after dropping empty-valued labels", idx.diagnostics.labelCollisions)
	writeDiagGroup(w, "invalid UTF-8 label strings normalized", idx.diagnostics.invalidUTF8)
	writeDiagGroup(w, "malformed series (missing values or using value)", idx.diagnostics.malformedSeries)
}
