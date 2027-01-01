package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/prometheus/prometheus/model/labels"
)

// streamScanner scans a member incrementally from an io.Reader through a
// fixed buffer; it never holds the whole member in memory.
type streamScanner struct {
	r       io.Reader
	buf     []byte
	pos     int
	end     int
	off     int64
	eof     bool
	ioErr   error
	scratch []byte
}

func newStreamScanner(r io.Reader) *streamScanner {
	return &streamScanner{r: r, buf: make([]byte, 64*1024)}
}

func (s *streamScanner) fill() bool {
	if s.pos < s.end {
		return true
	}
	if s.eof {
		return false
	}
	s.pos, s.end = 0, 0
	for {
		n, err := s.r.Read(s.buf)
		if n > 0 {
			s.end = n
			if err == io.EOF {
				s.eof = true
			} else if err != nil {
				s.ioErr = err
				s.eof = true
			}
			return true
		}
		if err == io.EOF {
			s.eof = true
			return false
		}
		if err != nil {
			s.ioErr = err
			s.eof = true
			return false
		}
	}
}

func (s *streamScanner) peek() (byte, bool) {
	if s.pos >= s.end && !s.fill() {
		return 0, false
	}
	return s.buf[s.pos], true
}

func (s *streamScanner) mustPeek() byte {
	c, ok := s.peek()
	if !ok {
		panic(truncated{})
	}
	return c
}

// need skips whitespace and returns the next byte (matching the byte parser's
// need). It panics truncated at end of input.
func (s *streamScanner) need() byte {
	s.ws()
	return s.mustPeek()
}

// ensure makes at least n bytes after the read position contiguous in the
// buffer, compacting and reading more as needed.
func (s *streamScanner) ensure(n int) bool {
	if s.end-s.pos >= n {
		return true
	}
	if s.eof {
		return false
	}
	if s.pos > 0 {
		copy(s.buf, s.buf[s.pos:s.end])
		s.end -= s.pos
		s.pos = 0
	}
	for s.end < n {
		rn, err := s.r.Read(s.buf[s.end:])
		s.end += rn
		if err == io.EOF {
			s.eof = true
			break
		}
		if err != nil {
			s.ioErr = err
			s.eof = true
			break
		}
	}
	return s.end-s.pos >= n
}

// peekAhead returns the byte k positions after the read position without
// consuming anything.
func (s *streamScanner) peekAhead(k int) (byte, bool) {
	if !s.ensure(k + 1) {
		return 0, false
	}
	return s.buf[s.pos+k], true
}

func (s *streamScanner) advance() {
	s.pos++
	s.off++
}

func (s *streamScanner) failf(format string, a ...any) {
	panic(parseError{msg: fmt.Sprintf(format, a...)})
}

func (s *streamScanner) ws() {
	for {
		c, ok := s.peek()
		if !ok {
			return
		}
		switch c {
		case ' ', '\t', '\n', '\r':
			s.advance()
		default:
			return
		}
	}
}

func (s *streamScanner) expect(c byte) {
	got := s.need()
	if got != c {
		s.failf("invalid JSON: expected %q at byte %d, found %q", c, s.off, got)
	}
	s.advance()
}

func (s *streamScanner) expectLiteral(lit string) {
	s.ws()
	for i := 0; i < len(lit); i++ {
		c, ok := s.peek()
		if !ok {
			panic(truncated{})
		}
		if c != lit[i] {
			s.failf("invalid JSON: expected %s at byte %d", lit, s.off)
		}
		s.advance()
	}
}

