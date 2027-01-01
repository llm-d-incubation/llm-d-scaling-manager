package main

import (
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/prometheus/model/labels"
)

// chunkFileRe is the converter's file-name pattern (promjson-to-openmetrics.py:44).
var chunkFileRe = regexp.MustCompile(`^([^.]+)\.(\d+)\.json$`)

// chunkLikeRe matches names that look like a metric chunk file case-insensitively
// or carry an extra suffix after .json (e.g. METRIC.123.JSON, METRIC.123.json.gz).
var chunkLikeRe = regexp.MustCompile(`(?i)^[^.]+\.\d+\.json($|\.)`)

type logicalMember struct {
	logical string // basename, e.g. METRIC.CHUNKSTART.json
	raw     string // name in the source
	size    int64
}

// normalizeMembers applies the export's member-name rules: skip macOS ._*
// files, ignore non-.json members, require all .json members at one directory
// level (root or one top-level folder, e.g. planner-export/), and require the
// converter's basename pattern. Every ignored member is returned with its size
// and reason; a member that looks like a metric chunk file but is not named
// METRIC.CHUNKSTART.json is refused, so a case variant or extra suffix cannot
// silently drop data.
func normalizeMembers(members []sourceMember) ([]logicalMember, []ignoredMember, error) {
	type rawJSON struct {
		raw  string
		base string
		dir  string
		size int64
	}
	var jsons []rawJSON
	var ignored []ignoredMember
	dirs := map[string]bool{}
	for _, m := range members {
		name := strings.TrimPrefix(m.Name, "./")
		base := path.Base(name)
		if strings.HasPrefix(base, "._") {
			ignored = append(ignored, ignoredMember{Name: m.Name, Size: m.Size, Reason: "macOS AppleDouble file"})
			continue
		}
		if !strings.HasSuffix(base, ".json") {
			if chunkLikeRe.MatchString(base) {
				return nil, nil, fmt.Errorf("%s looks like a metric chunk file but is not named "+
					"METRIC.CHUNKSTART.json (use lowercase .json with no extra suffix)", m.Name)
			}
			ignored = append(ignored, ignoredMember{Name: m.Name, Size: m.Size, Reason: "not a .json file"})
			continue
		}
		dir := path.Dir(name)
		if dir == "." {
			dir = ""
		}
		if strings.HasPrefix(name, "/") || dir == ".." || strings.HasPrefix(dir, "../") ||
			strings.Contains(dir, "../") || strings.Contains(dir, "/") {
			return nil, nil, fmt.Errorf("export JSON member %q is nested too deep; put the export files "+
				"at the archive root or under one top-level folder", m.Name)
		}
		dirs[dir] = true
		jsons = append(jsons, rawJSON{raw: m.Name, base: base, dir: dir, size: m.Size})
	}
	if len(jsons) == 0 {
		return nil, ignored, errors.New("no planner-export JSON files found")
	}
	if len(dirs) > 1 {
		names := make([]string, 0, len(dirs))
		for d := range dirs {
			if d == "" {
				d = "."
			}
			names = append(names, d)
		}
		sort.Strings(names)
		return nil, nil, fmt.Errorf("export JSON members are in more than one directory (%s); "+
			"put them at the root or under one top-level folder", strings.Join(names, ", "))
	}
	out := make([]logicalMember, 0, len(jsons))
	seen := map[string]bool{}
	for _, j := range jsons {
		logical := j.base
		// dir is either "" or the single top-level folder; the basename is the
		// logical name in both cases.
		if seen[logical] {
			return nil, nil, fmt.Errorf("duplicate export member %q", logical)
		}
		seen[logical] = true
		out = append(out, logicalMember{logical: logical, raw: j.raw, size: j.size})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].logical < out[b].logical })
	return out, ignored, nil
}

