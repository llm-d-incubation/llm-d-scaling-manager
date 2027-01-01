package main

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/prometheus/prometheus/model/labels"
)

// A hand-written scanner for the planner-export JSON shape:
//
//	{"status":"success","data":{"resultType":"matrix","result":
//	  [{"metric":{"__name__":"...",...},"values":[[ts,"val"],...]}, ...]}}
//
// It reads a member on demand and can skip unknown keys (an extra
// data.analysis object is present in observed exports). Malformed input
// panics with parseError; a buffer that ends early panics with truncated,
// which lets the header reader retry with a full read.

type parseError struct{ msg string }

type truncated struct{}

type scanner struct {
	b []byte
	i int
}

func (s *scanner) failf(format string, a ...any) {
	panic(parseError{msg: fmt.Sprintf(format, a...)})
}

func (s *scanner) ws() {
	for s.i < len(s.b) {
		switch s.b[s.i] {
		case ' ', '\t', '\n', '\r':
			s.i++
		default:
			return
		}
	}
}

func (s *scanner) need() byte {
	s.ws()
	if s.i >= len(s.b) {
		panic(truncated{})
	}
	return s.b[s.i]
}

func (s *scanner) expect(c byte) {
	if got := s.need(); got != c {
		s.failf("invalid JSON: expected %q at byte %d, found %q", c, s.i, got)
	}
	s.i++
}

func (s *scanner) expectLiteral(lit string) {
	s.ws()
	if s.i+len(lit) > len(s.b) {
		if len(lit) > len(s.b)-s.i && s.i < len(s.b) {
			// Could be a prefix of the literal or truncation.
			rest := s.b[s.i:]
			if len(rest) < len(lit) {
				for j := 0; j < len(rest); j++ {
					if rest[j] != lit[j] {
						s.failf("invalid JSON literal at byte %d", s.i)
					}
				}
				panic(truncated{})
			}
		}
		panic(truncated{})
	}
	if string(s.b[s.i:s.i+len(lit)]) != lit {
		s.failf("invalid JSON: expected %s at byte %d", lit, s.i)
	}
	s.i += len(lit)
}

func (s *scanner) parseHex4() rune {
	if s.i+4 > len(s.b) {
		panic(truncated{})
	}
	var r rune
	for j := 0; j < 4; j++ {
		c := s.b[s.i+j]
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			r |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			r |= rune(c-'A') + 10
		default:
			s.failf("invalid JSON unicode escape at byte %d", s.i)
		}
	}
	s.i += 4
	return r
}

// parseString reads a JSON string, decoding escapes.
func (s *scanner) parseString() string {
	s.ws()
	if s.i >= len(s.b) {
		panic(truncated{})
	}
	if s.b[s.i] != '"' {
		s.failf("invalid JSON: expected string at byte %d", s.i)
	}
	s.i++
	start := s.i
	for s.i < len(s.b) {
		c := s.b[s.i]
		if c == '"' {
			out := string(s.b[start:s.i])
			s.i++
			return out
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			s.failf("invalid JSON: control character in string at byte %d", s.i)
		}
		s.i++
	}
	buf := make([]byte, 0, s.i-start+16)
	buf = append(buf, s.b[start:s.i]...)
	for {
		if s.i >= len(s.b) {
			panic(truncated{})
		}
		c := s.b[s.i]
		switch {
		case c == '"':
			s.i++
			return string(buf)
		case c == '\\':
			s.i++
			if s.i >= len(s.b) {
				panic(truncated{})
			}
			e := s.b[s.i]
			s.i++
			switch e {
			case '"', '\\', '/':
				buf = append(buf, e)
			case 'b':
				buf = append(buf, '\b')
			case 'f':
				buf = append(buf, '\f')
			case 'n':
				buf = append(buf, '\n')
			case 'r':
				buf = append(buf, '\r')
			case 't':
				buf = append(buf, '\t')
			case 'u':
				r := s.parseHex4()
				if utf16.IsSurrogate(r) {
					if s.i+1 < len(s.b) && s.b[s.i] == '\\' && s.b[s.i+1] == 'u' {
						save := s.i
						s.i += 2
						r2 := s.parseHex4()
						if dec := utf16.DecodeRune(r, r2); dec != utf8.RuneError {
							buf = utf8.AppendRune(buf, dec)
							continue
						}
						s.i = save
					}
					buf = utf8.AppendRune(buf, utf8.RuneError)
				} else {
					buf = utf8.AppendRune(buf, r)
				}
			default:
				s.failf("invalid JSON escape \\%c", e)
			}
		case c < 0x20:
			s.failf("invalid JSON: control character in string at byte %d", s.i)
		default:
			buf = append(buf, c)
			s.i++
		}
	}
}