func (s *streamScanner) parseHex4() rune {
	startOff := s.off
	var r rune
	for j := 0; j < 4; j++ {
		c, ok := s.peek()
		if !ok {
			panic(truncated{})
		}
		var v rune
		switch {
		case c >= '0' && c <= '9':
			v = rune(c - '0')
		case c >= 'a' && c <= 'f':
			v = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v = rune(c-'A') + 10
		default:
			s.failf("invalid JSON unicode escape at byte %d", startOff)
		}
		s.advance()
		r = r<<4 | v
	}
	return r
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// parseString reads a JSON string, decoding escapes.
func (s *streamScanner) parseString() string {
	s.ws()
	if c := s.mustPeek(); c != '"' {
		s.failf("invalid JSON: expected string at byte %d", s.off)
	}
	s.advance()
	if s.pos < s.end {
		start := s.pos
		startOff := s.off
		for i := start; i < s.end; i++ {
			c := s.buf[i]
			if c == '"' {
				out := string(s.buf[start:i])
				s.off += int64(i - start + 1)
				s.pos = i + 1
				return out
			}
			if c == '\\' {
				buf := make([]byte, i-start, i-start+16)
				copy(buf, s.buf[start:i])
				s.off += int64(i - start)
				s.pos = i
				return s.finishString(buf)
			}
			if c < 0x20 {
				s.failf("invalid JSON: control character in string at byte %d", startOff+int64(i-start))
			}
		}
		buf := make([]byte, s.end-start, s.end-start+16)
		copy(buf, s.buf[start:s.end])
		s.off += int64(s.end - start)
		s.pos = s.end
		return s.finishString(buf)
	}
	return s.finishString(nil)
}

func (s *streamScanner) finishString(buf []byte) string {
	str, _ := s.finishStringFlag(buf)
	return str
}

// finishStringFlag decodes the rest of a string (after any prefix already in
// buf) and reports whether any escape sequence was processed.
func (s *streamScanner) finishStringFlag(buf []byte) (string, bool) {
	escaped := false
	for {
		c := s.mustPeek()
		switch {
		case c == '"':
			s.advance()
			return string(buf), escaped
		case c == '\\':
			escaped = true
			s.advance()
			if _, ok := s.peek(); !ok {
				panic(truncated{})
			}
			e := s.mustPeek()
			s.advance()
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
				buf = appendEscapedCodeUnit(buf, s, r)
			default:
				s.failf("invalid JSON escape \\%c", e)
			}
		case c < 0x20:
			s.failf("invalid JSON: control character in string at byte %d", s.off)
		default:
			buf = append(buf, c)
			s.advance()
		}
	}
}

// appendEscapedCodeUnit appends the UTF-8 encoding of one \uXXXX code unit,
// pairing a surrogate with a following \uXXXX when they form a valid pair.
// An unpaired surrogate becomes U+FFFD; an invalid pair leaves the second
// code unit to be handled on its own, matching the byte parser.
func appendEscapedCodeUnit(buf []byte, s *streamScanner, r rune) []byte {
	if !utf16.IsSurrogate(r) {
		return utf8.AppendRune(buf, r)
	}
	if c0, ok0 := s.peekAhead(0); ok0 && c0 == '\\' {
		if c1, ok1 := s.peekAhead(1); ok1 && c1 == 'u' {
			s.advance()
			s.advance()
			r2 := s.parseHex4()
			if dec := utf16.DecodeRune(r, r2); dec != utf8.RuneError {
				return utf8.AppendRune(buf, dec)
			}
			buf = utf8.AppendRune(buf, utf8.RuneError)
			return appendEscapedCodeUnit(buf, s, r2)
		}
	}
	return utf8.AppendRune(buf, utf8.RuneError)
}

func (s *streamScanner) skipString() {
	s.ws()
	if c := s.mustPeek(); c != '"' {
		s.failf("invalid JSON: expected string at byte %d", s.off)
	}
	s.advance()
	for {
		for s.pos < s.end {
			c := s.buf[s.pos]
			if c == '"' {
				s.pos++
				s.off++
				return
			}
			if c == '\\' {
				s.advance()
				if _, ok := s.peek(); !ok {
					panic(truncated{})
				}
				s.advance()
				continue
			}
			if c < 0x20 {
				s.failf("invalid JSON: control character in string at byte %d", s.off)
			}
			s.advance()
		}
		if !s.fill() {
			panic(truncated{})
		}
	}
}