type chunkRef struct {
	logical string
	raw     string
	startMs int64 // file-name chunk start (ms)
	minT    int64 // measured minimum sample timestamp (ms); valid when samples > 0
	maxT    int64 // measured maximum sample timestamp (ms); valid when samples > 0
	samples int64 // measured sample count in this file
	series  int   // measured series count in this file
	size    int64

	family       string
	ownMedian    float64
	hasOwnMedian bool
}

type metricIndex struct {
	name    string // JSON __name__
	fileKey string // file-name metric part (: written as _)
	chunks  []chunkRef
}

type groupInfo struct {
	fileKey string
	name    string // JSON __name__ ("" when every chunk of the group is empty)
	chunks  []chunkRef
}

type exportIndex struct {
	label         string
	metrics       map[string]*metricIndex
	names         []string
	groups        map[string]*groupInfo
	chunkStarts   []int64 // ms, sorted unique file-name chunk starts
	totalFiles    int
	totalSeries   int
	totalSamples  int64
	coverageFrom  int64
	coverageTo    int64
	hasCoverage   bool
	indexDuration time.Duration

	familyIntervals map[string]float64 // family -> pooled median gap (seconds)
	diagnostics     indexDiagnostics
}

type indexJob struct {
	group   string
	lm      logicalMember
	startMs int64
}

type indexScanResult struct {
	metric      string
	seriesCount int
	sampleCount int64
	minT        int64
	maxT        int64
	hasSamples  bool
	measure     *fileMeasure
	series      []compactSeries
	err         error
}

// scanIndexFile streams one metric file once, validating it with the
// converter's content checks, recording its measured sample extent, counts and
// gap statistics, and building its compact samples for cross-chunk checks.
func scanIndexFile(src exportSource, raw string) (indexScanResult, error) {
	rc, err := src.Open(raw)
	if err != nil {
		return indexScanResult{}, err
	}
	defer rc.Close()
	m := newFileMeasure(raw)
	parsed, err := parseMemberStream(rc, streamOptions{
		wantSamples: true,
		wantLabels:  true,
		measure:     m,
		fileName:    raw,
	})
	if err != nil {
		return indexScanResult{}, err
	}
	return indexScanResult{
		metric:      parsed.Metric,
		seriesCount: parsed.SeriesCount,
		sampleCount: m.sampleCount,
		minT:        m.minT,
		maxT:        m.maxT,
		hasSamples:  m.hasSamples,
		measure:     m,
		series:      parsed.Series,
	}, nil
}

// buildIndex is the startup measuring pass with the default decode concurrency.
func buildIndex(src exportSource, label string, allowMissing bool, logw io.Writer) (*exportIndex, error) {
	return buildIndexWithDecodes(src, label, allowMissing, 4, logw)
}