// skipString skips a JSON string without decoding it.
func (s *scanner) skipString() {
	s.ws()
	if s.i >= len(s.b) {
		panic(truncated{})
	}
	if s.b[s.i] != '"' {
		s.failf("invalid JSON: expected string at byte %d", s.i)
	}
	s.i++
	for s.i < len(s.b) {
		c := s.b[s.i]
		if c == '"' {
			s.i++
			return
		}
		if c == '\\' {
			s.i += 2
			continue
		}
		if c < 0x20 {
			s.failf("invalid JSON: control character in string at byte %d", s.i)
		}
		s.i++
	}
	panic(truncated{})
}

// parseNumberToken returns the raw JSON number token.
func (s *scanner) parseNumberToken() []byte {
	s.ws()
	if s.i >= len(s.b) {
		panic(truncated{})
	}
	start := s.i
	if s.b[s.i] == '-' {
		s.i++
	}
	digits := 0
	for s.i < len(s.b) && s.b[s.i] >= '0' && s.b[s.i] <= '9' {
		s.i++
		digits++
	}
	if digits == 0 {
		s.failf("invalid JSON: expected number at byte %d", start)
	}
	if s.i < len(s.b) && s.b[s.i] == '.' {
		s.i++
		frac := 0
		for s.i < len(s.b) && s.b[s.i] >= '0' && s.b[s.i] <= '9' {
			s.i++
			frac++
		}
		if frac == 0 {
			s.failf("invalid JSON: expected digits after '.' at byte %d", s.i)
		}
	}
	if s.i < len(s.b) && (s.b[s.i] == 'e' || s.b[s.i] == 'E') {
		s.i++
		if s.i < len(s.b) && (s.b[s.i] == '+' || s.b[s.i] == '-') {
			s.i++
		}
		exp := 0
		for s.i < len(s.b) && s.b[s.i] >= '0' && s.b[s.i] <= '9' {
			s.i++
			exp++
		}
		if exp == 0 {
			s.failf("invalid JSON: expected exponent digits at byte %d", s.i)
		}
	}
	return s.b[start:s.i]
}

func (s *scanner) skipNumber() {
	s.parseNumberToken()
}

// parseFloatBytes parses a JSON number/float token. The slice must stay alive
// for the call (it does: it points into the member buffer).
func parseFloatBytes(raw []byte) float64 {
	if len(raw) == 0 {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(unsafe.String(unsafe.SliceData(raw), len(raw)), 64)
	if err != nil {
		panic(parseError{msg: fmt.Sprintf("invalid number %q", string(raw))})
	}
	return f
}

// skipValue skips any JSON value.
func (s *scanner) skipValue() {
	switch s.need() {
	case '{':
		s.i++
		s.ws()
		if s.i < len(s.b) && s.b[s.i] == '}' {
			s.i++
			return
		}
		for {
			s.skipString()
			s.expect(':')
			s.skipValue()
			switch s.need() {
			case ',':
				s.i++
			case '}':
				s.i++
				return
			default:
				s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
			}
		}
	case '[':
		s.i++
		s.skipArrayBody()
	case '"':
		s.skipString()
	case 't':
		s.expectLiteral("true")
	case 'f':
		s.expectLiteral("false")
	case 'n':
		s.expectLiteral("null")
	default:
		s.skipNumber()
	}
}

// skipArrayBody skips the body of an array whose '[' has already been
// consumed, including its closing ']'.
func (s *scanner) skipArrayBody() {
	s.ws()
	if s.i >= len(s.b) {
		panic(truncated{})
	}
	if s.b[s.i] == ']' {
		s.i++
		return
	}
	for {
		s.skipValue()
		switch s.need() {
		case ',':
			s.i++
		case ']':
			s.i++
			return
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.i)
		}
	}
}