// scanNumberLocal scans a JSON number starting at i within buf. ok is false
// when the buffer ended inside the number (caller falls back to the slow
// path). It also returns false for syntax errors so the slow path reports the
// exact error message.
func scanNumberLocal(buf []byte, i int) (end int, ok bool) {
	n := len(buf)
	if i >= n {
		return i, false
	}
	if buf[i] == '-' {
		i++
		if i >= n {
			return i, false
		}
	}
	d0 := i
	for i < n && isDigit(buf[i]) {
		i++
	}
	if i >= n {
		return i, false
	}
	if i == d0 {
		return i, false
	}
	if buf[i] == '.' {
		i++
		f0 := i
		for i < n && isDigit(buf[i]) {
			i++
		}
		if i >= n {
			return i, false
		}
		if i == f0 {
			return i, false
		}
	}
	if buf[i] == 'e' || buf[i] == 'E' {
		i++
		if i >= n {
			return i, false
		}
		if buf[i] == '+' || buf[i] == '-' {
			i++
			if i >= n {
				return i, false
			}
		}
		e0 := i
		for i < n && isDigit(buf[i]) {
			i++
		}
		if i >= n {
			return i, false
		}
		if i == e0 {
			return i, false
		}
	}
	return i, true
}

func (s *streamScanner) parseNumber() float64 {
	s.ws()
	if s.pos < s.end {
		if end, ok := scanNumberLocal(s.buf[:s.end], s.pos); ok {
			raw := s.buf[s.pos:end]
			s.off += int64(end - s.pos)
			s.pos = end
			return parseFloatBytes(raw)
		}
	}
	raw := s.parseNumberTokenSlow()
	return parseFloatBytes(raw)
}

// parseNumberTokenSlow reads one JSON number token across buffer refills,
// with the byte parser's token grammar and error messages.
func (s *streamScanner) parseNumberTokenSlow() []byte {
	buf := s.scratch[:0]
	startOff := s.off
	c, ok := s.peek()
	if !ok {
		panic(truncated{})
	}
	if c == '-' {
		buf = append(buf, c)
		s.advance()
	}
	digits := 0
	for {
		c, ok := s.peek()
		if !ok || !isDigit(c) {
			break
		}
		buf = append(buf, c)
		s.advance()
		digits++
	}
	if digits == 0 {
		s.scratch = buf
		s.failf("invalid JSON: expected number at byte %d", startOff)
	}
	if c, ok = s.peek(); ok && c == '.' {
		buf = append(buf, c)
		s.advance()
		frac := 0
		for {
			c, ok = s.peek()
			if !ok || !isDigit(c) {
				break
			}
			buf = append(buf, c)
			s.advance()
			frac++
		}
		if frac == 0 {
			s.scratch = buf
			s.failf("invalid JSON: expected digits after '.' at byte %d", s.off)
		}
	}
	if c, ok = s.peek(); ok && (c == 'e' || c == 'E') {
		buf = append(buf, c)
		s.advance()
		if c, ok = s.peek(); ok && (c == '+' || c == '-') {
			buf = append(buf, c)
			s.advance()
		}
		exp := 0
		for {
			c, ok = s.peek()
			if !ok || !isDigit(c) {
				break
			}
			buf = append(buf, c)
			s.advance()
			exp++
		}
		if exp == 0 {
			s.scratch = buf
			s.failf("invalid JSON: expected exponent digits at byte %d", s.off)
		}
	}
	s.scratch = buf
	return buf
}

func (s *streamScanner) skipNumber() {
	s.ws()
	if s.pos < s.end {
		if end, ok := scanNumberLocal(s.buf[:s.end], s.pos); ok {
			s.off += int64(end - s.pos)
			s.pos = end
			return
		}
	}
	_ = s.parseNumberTokenSlow()
}