// buildIndexWithDecodes is the startup measuring pass: it reads every metric
// file once, streaming, in bounded parallelism (maxDecodes). It validates the
// converter's file-level checks on every file, drains each member to EOF
// (catching trailing bytes and zip CRC errors), records each file's measured
// sample range, counts and gap statistics, pools the gap histogram over all
// files exactly like the converter's lookback rule, and counts cross-chunk
// overlaps. Only per-file numbers and a bounded sliding window of compact
// chunks are kept.
func buildIndexWithDecodes(src exportSource, label string, allowMissing bool, maxDecodes int, logw io.Writer) (*exportIndex, error) {
	start := time.Now()
	members, err := src.List()
	if err != nil {
		return nil, err
	}
	lm, ignored, err := normalizeMembers(members)
	if err != nil {
		return nil, err
	}
	type parsedName struct {
		lm  logicalMember
		key string
		sec int64
	}
	byKey := map[string]map[int64]parsedName{}
	startSet := map[int64]bool{}
	for _, m := range lm {
		mm := chunkFileRe.FindStringSubmatch(m.logical)
		if mm == nil {
			return nil, fmt.Errorf("%s is not named METRIC.CHUNKSTART.json, so a chunk missing "+
				"beside it cannot be found; give it the name the guide's fetch gives", m.raw)
		}
		sec, err := strconv.ParseInt(mm[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: invalid chunk start %q: %w", m.raw, mm[2], err)
		}
		key := mm[1]
		if byKey[key] == nil {
			byKey[key] = map[int64]parsedName{}
		}
		if _, dup := byKey[key][sec]; dup {
			return nil, fmt.Errorf("%s: duplicate chunk start %d for metric group %s", m.raw, sec, key)
		}
		byKey[key][sec] = parsedName{lm: m, key: key, sec: sec}
		startSet[sec] = true
	}

	startsSec := make([]int64, 0, len(startSet))
	for s := range startSet {
		startsSec = append(startsSec, s)
	}
	sort.Slice(startsSec, func(a, b int) bool { return startsSec[a] < startsSec[b] })

	// Missing-chunk check, as the converter's check_chunks (promjson-to-openmetrics.py:80-93).
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	type missingKey struct {
		group    string
		startSec int64
	}
	var missing []missingKey
	var missingNames []string
	for _, k := range keys {
		for _, s := range startsSec {
			if _, ok := byKey[k][s]; !ok {
				missing = append(missing, missingKey{group: k, startSec: s})
				missingNames = append(missingNames, fmt.Sprintf("%s.%d", k, s))
			}
		}
	}
	if len(missing) > 0 && !allowMissing {
		shown := missingNames
		more := ""
		if len(shown) > 5 {
			shown = shown[:5]
			more = fmt.Sprintf(" and %d more", len(missing)-len(shown))
		}
		return nil, fmt.Errorf("%d chunks have no file: %s%s; fetch them again",
			len(missing), strings.Join(shown, ", "), more)
	}

	// Read every metric file once, in bounded parallelism, streaming each
	// result to an in-order collector that keeps only per-file numbers and the
	// current metric group's state.
	jobs := make([]indexJob, 0, len(lm))
	for _, k := range keys {
		for _, s := range startsSec {
			pm, ok := byKey[k][s]
			if !ok {
				continue
			}
			jobs = append(jobs, indexJob{group: k, lm: pm.lm, startMs: s * 1000})
		}
	}

	idx := &exportIndex{
		label:           label,
		metrics:         map[string]*metricIndex{},
		groups:          map[string]*groupInfo{},
		totalFiles:      len(lm),
		chunkStarts:     make([]int64, 0, len(startsSec)),
		familyIntervals: map[string]float64{},
	}
	idx.diagnostics.ignored = ignored
	for _, s := range startsSec {
		idx.chunkStarts = append(idx.chunkStarts, s*1000)
	}
	pooledGaps := map[string]map[int64]int64{}

	type groupBuild struct {
		key            string
		name           string
		chunks         []chunkRef
		seriesLast     map[string]int64
		window         []*compactChunk
		droppedMaxMaxT int64
		orderViolation bool
		crossIdentical int64
		crossConflict  diagGroup
	}
	var cur *groupBuild
	finalizeGroup := func() error {
		if cur == nil {
			return nil
		}
		ident, conf := cur.crossIdentical, cur.crossConflict
		if cur.orderViolation {
			var err error
			ident, conf, err = compareGroupChunks(src, cur.chunks)
			if err != nil {
				return err
			}
		}
		idx.diagnostics.crossChunkIdentical += ident
		mergeDiag(&idx.diagnostics.crossChunkConflict, conf)
		g := &groupInfo{fileKey: cur.key, name: cur.name, chunks: cur.chunks}
		idx.groups[cur.key] = g
		var totalSamples int64
		for i := range g.chunks {
			totalSamples += g.chunks[i].samples
		}
		if totalSamples == 0 {
			name := g.name
			if name == "" {
				name = g.fileKey
			}
			idx.diagnostics.zeroSampleGroups = append(idx.diagnostics.zeroSampleGroups, name)
		}
		if g.name != "" {
			if prev, dup := idx.metrics[g.name]; dup {
				return fmt.Errorf("file-name metric groups %q and %q both name the metric %q; "+
					"rename the export files so each metric has one group", prev.fileKey, g.fileKey, g.name)
			}
			idx.metrics[g.name] = &metricIndex{name: g.name, fileKey: g.fileKey, chunks: g.chunks}
			idx.names = append(idx.names, g.name)
		}
		cur = nil
		return nil
	}

	processJob := func(job indexJob, res indexScanResult) error {
		if res.err != nil {
			return fmt.Errorf("%s: %w", job.lm.raw, res.err)
		}
		if job.group != "" && (cur == nil || cur.key != job.group) {
			if err := finalizeGroup(); err != nil {
				return err
			}
			cur = &groupBuild{key: job.group, seriesLast: map[string]int64{}, droppedMaxMaxT: -1 << 62}
		}
		if res.metric != "" {
			if cur.name == "" {
				cur.name = res.metric
			} else if res.metric != cur.name {
				return fmt.Errorf("%s: series __name__ %q does not match this metric's name %q",
					job.lm.raw, res.metric, cur.name)
			}
		}
		idx.totalSeries += res.seriesCount
		idx.totalSamples += res.sampleCount
		ref := chunkRef{
			logical: job.lm.logical,
			raw:     job.lm.raw,
			startMs: job.startMs,
			minT:    res.minT,
			maxT:    res.maxT,
			samples: res.sampleCount,
			series:  res.seriesCount,
			size:    job.lm.size,
		}
		if res.metric != "" {
			fam := metricFamily(res.metric)
			ref.family = fam
			if res.measure != nil {
				if med, ok := res.measure.ownMedian(fam); ok {
					ref.ownMedian = med
					ref.hasOwnMedian = true
				}
				res.measure.pooledFamilyGaps(pooledGaps)
			}
			// Boundary gaps between this file's series and the previous
			// chunk's samples of the same series in this metric group, so the
			// pooled histogram covers gaps spanning chunk boundaries as the
			// converter's all-files merge does.
			if res.hasSamples {
				for i := range res.series {
					cs := &res.series[i]
					if cs.numSamples == 0 {
						continue
					}
					key := cs.lset.key
					if prev, ok := cur.seriesLast[key]; ok && cs.minT > prev {
						fg := pooledGaps[fam]
						if fg == nil {
							fg = map[int64]int64{}
							pooledGaps[fam] = fg
						}
						fg[cs.minT-prev]++
					}
					if prev, ok := cur.seriesLast[key]; !ok || cs.maxT > prev {
						cur.seriesLast[key] = cs.maxT
					}
				}
			}
		}
		if res.hasSamples {
			if !idx.hasCoverage {
				idx.coverageFrom, idx.coverageTo, idx.hasCoverage = res.minT, res.maxT, true
			} else {
				if res.minT < idx.coverageFrom {
					idx.coverageFrom = res.minT
				}
				if res.maxT > idx.coverageTo {
					idx.coverageTo = res.maxT
				}
			}
			if res.minT < job.startMs {
				idx.diagnostics.earlyFiles.observe(1, "%s: first sample %d is %d ms before the file-name start %d",
					job.lm.raw, res.minT, job.startMs-res.minT, job.startMs)
			}
		}
		if m := res.measure; m != nil {
			idx.diagnostics.subMs += m.subMs
			mergeDiag(&idx.diagnostics.dupTSIdentical, m.dupTSIdentical)
			mergeDiag(&idx.diagnostics.dupTSConflict, m.dupTSConflict)
			mergeDiag(&idx.diagnostics.outOfOrder, m.outOfOrder)
			mergeDiag(&idx.diagnostics.dupLabelSets, m.dupLabelSets)
			mergeDiag(&idx.diagnostics.dupJSONKeys, m.dupJSONKeys)
			mergeDiag(&idx.diagnostics.invalidUTF8, m.invalidUTF8)
			mergeDiag(&idx.diagnostics.labelCollisions, m.labelCollisions)
			mergeDiag(&idx.diagnostics.malformedSeries, m.malformedSeries)
		}
		c := newCompactChunk(ref, res.series, res.hasSamples, res.minT, res.maxT)
		if err := processWindow(&cur.window, &cur.droppedMaxMaxT, &cur.orderViolation,
			&cur.crossIdentical, &cur.crossConflict, c); err != nil {
			return err
		}
		cur.chunks = append(cur.chunks, ref)
		return nil
	}

	runPass := func() error {
		if len(jobs) == 0 {
			return finalizeGroup()
		}
		workers := maxDecodes
		if workers < 1 {
			workers = 1
		}
		if workers > len(jobs) {
			workers = len(jobs)
		}
		if logw != nil {
			fmt.Fprintf(logw, "export-prom: indexing %d files...\n", len(jobs))
		}
		const progressEvery = 1000
		var doneCount atomic.Int64
		var logMu sync.Mutex
		jobsCh := make(chan int)
		resCh := make(chan orderedScan)
		done := make(chan struct{})
		var closeOnce sync.Once
		cancel := func() { closeOnce.Do(func() { close(done) }) }
		var wg sync.WaitGroup
		go func() {
			defer close(jobsCh)
			for ji := range jobs {
				select {
				case jobsCh <- ji:
				case <-done:
					return
				}
			}
		}()
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ji := range jobsCh {
					res, err := scanIndexFile(src, jobs[ji].lm.raw)
					if err != nil {
						res = indexScanResult{err: err}
					}
					n := doneCount.Add(1)
					if logw != nil && (n%progressEvery == 0 || n == int64(len(jobs))) {
						logMu.Lock()
						fmt.Fprintf(logw, "export-prom: indexing: %d/%d files\n", n, len(jobs))
						logMu.Unlock()
					}
					select {
					case resCh <- orderedScan{ji: ji, res: res}:
					case <-done:
						return
					}
				}
			}()
		}
		go func() {
			wg.Wait()
			close(resCh)
		}()

		pending := map[int]indexScanResult{}
		next := 0
		var firstErr error
		for osr := range resCh {
			if firstErr != nil {
				continue
			}
			pending[osr.ji] = osr.res
			for {
				res, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				job := jobs[next]
				next++
				if err := processJob(job, res); err != nil {
					firstErr = err
					cancel()
					break
				}
			}
		}
		if firstErr != nil {
			return firstErr
		}
		if next != len(jobs) {
			return fmt.Errorf("internal: index pass processed %d of %d files", next, len(jobs))
		}
		return finalizeGroup()
	}

	if err := runPass(); err != nil {
		return nil, err
	}

	if len(missing) > 0 && logw != nil {
		for _, mk := range missing {
			fromMs, toMs := missingChunkRange(idx.groups[mk.group], mk.startSec*1000)
			from := time.UnixMilli(fromMs).UTC()
			to := time.UnixMilli(toMs).UTC()
			fmt.Fprintf(logw, "export-prom: missing chunk %s.%d (allowed): uncovered time %d..%d (%s .. %s)\n",
				mk.group, mk.startSec, fromMs/1000, toMs/1000, from.Format(time.RFC3339), to.Format(time.RFC3339))
		}
	}
	idx.familyIntervals = computeFamilyIntervals(pooledGaps)
	sort.Strings(idx.names)
	idx.indexDuration = time.Since(start)
	return idx, nil
}