// headerInfo is what the cheap index pass learns from one file per metric
// group.
type headerInfo struct {
	Status     string
	Error      string
	ResultType string
	Empty      bool
	FirstName  string
	HasHist    bool
	AnyValues  bool
}

// parseHeader scans only the beginning of a member: the status, the
// resultType, and the first result series (its __name__, whether it has
// values, and whether it has histograms). It stops at the end of the first
// series.
func parseHeader(data []byte) (info headerInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case parseError:
				err = errors.New(e.msg)
			case truncated:
				err = errTruncated
			default:
				panic(r)
			}
		}
	}()
	s := &scanner{b: data}
	s.expect('{')
	haveStatus := false
	for {
		s.ws()
		if s.i >= len(s.b) {
			panic(truncated{})
		}
		if s.b[s.i] == '}' {
			s.failf("malformed export JSON: no data object")
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "status":
			info.Status = s.parseString()
			haveStatus = true
		case "error":
			if s.need() == '"' {
				info.Error = s.parseString()
			} else {
				s.skipValue()
			}
		case "data":
			if !haveStatus {
				s.failf("malformed export JSON: status not found before data")
			}
			parseHeaderData(s, &info)
			return info, nil
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.failf("malformed export JSON: no data object")
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
}

var errTruncated = errors.New("truncated")

func parseHeaderData(s *scanner, info *headerInfo) {
	s.expect('{')
	haveResultType := false
	for {
		s.ws()
		if s.i >= len(s.b) {
			panic(truncated{})
		}
		if s.b[s.i] == '}' {
			s.failf("malformed export JSON: data object has no result")
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "resultType":
			info.ResultType = s.parseString()
			haveResultType = true
		case "result":
			if !haveResultType {
				s.failf("malformed export JSON: resultType not found before result")
			}
			parseHeaderResult(s, info)
			return
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.failf("malformed export JSON: data object has no result")
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
}

func parseHeaderResult(s *scanner, info *headerInfo) {
	s.expect('[')
	if s.need() == ']' {
		s.i++
		info.Empty = true
		return
	}
	s.expect('{')
	for {
		s.ws()
		if s.i >= len(s.b) {
			panic(truncated{})
		}
		if s.b[s.i] == '}' {
			s.i++
			return
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "metric":
			parseHeaderMetric(s, info)
		case "values":
			s.expect('[')
			if s.need() != ']' {
				info.AnyValues = true
				s.skipArrayBody()
			} else {
				s.i++
			}
		case "histograms":
			s.expect('[')
			if s.need() != ']' {
				info.HasHist = true
				s.skipArrayBody()
			} else {
				s.i++
			}
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.i++
			return
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
}

func parseHeaderMetric(s *scanner, info *headerInfo) {
	s.expect('{')
	if s.need() == '}' {
		s.i++
		return
	}
	for {
		k := s.parseString()
		s.expect(':')
		v := s.parseString()
		if k == "__name__" {
			info.FirstName = v
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.i++
			return
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
}

// sample is one decoded sample: millisecond timestamp and float64 value.
type sample struct {
	T int64
	V float64
}

type parsedSeries struct {
	lset    labels.Labels
	samples []sample
}

type parseOpts struct {
	// wantSamples decodes every sample; wantLabels builds every series'
	// label set (required with wantSamples; also used by --preflight).
	// wantGaps decodes timestamps only and accumulates consecutive gaps (ms)
	// per metric family, skipping labels (used by the auto-lookback pass).
	wantSamples    bool
	wantLabels     bool
	wantGaps       bool
	expectedMetric string
}

type parsedFile struct {
	Status      string
	Error       string
	Metric      string
	Series      []parsedSeries
	Gaps        map[int64]int64
	SeriesCount int
	HasSamples  bool
}

// parseExportFile parses one export member completely, validating the
// converter's conditions (success, matrix, no missing __name__ in label mode,
// no native histograms). Errors carry no member name; the caller wraps them.
func parseExportFile(data []byte, opts parseOpts) (out *parsedFile, err error) {
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case parseError:
				err = errors.New(e.msg)
			case truncated:
				err = errors.New("unexpected end of JSON input")
			default:
				panic(r)
			}
		}
	}()
	s := &scanner{b: data}
	out = &parsedFile{}
	if opts.wantGaps {
		out.Gaps = map[int64]int64{}
	}
	s.expect('{')
	haveStatus := false
	haveData := false
	for {
		s.ws()
		if s.i >= len(s.b) {
			panic(truncated{})
		}
		if s.b[s.i] == '}' {
			s.i++
			break
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "status":
			out.Status = s.parseString()
			haveStatus = true
		case "error":
			if s.need() == '"' {
				out.Error = s.parseString()
			} else {
				s.skipValue()
			}
		case "data":
			parseFileData(s, opts, out)
			haveData = true
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.i++
			goto topDone
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
topDone:
	if !haveStatus {
		return nil, errors.New("not a query answer: no status")
	}
	if out.Status != "success" {
		msg := out.Error
		if msg == "" {
			msg = "no status"
		}
		return nil, fmt.Errorf("the query did not succeed: %s", msg)
	}
	if !haveData {
		return nil, errors.New("not a query answer: no data object")
	}
	return out, nil
}

// The status/error fields are carried on parsedFile via small unexported
// helpers; they are only needed during parsing.
func parseFileData(s *scanner, opts parseOpts, out *parsedFile) {
	s.expect('{')
	resultType := ""
	haveResultType := false
	haveResult := false
	for {
		s.ws()
		if s.i >= len(s.b) {
			panic(truncated{})
		}
		if s.b[s.i] == '}' {
			s.i++
			break
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "resultType":
			resultType = s.parseString()
			haveResultType = true
		case "result":
			parseFileResult(s, opts, out)
			haveResult = true
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.i++
			goto dataDone
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
dataDone:
	if !haveResultType {
		panic(parseError{msg: "query answer has no resultType"})
	}
	if resultType != "matrix" {
		panic(parseError{msg: fmt.Sprintf("resultType is %q, not 'matrix'; ask an instant query with a range selector, metric{...}[RANGE]", resultType)})
	}
	if !haveResult {
		panic(parseError{msg: "query answer has no result"})
	}
}

func parseFileResult(s *scanner, opts parseOpts, out *parsedFile) {
	s.expect('[')
	if s.need() == ']' {
		s.i++
		return
	}
	for {
		parseFileSeries(s, opts, out)
		switch s.need() {
		case ',':
			s.i++
		case ']':
			s.i++
			return
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.i)
		}
	}
}

func parseFileSeries(s *scanner, opts parseOpts, out *parsedFile) {
	s.expect('{')
	var (
		metricName string
		hasName    bool
		pairs      []labels.Label
		samples    []sample
		timestamps []int64
		hasSamples bool
		hasHist    bool
	)
	for {
		s.ws()
		if s.i >= len(s.b) {
			panic(truncated{})
		}
		if s.b[s.i] == '}' {
			s.i++
			break
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "metric":
			if opts.wantLabels {
				parseMetricLabels(s, &pairs, &metricName, &hasName)
			} else {
				s.skipValue()
			}
		case "values":
			switch {
			case opts.wantSamples:
				samples, hasSamples = parseValuesSamples(s, samples)
			case opts.wantGaps:
				timestamps, hasSamples = parseValuesTimestamps(s, timestamps)
			default:
				s.expect('[')
				if s.need() != ']' {
					hasSamples = true
					s.skipArrayBody()
				} else {
					s.i++
				}
			}
		case "histograms":
			s.expect('[')
			if s.need() != ']' {
				hasHist = true
				s.skipArrayBody()
			} else {
				s.i++
			}
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.i++
			goto seriesDone
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
seriesDone:
	if hasHist {
		name := metricName
		if name == "" {
			name = opts.expectedMetric
		}
		if name == "" {
			name = "a series"
		}
		panic(parseError{msg: fmt.Sprintf("%s has native histogram samples, which cannot be served; use a TSDB snapshot for this window", name)})
	}
	if opts.wantLabels {
		if !hasName || metricName == "" {
			panic(parseError{msg: "a series has no __name__; select the metric by name, not by a function of it"})
		}
		if opts.expectedMetric != "" && metricName != opts.expectedMetric {
			panic(parseError{msg: fmt.Sprintf("series __name__ %q does not match this metric's name %q", metricName, opts.expectedMetric)})
		}
		if out.Metric == "" {
			out.Metric = metricName
		}
	}
	out.SeriesCount++
	if hasSamples {
		out.HasSamples = true
	}
	if opts.wantSamples {
		// Keep samples ordered by timestamp, stable so duplicates keep their
		// file order (later occurrence wins in the merge).
		ordered := true
		for i := 1; i < len(samples); i++ {
			if samples[i].T < samples[i-1].T {
				ordered = false
				break
			}
		}
		if !ordered {
			sort.SliceStable(samples, func(a, b int) bool { return samples[a].T < samples[b].T })
		}
		lset := labels.EmptyLabels()
		if opts.wantLabels {
			lset = labels.New(pairs...)
		}
		out.Series = append(out.Series, parsedSeries{lset: lset, samples: samples})
	}
	if opts.wantGaps && len(timestamps) > 0 {
		// Match the converter: duplicate timestamps within one file collapse,
		// then gaps are taken between consecutive sorted timestamps.
		sort.Slice(timestamps, func(a, b int) bool { return timestamps[a] < timestamps[b] })
		prev := timestamps[0]
		for _, t := range timestamps[1:] {
			if t == prev {
				continue
			}
			if t > prev {
				out.Gaps[t-prev]++
			}
			prev = t
		}
	}
}

func parseMetricLabels(s *scanner, pairs *[]labels.Label, metricName *string, hasName *bool) {
	s.expect('{')
	if s.need() == '}' {
		s.i++
		return
	}
	for {
		k := s.parseString()
		s.expect(':')
		v := s.parseString()
		*pairs = append(*pairs, labels.Label{Name: k, Value: v})
		if k == "__name__" {
			*metricName = v
			*hasName = true
		}
		switch s.need() {
		case ',':
			s.i++
		case '}':
			s.i++
			return
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.i)
		}
	}
}

func parseValuesSamples(s *scanner, samples []sample) ([]sample, bool) {
	s.expect('[')
	if s.need() == ']' {
		s.i++
		return samples, false
	}
	for {
		s.expect('[')
		raw := s.parseNumberToken()
		f := parseFloatBytes(raw)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			s.failf("invalid sample timestamp")
		}
		// Old path: promtool parses the token with strconv.ParseFloat and
		// truncates int64(ts*1000) (model/textparse/openmetricsparse.go:499-500).
		t := int64(f * 1000)
		s.expect(',')
		v := parseJSONValueFloat(s)
		s.expect(']')
		samples = append(samples, sample{T: t, V: v})
		switch s.need() {
		case ',':
			s.i++
		case ']':
			s.i++
			return samples, true
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.i)
		}
	}
}

// parseValuesTimestamps parses only the timestamps of a values array.
func parseValuesTimestamps(s *scanner, ts []int64) ([]int64, bool) {
	s.expect('[')
	if s.need() == ']' {
		s.i++
		return ts, false
	}
	for {
		s.expect('[')
		raw := s.parseNumberToken()
		f := parseFloatBytes(raw)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			s.failf("invalid sample timestamp")
		}
		ts = append(ts, int64(f*1000))
		s.expect(',')
		s.skipValue()
		s.expect(']')
		switch s.need() {
		case ',':
			s.i++
		case ']':
			s.i++
			return ts, true
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.i)
		}
	}
}

// parseJSONValueFloat reads a sample value: a decimal string (Prometheus JSON)
// or a bare number.
func parseJSONValueFloat(s *scanner) float64 {
	if c := s.need(); c == '"' {
		s.i++
		start := s.i
		for s.i < len(s.b) {
			c := s.b[s.i]
			if c == '"' {
				f := parseFloatBytes(s.b[start:s.i])
				s.i++
				return f
			}
			if c == '\\' {
				// Escaped value string (rare); decode and parse.
				s.i = start - 1
				str := s.parseString()
				f, err := strconv.ParseFloat(str, 64)
				if err != nil {
					s.failf("invalid sample value %q", str)
				}
				return f
			}
			if c < 0x20 {
				s.failf("invalid JSON: control character in string at byte %d", s.i)
			}
			s.i++
		}
		panic(truncated{})
	}
	raw := s.parseNumberToken()
	return parseFloatBytes(raw)
}