func (s *streamScanner) skipValue() {
	switch s.need() {
	case '{':
		s.advance()
		s.ws()
		if c, ok := s.peek(); ok && c == '}' {
			s.advance()
			return
		}
		for {
			s.skipString()
			s.expect(':')
			s.skipValue()
			switch s.need() {
			case ',':
				s.advance()
			case '}':
				s.advance()
				return
			default:
				s.failf("invalid JSON: expected ',' or '}' at byte %d", s.off)
			}
		}
	case '[':
		s.advance()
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

func (s *streamScanner) skipArrayBody() {
	s.ws()
	if c := s.mustPeek(); c == ']' {
		s.advance()
		return
	}
	for {
		s.skipValue()
		switch s.need() {
		case ',':
			s.advance()
		case ']':
			s.advance()
			return
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.off)
		}
	}
}

// parseValueFloat reads a sample value: a decimal string (Prometheus JSON)
// or a bare number.
func (s *streamScanner) parseValueFloat() float64 {
	s.ws()
	c := s.mustPeek()
	if c != '"' {
		return s.parseNumber()
	}
	s.advance()
	if s.pos < s.end {
		start := s.pos
		for i := start; i < s.end; i++ {
			b := s.buf[i]
			if b == '"' {
				f := parseFloatBytes(s.buf[start:i])
				s.off += int64(i - start + 1)
				s.pos = i + 1
				return f
			}
			if b == '\\' {
				buf := make([]byte, i-start)
				copy(buf, s.buf[start:i])
				s.off += int64(i - start)
				s.pos = i
				str := s.finishString(buf)
				f, err := strconv.ParseFloat(str, 64)
				if err != nil {
					s.failf("invalid sample value %q", str)
				}
				return f
			}
			if b < 0x20 {
				s.failf("invalid JSON: control character in string at byte %d", s.off+int64(i-start))
			}
		}
		buf := make([]byte, s.end-start)
		copy(buf, s.buf[start:s.end])
		s.off += int64(s.end - start)
		s.pos = s.end
		return s.finishValueString(buf)
	}
	return s.finishValueString(nil)
}

// finishValueString decodes a sample value string, keeping the byte parser's
// error: decoded escaped strings report "invalid sample value", plain strings
// go through parseFloatBytes ("invalid number").
func (s *streamScanner) finishValueString(buf []byte) float64 {
	str, escaped := s.finishStringFlag(buf)
	if !escaped {
		return parseFloatBytes([]byte(str))
	}
	f, err := strconv.ParseFloat(str, 64)
	if err != nil {
		s.failf("invalid sample value %q", str)
	}
	return f
}

type streamOptions struct {
	wantSamples    bool
	wantLabels     bool
	wantGaps       bool
	wantExtent     bool
	expectedMetric string
	cache          *chunkCache
	onLabelSet     func(labels.Labels)
	measure        *fileMeasure
	fileName       string
}

type streamResult struct {
	Metric      string
	SeriesCount int
	SampleCount int64
	HasSamples  bool
	Gaps        map[int64]int64
	Series      []compactSeries
	MinT        int64
	MaxT        int64
	hasBounds   bool
}

type streamBuilder struct {
	opts    streamOptions
	res     *streamResult
	entries []*labelSet
	pairs   []labels.Label
	samples []sample
	ts      []int64
}

func (b *streamBuilder) releaseEntries() {
	if b.opts.cache == nil {
		return
	}
	c := b.opts.cache
	c.mu.Lock()
	for _, e := range b.entries {
		c.releaseLabelsLocked(e)
	}
	c.mu.Unlock()
	b.entries = nil
}

// parseMemberStream parses one export member from r incrementally. With
// wantSamples it builds a compact decoded chunk; with wantGaps it accumulates
// timestamp gaps; with wantLabels it validates labels (and calls onLabelSet).
func parseMemberStream(r io.Reader, opts streamOptions) (res *streamResult, err error) {
	b := &streamBuilder{opts: opts, res: &streamResult{Gaps: map[int64]int64{}}}
	s := newStreamScanner(r)
	defer func() {
		if rec := recover(); rec != nil {
			switch e := rec.(type) {
			case parseError:
				err = errors.New(e.msg)
			case truncated:
				if s.ioErr != nil {
					err = fmt.Errorf("reading member: %w", s.ioErr)
				} else {
					err = errors.New("unexpected end of JSON input")
				}
			default:
				panic(rec)
			}
		}
		if err != nil {
			b.releaseEntries()
			res = nil
		}
	}()
	if err = b.parse(s); err != nil {
		return nil, err
	}
	// Drain to EOF requiring only whitespace: this catches trailing data and
	// makes the zip reader verify the member's CRC.
	s.ws()
	if c, ok := s.peek(); ok {
		panic(parseError{msg: fmt.Sprintf("trailing data after JSON object at byte %d: unexpected byte %q", s.off, c)})
	}
	if s.ioErr != nil {
		err = fmt.Errorf("reading member: %w", s.ioErr)
		return nil, err
	}
	return b.res, nil
}

func (b *streamBuilder) parse(s *streamScanner) error {
	s.expect('{')
	haveStatus := false
	haveData := false
	var status, errMsg string
	for {
		s.ws()
		c, ok := s.peek()
		if !ok {
			panic(truncated{})
		}
		if c == '}' {
			s.advance()
			break
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "status":
			status = s.parseString()
			haveStatus = true
		case "error":
			if s.need() == '"' {
				errMsg = s.parseString()
			} else {
				s.skipValue()
			}
		case "data":
			b.parseData(s)
			haveData = true
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.advance()
		case '}':
			s.advance()
			goto topDone
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.off)
		}
	}
topDone:
	if !haveStatus {
		return errors.New("not a query answer: no status")
	}
	if status != "success" {
		if errMsg == "" {
			errMsg = "no status"
		}
		return fmt.Errorf("the query did not succeed: %s", errMsg)
	}
	if !haveData {
		return errors.New("not a query answer: no data object")
	}
	return nil
}