type orderedScan struct {
	ji  int
	res indexScanResult
}

// missingChunkRange returns the uncovered time range for a missing chunk,
// bounded by the measured extrema of the group's neighbouring existing chunks
// (or the nominal file-name start when no neighbour has samples).
func missingChunkRange(g *groupInfo, startMs int64) (fromMs, toMs int64) {
	if g == nil {
		return startMs, startMs
	}
	var prev, next *chunkRef
	for i := range g.chunks {
		ref := &g.chunks[i]
		if ref.startMs < startMs {
			prev = ref
		} else if ref.startMs > startMs && next == nil {
			next = ref
		}
	}
	switch {
	case prev != nil && next != nil:
		fromMs, toMs = prev.maxT, next.minT
		if prev.samples == 0 {
			fromMs = startMs
		}
		if next.samples == 0 {
			toMs = startMs
		}
	case next != nil:
		fromMs, toMs = startMs, next.minT
		if next.samples == 0 {
			toMs = startMs
		}
	case prev != nil:
		fromMs, toMs = prev.maxT, startMs
		if prev.samples == 0 {
			fromMs = startMs
		}
	default:
		fromMs, toMs = startMs, startMs
	}
	if toMs < fromMs {
		toMs = fromMs
	}
	return fromMs, toMs
}