func (b *streamBuilder) parseData(s *streamScanner) {
	s.expect('{')
	resultType := ""
	haveResultType := false
	haveResult := false
	for {
		s.ws()
		c, ok := s.peek()
		if !ok {
			panic(truncated{})
		}
		if c == '}' {
			s.advance()
			break
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "resultType":
			resultType = s.parseString()
			haveResultType = true
		case "result":
			b.parseResult(s)
			haveResult = true
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.advance()
		case '}':
			s.advance()
			goto dataDone
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.off)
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

func (b *streamBuilder) parseResult(s *streamScanner) {
	s.expect('[')
	if c := s.need(); c == ']' {
		s.advance()
		return
	}
	for {
		b.parseSeries(s)
		switch s.need() {
		case ',':
			s.advance()
		case ']':
			s.advance()
			return
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.off)
		}
	}
}

func (b *streamBuilder) parseMetricLabels(s *streamScanner, pairs *[]labels.Label, metricName *string, hasName *bool) {
	s.expect('{')
	if c := s.need(); c == '}' {
		s.advance()
		return
	}
	for {
		k := s.parseString()
		s.expect(':')
		v := s.parseString()
		nk, kn := replaceInvalidUTF8(k)
		nv, vn := replaceInvalidUTF8(v)
		if m := b.opts.measure; m != nil && kn+vn > 0 {
			m.invalidUTF8.observe(int64(kn+vn), "%s: label %q=%q had %d invalid UTF-8 sequence(s) normalized",
				m.fileName, nk, nv, kn+vn)
		}
		k, v = nk, nv
		// Python's json.load builds a dict: a duplicate key keeps the last
		// value, so do the same and count/report it rather than keeping two
		// labels with the same name.
		replaced := false
		for i := range *pairs {
			if (*pairs)[i].Name == k {
				old := (*pairs)[i].Value
				(*pairs)[i].Value = v
				replaced = true
				if m := b.opts.measure; m != nil {
					m.dupJSONKeys.observe(1, "%s: duplicate label key %q: %q -> %q (last key wins)",
						m.fileName, k, old, v)
				}
				break
			}
		}
		if !replaced {
			*pairs = append(*pairs, labels.Label{Name: k, Value: v})
		}
		if k == "__name__" {
			*metricName = v
			*hasName = true
		}
		switch s.need() {
		case ',':
			s.advance()
		case '}':
			s.advance()
			return
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.off)
		}
	}
}

func (b *streamBuilder) parseValuesSamplesStream(s *streamScanner, samples []sample) ([]sample, bool) {
	s.expect('[')
	if c := s.need(); c == ']' {
		s.advance()
		return samples, false
	}
	for {
		s.expect('[')
		f := s.parseNumber()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			s.failf("invalid sample timestamp")
		}
		t := int64(f * 1000)
		b.opts.measure.noteSample(f, t)
		s.expect(',')
		v := s.parseValueFloat()
		s.expect(']')
		samples = append(samples, sample{T: t, V: v})
		switch s.need() {
		case ',':
			s.advance()
		case ']':
			s.advance()
			return samples, true
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.off)
		}
	}
}

func parseValuesTimestampsStream(s *streamScanner, ts []int64) ([]int64, bool) {
	s.expect('[')
	if c := s.need(); c == ']' {
		s.advance()
		return ts, false
	}
	for {
		s.expect('[')
		f := s.parseNumber()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			s.failf("invalid sample timestamp")
		}
		ts = append(ts, int64(f*1000))
		s.expect(',')
		s.skipValue()
		s.expect(']')
		switch s.need() {
		case ',':
			s.advance()
		case ']':
			s.advance()
			return ts, true
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.off)
		}
	}
}

// parseValuesExtentStream reads a values array without keeping samples: it
// counts them and returns the minimum and maximum timestamps (ms).
func parseValuesExtentStream(s *streamScanner) (count int64, minT, maxT int64, any bool) {
	s.expect('[')
	if c := s.need(); c == ']' {
		s.advance()
		return 0, 0, 0, false
	}
	for {
		s.expect('[')
		f := s.parseNumber()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			s.failf("invalid sample timestamp")
		}
		t := int64(f * 1000)
		s.expect(',')
		s.skipValue()
		s.expect(']')
		if !any {
			minT, maxT, any = t, t, true
		} else {
			if t < minT {
				minT = t
			}
			if t > maxT {
				maxT = t
			}
		}
		count++
		switch s.need() {
		case ',':
			s.advance()
		case ']':
			s.advance()
			return count, minT, maxT, any
		default:
			s.failf("invalid JSON: expected ',' or ']' at byte %d", s.off)
		}
	}
}

func normalizeSamples(samples []sample) []sample {
	if len(samples) == 0 {
		return samples
	}
	ordered := true
	for i := 1; i < len(samples); i++ {
		if samples[i].T < samples[i-1].T {
			ordered = false
			break
		}
	}
	if !ordered {
		sort.SliceStable(samples, func(i, j int) bool { return samples[i].T < samples[j].T })
	}
	out := samples[:0]
	for _, s := range samples {
		if len(out) > 0 && out[len(out)-1].T == s.T {
			out[len(out)-1] = s // later occurrence wins
			continue
		}
		out = append(out, s)
	}
	return out
}