func computeFamilyIntervals(pooledGaps map[string]map[int64]int64) map[string]float64 {
	out := map[string]float64{}
	for fam, gaps := range pooledGaps {
		med, total, ok := medianSeconds(gaps)
		if ok && total > 0 {
			out[fam] = med
		}
	}
	return out
}

// validateHeader applies the converter's header-level checks.
func validateHeader(info headerInfo) error {
	if info.Status != "success" {
		msg := info.Error
		if msg == "" {
			msg = "no status"
		}
		return fmt.Errorf("the query did not succeed: %s", msg)
	}
	if info.ResultType != "matrix" {
		return fmt.Errorf("resultType is %q, not 'matrix'; ask an instant query with a range selector, metric{...}[RANGE]", info.ResultType)
	}
	if !info.Empty && info.FirstName == "" {
		return errors.New("a series has no __name__; select the metric by name, not by a function of it")
	}
	if info.HasHist {
		return fmt.Errorf("%s has native histogram samples, which cannot be served; use a TSDB snapshot for this window", info.FirstName)
	}
	return nil
}

func readHeaderFromSource(src exportSource, name string, size int64) (headerInfo, error) {
	const (
		prefix      = 16384
		retryPrefix = 256 << 10
	)
	data, truncated, err := readMemberPrefix(src, name, size, prefix)
	if err != nil {
		return headerInfo{}, err
	}
	info, err := parseHeader(data)
	if err == nil {
		return info, nil
	}
	if errors.Is(err, errTruncated) && truncated {
		data, truncated, err = readMemberPrefix(src, name, size, retryPrefix)
		if err != nil {
			return headerInfo{}, err
		}
		info, err = parseHeader(data)
		if err == nil {
			return info, nil
		}
	}
	if errors.Is(err, errTruncated) && truncated {
		full, err2 := readMemberAll(src, name)
		if err2 != nil {
			return headerInfo{}, err2
		}
		info, err = parseHeader(full)
		if err == nil {
			return info, nil
		}
	}
	return headerInfo{}, err
}

// metricCandidates returns the indexed metric names that match all __name__
// matchers (all names when there is no __name__ matcher).
func (idx *exportIndex) metricCandidates(matchers []*labels.Matcher) []string {
	var nameMatchers []*labels.Matcher
	var eqVals []string
	for _, m := range matchers {
		if m.Name != "__name__" {
			continue
		}
		nameMatchers = append(nameMatchers, m)
		if m.Type == labels.MatchEqual {
			eqVals = append(eqVals, m.Value)
		}
	}
	if len(nameMatchers) == 0 {
		return idx.names
	}
	matchesAll := func(name string) bool {
		for _, m := range nameMatchers {
			if !m.Matches(name) {
				return false
			}
		}
		return true
	}
	if len(eqVals) > 0 {
		out := make([]string, 0, len(eqVals))
		for _, v := range eqVals {
			if _, ok := idx.metrics[v]; !ok {
				continue
			}
			if matchesAll(v) {
				out = append(out, v)
			}
		}
		sort.Strings(out)
		return out
	}
	out := make([]string, 0, len(idx.names))
	for _, n := range idx.names {
		if matchesAll(n) {
			out = append(out, n)
		}
	}
	return out
}