func (b *streamBuilder) parseSeries(s *streamScanner) {
	s.expect('{')
	b.pairs = b.pairs[:0]
	b.samples = b.samples[:0]
	b.ts = b.ts[:0]
	var (
		metricName  string
		hasName     bool
		hasSamples  bool
		hasHist     bool
		sawValues   bool
		sawValueKey bool
	)
	for {
		s.ws()
		c, ok := s.peek()
		if !ok {
			panic(truncated{})
		}
		if c == '}' {
			s.advance()
			break
		}
		key := s.parseString()
		s.expect(':')
		switch key {
		case "metric":
			if b.opts.wantLabels {
				b.parseMetricLabels(s, &b.pairs, &metricName, &hasName)
			} else {
				s.skipValue()
			}
		case "values":
			sawValues = true
			switch {
			case b.opts.wantSamples:
				b.samples, hasSamples = b.parseValuesSamplesStream(s, b.samples)
			case b.opts.wantExtent:
				var minT, maxT int64
				var n int64
				n, minT, maxT, hasSamples = parseValuesExtentStream(s)
				b.res.SampleCount += n
				if hasSamples {
					if !b.res.hasBounds {
						b.res.MinT, b.res.MaxT, b.res.hasBounds = minT, maxT, true
					} else {
						if minT < b.res.MinT {
							b.res.MinT = minT
						}
						if maxT > b.res.MaxT {
							b.res.MaxT = maxT
						}
					}
				}
			case b.opts.wantGaps:
				b.ts, hasSamples = parseValuesTimestampsStream(s, b.ts)
			default:
				s.expect('[')
				if c := s.need(); c != ']' {
					hasSamples = true
					s.skipArrayBody()
				} else {
					s.advance()
				}
			}
		case "value":
			sawValueKey = true
			s.skipValue()
		case "histograms":
			s.expect('[')
			if c := s.need(); c != ']' {
				hasHist = true
				s.skipArrayBody()
			} else {
				s.advance()
			}
		default:
			s.skipValue()
		}
		switch s.need() {
		case ',':
			s.advance()
		case '}':
			s.advance()
			goto seriesDone
		default:
			s.failf("invalid JSON: expected ',' or '}' at byte %d", s.off)
		}
	}
seriesDone:
	if hasHist {
		name := metricName
		if name == "" {
			name = b.opts.expectedMetric
		}
		if name == "" {
			name = "a series"
		}
		panic(parseError{msg: fmt.Sprintf("%s has native histogram samples, which cannot be served; use a TSDB snapshot for this window", name)})
	}
	if b.opts.wantLabels {
		if !hasName || metricName == "" {
			panic(parseError{msg: "a series has no __name__; select the metric by name, not by a function of it"})
		}
		if b.opts.expectedMetric != "" && metricName != b.opts.expectedMetric {
			panic(parseError{msg: fmt.Sprintf("series __name__ %q does not match this metric's name %q", metricName, b.opts.expectedMetric)})
		}
		if b.res.Metric == "" {
			b.res.Metric = metricName
		} else if metricName != b.res.Metric {
			panic(parseError{msg: fmt.Sprintf("series __name__ %q does not match this metric's name %q", metricName, b.res.Metric)})
		}
	}
	// Prometheus treats an empty label value as absent: drop empty-valued
	// labels on load, after keeping the raw label set for collision reporting.
	var rawLabelSig string
	if b.opts.wantLabels {
		rawLabelSig = labels.New(b.pairs...).String()
		canon := make([]labels.Label, 0, len(b.pairs))
		for _, l := range b.pairs {
			if l.Value == "" && l.Name != "__name__" {
				continue
			}
			canon = append(canon, l)
		}
		b.pairs = canon
	}
	if m := b.opts.measure; m != nil && b.opts.wantLabels && (sawValueKey || !sawValues) {
		reason := `series has no "values" key`
		if sawValueKey {
			reason = `series has "value" instead of "values"`
		}
		m.malformedSeries.observe(1, "%s: series %s: %s", m.fileName, labels.New(b.pairs...).String(), reason)
	}
	b.res.SeriesCount++
	if hasSamples {
		b.res.HasSamples = true
	}
	if b.opts.wantSamples {
		lset := labels.EmptyLabels()
		if b.opts.wantLabels {
			lset = labels.New(b.pairs...)
		}
		if m := b.opts.measure; m != nil && b.opts.wantLabels {
			lstr := lset.String()
			m.observeSeriesSamples(b.samples, lstr)
			m.observeLabelSet(rawLabelSig, lstr)
		}
		samples := normalizeSamples(b.samples)
		if m := b.opts.measure; m != nil && len(samples) > 1 {
			name := metricName
			if name == "" {
				name = b.opts.expectedMetric
			}
			if name != "" {
				fam := metricFamily(name)
				for i := 1; i < len(samples); i++ {
					m.addGap(fam, samples[i].T-samples[i-1].T)
				}
			}
		}
		pieces, err := encodeCompactSeriesPieces(samples)
		if err != nil {
			panic(parseError{msg: err.Error()})
		}
		labelKey := ""
		if b.opts.cache == nil {
			labelKey = lset.String()
		}
		appendPiece := func(p encodedPiece) {
			var entry *labelSet
			if b.opts.cache != nil {
				entry = b.opts.cache.internLabels(lset)
				b.entries = append(b.entries, entry)
			} else {
				entry = &labelSet{lset: lset, key: labelKey, size: labelSetSize(lset, labelKey)}
			}
			b.res.Series = append(b.res.Series, compactSeries{
				lset: entry, data: p.data, numSamples: p.numSamples, minT: p.minT, maxT: p.maxT,
			})
			if p.numSamples > 0 {
				if !b.res.hasBounds {
					b.res.MinT, b.res.MaxT, b.res.hasBounds = p.minT, p.maxT, true
				} else {
					if p.minT < b.res.MinT {
						b.res.MinT = p.minT
					}
					if p.maxT > b.res.MaxT {
						b.res.MaxT = p.maxT
					}
				}
			}
		}
		if len(pieces) == 0 {
			appendPiece(encodedPiece{})
		} else {
			for _, p := range pieces {
				appendPiece(p)
			}
		}
	}
	if b.opts.wantLabels && !b.opts.wantSamples && b.opts.onLabelSet != nil {
		b.opts.onLabelSet(labels.New(b.pairs...))
	}
	if b.opts.wantGaps && len(b.ts) > 0 {
		sort.Slice(b.ts, func(i, j int) bool { return b.ts[i] < b.ts[j] })
		prev := b.ts[0]
		for _, t := range b.ts[1:] {
			if t == prev {
				continue
			}
			if t > prev {
				b.res.Gaps[t-prev]++
			}
			prev = t
		}
	}
}
