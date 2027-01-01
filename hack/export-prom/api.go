package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/annotations"
)

const (
	errTypeBadData  = "bad_data"
	errTypeExec     = "execution"
	errTypeTimeout  = "timeout"
	errTypeCanceled = "canceled"
	errTypeInternal = "internal"
	errTypeNotFound = "not_found"
	statusCanceled  = 499
)

type apiError struct {
	typ string
	err error
}

func invalidParamError(err error, param string) *apiError {
	return &apiError{typ: errTypeBadData, err: fmt.Errorf("invalid parameter %q: %w", param, err)}
}

// returnAPIError mirrors web/api/v1/api.go:619-640.
func returnAPIError(err error) *apiError {
	var eqc promql.ErrQueryCanceled
	var eqt promql.ErrQueryTimeout
	var es promql.ErrStorage
	switch {
	case errors.As(err, &eqc):
		return &apiError{typ: errTypeCanceled, err: err}
	case errors.As(err, &eqt):
		return &apiError{typ: errTypeTimeout, err: err}
	case errors.As(err, &es):
		return &apiError{typ: errTypeInternal, err: err}
	}
	if errors.Is(err, context.Canceled) {
		return &apiError{typ: errTypeCanceled, err: err}
	}
	return &apiError{typ: errTypeExec, err: err}
}

func writeAPIError(w http.ResponseWriter, aerr *apiError) {
	code := http.StatusInternalServerError
	switch aerr.typ {
	case errTypeBadData:
		code = http.StatusBadRequest
	case errTypeExec:
		code = http.StatusUnprocessableEntity
	case errTypeCanceled:
		code = statusCanceled
	case errTypeTimeout:
		code = http.StatusServiceUnavailable
	case errTypeInternal:
		code = http.StatusInternalServerError
	case errTypeNotFound:
		code = http.StatusNotFound
	}
	writeError(w, code, aerr.typ, aerr.err.Error())
}

// parseTime mirrors web/api/v1/api.go:1865-1886.
func parseTime(s string) (time.Time, error) {
	if t, err := strconv.ParseFloat(s, 64); err == nil {
		sec, ns := math.Modf(t)
		ns = math.Round(ns*1000) / 1000
		return time.Unix(int64(sec), int64(ns*float64(time.Second))).UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("cannot parse %q to a valid timestamp", s)
}

func parseTimeParam(r *http.Request, paramName string, defaultValue time.Time) (time.Time, error) {
	val := r.FormValue(paramName)
	if val == "" {
		return defaultValue, nil
	}
	result, err := parseTime(val)
	if err != nil {
		return time.Time{}, fmt.Errorf("Invalid time value for '%s': %w", paramName, err)
	}
	return result, nil
}

// parseDuration mirrors web/api/v1/api.go:1888-1900.
func parseDuration(s string) (time.Duration, error) {
	if d, err := strconv.ParseFloat(s, 64); err == nil {
		ts := d * float64(time.Second)
		if ts > float64(math.MaxInt64) || ts < float64(math.MinInt64) {
			return 0, fmt.Errorf("cannot parse %q to a valid duration. It overflows int64", s)
		}
		return time.Duration(ts), nil
	}
	if d, err := model.ParseDuration(s); err == nil {
		return time.Duration(d), nil
	}
	return 0, fmt.Errorf("cannot parse %q to a valid duration", s)
}

func extractQueryOpts(r *http.Request) (promql.QueryOpts, error) {
	var duration time.Duration
	if str := r.FormValue("lookback_delta"); str != "" {
		parsed, err := parseDuration(str)
		if err != nil {
			return nil, fmt.Errorf("error parsing lookback delta duration: %w", err)
		}
		duration = parsed
	}
	return promql.NewPrometheusQueryOpts(r.FormValue("stats") == "all", duration), nil
}

// queryRequestLogger appends one JSON line per query request.
type queryRequestLogger struct {
	mu sync.Mutex
	f  *os.File
}

type queryLogLine struct {
	Endpoint string `json:"endpoint"`
	Query    string `json:"query"`
	Start    string `json:"start,omitempty"`
	End      string `json:"end,omitempty"`
	Step     string `json:"step,omitempty"`
	Time     string `json:"time,omitempty"`
}

func openQueryLogger(path string) (*queryRequestLogger, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &queryRequestLogger{f: f}, nil
}

func (l *queryRequestLogger) log(line queryLogLine) {
	if l == nil {
		return
	}
	b, err := json.Marshal(line)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.f.Write(append(b, '\n'))
}

func (l *queryRequestLogger) Close() error {
	if l == nil {
		return nil
	}
	return l.f.Close()
}

// missingTracker records metric names queries asked for that the export does
// not have, reported at shutdown.
type missingTracker struct {
	mu      sync.Mutex
	missing map[string]bool
}

func newMissingTracker() *missingTracker {
	return &missingTracker{missing: map[string]bool{}}
}

// absentSelectorLabels returns a stable label for every __name__ selector in
// query that matches no indexed metric.
func absentSelectorLabels(idx *exportIndex, query string) []string {
	expr, err := parser.ParseExpr(query)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, ms := range parser.ExtractSelectors(expr) {
		var nameMatchers []*labels.Matcher
		for _, mt := range ms {
			if mt.Name == "__name__" {
				nameMatchers = append(nameMatchers, mt)
			}
		}
		if len(nameMatchers) == 0 {
			continue
		}
		matched := false
		for _, n := range idx.names {
			ok := true
			for _, mt := range nameMatchers {
				if !mt.Matches(n) {
					ok = false
					break
				}
			}
			if ok {
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		var eqs []string
		for _, mt := range nameMatchers {
			if mt.Type == labels.MatchEqual {
				eqs = append(eqs, mt.Value)
			}
		}
		var labelsOut []string
		if len(eqs) > 0 {
			labelsOut = eqs
		} else {
			parts := make([]string, 0, len(nameMatchers))
			for _, mt := range nameMatchers {
				parts = append(parts, mt.String())
			}
			sort.Strings(parts)
			labelsOut = []string{strings.Join(parts, ",")}
		}
		for _, l := range labelsOut {
			if !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (m *missingTracker) observe(idx *exportIndex, query string) {
	for _, name := range absentSelectorLabels(idx, query) {
		m.mu.Lock()
		m.missing[name] = true
		m.mu.Unlock()
	}
}

// withAbsentWarnings adds a warning annotation for every selector in query
// whose __name__ matches no indexed metric.
func withAbsentWarnings(warnings annotations.Annotations, idx *exportIndex, query string) annotations.Annotations {
	names := absentSelectorLabels(idx, query)
	if len(names) == 0 {
		return warnings
	}
	if warnings == nil {
		warnings = annotations.Annotations{}
	}
	for _, n := range names {
		msg := fmt.Sprintf("export-prom: selector matches no indexed metric: %s", n)
		warnings[msg] = errors.New(msg)
	}
	return warnings
}

func (m *missingTracker) report(w io.Writer) {
	m.mu.Lock()
	names := make([]string, 0, len(m.missing))
	for n := range m.missing {
		names = append(names, n)
	}
	m.mu.Unlock()
	sort.Strings(names)
	if len(names) == 0 {
		fmt.Fprintln(w, "export-prom: no queried metric was absent from the export")
		return
	}
	fmt.Fprintln(w, "export-prom: queried metrics absent from the export:")
	for _, n := range names {
		fmt.Fprintf(w, "  %s\n", n)
	}
}

type apiServer struct {
	qs      *queryState
	log     *queryRequestLogger
	missing *missingTracker
	stderr  io.Writer
	now     func() time.Time
}

func newAPIServer(qs *queryState, qlog *queryRequestLogger, missing *missingTracker) *apiServer {
	return &apiServer{qs: qs, log: qlog, missing: missing, stderr: os.Stderr, now: time.Now}
}

func (s *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/query_range":
		s.handleQueryRange(w, r)
	case "/api/v1/query":
		s.handleQuery(w, r)
	default:
		fmt.Fprintf(s.stderr, "export-prom: 404 %s %s\n", r.Method, r.URL.Path)
		writeError(w, http.StatusNotFound, errTypeNotFound, fmt.Sprintf("path %q not found", r.URL.Path))
	}
}

func (s *apiServer) parseAndLog(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errTypeBadData, fmt.Sprintf("method %s not allowed", r.Method))
		return false
	}
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, errTypeBadData, fmt.Sprintf("error parsing form values: %v", err))
		return false
	}
	query := r.FormValue("query")
	line := queryLogLine{Endpoint: r.URL.Path, Query: query}
	if r.URL.Path == "/api/v1/query_range" {
		line.Start = r.FormValue("start")
		line.End = r.FormValue("end")
		line.Step = r.FormValue("step")
	} else {
		line.Time = r.FormValue("time")
	}
	s.log.log(line)
	if s.missing != nil {
		s.missing.observe(s.qs.store.idx, query)
	}
	return true
}

func (s *apiServer) handleQueryRange(w http.ResponseWriter, r *http.Request) {
	if !s.parseAndLog(w, r) {
		return
	}
	start, err := parseTime(r.FormValue("start"))
	if err != nil {
		writeAPIError(w, invalidParamError(err, "start"))
		return
	}
	end, err := parseTime(r.FormValue("end"))
	if err != nil {
		writeAPIError(w, invalidParamError(err, "end"))
		return
	}
	if end.Before(start) {
		writeAPIError(w, invalidParamError(errors.New("end timestamp must not be before start time"), "end"))
		return
	}
	step, err := parseDuration(r.FormValue("step"))
	if err != nil {
		writeAPIError(w, invalidParamError(err, "step"))
		return
	}
	if step <= 0 {
		writeAPIError(w, invalidParamError(errors.New("zero or negative query resolution step widths are not accepted. Try a positive integer"), "step"))
		return
	}
	if end.Sub(start)/step > 11000 {
		writeAPIError(w, &apiError{typ: errTypeBadData, err: errors.New("exceeded maximum resolution of 11,000 points per timeseries. Try decreasing the query resolution (?step=XX)")})
		return
	}
	ctx := r.Context()
	if to := r.FormValue("timeout"); to != "" {
		timeout, err := parseDuration(to)
		if err != nil {
			writeAPIError(w, invalidParamError(err, "timeout"))
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	opts, err := extractQueryOpts(r)
	if err != nil {
		writeAPIError(w, &apiError{typ: errTypeBadData, err: err})
		return
	}
	query := r.FormValue("query")
	mat, warnings, closeQuery, err := s.qs.evalRange(ctx, query, start, end, step, opts)
	if err != nil {
		var pe *queryParamError
		if errors.As(err, &pe) {
			writeAPIError(w, invalidParamError(pe.err, "query"))
			return
		}
		writeAPIError(w, returnAPIError(err))
		return
	}
	warnings = withAbsentWarnings(warnings, s.qs.store.idx, query)
	s.respondSuccess(w, mat, warnings, query)
	if closeQuery != nil {
		closeQuery()
	}
}

func (s *apiServer) handleQuery(w http.ResponseWriter, r *http.Request) {
	if !s.parseAndLog(w, r) {
		return
	}
	ts, err := parseTimeParam(r, "time", s.now())
	if err != nil {
		writeAPIError(w, invalidParamError(err, "time"))
		return
	}
	ctx := r.Context()
	if to := r.FormValue("timeout"); to != "" {
		timeout, err := parseDuration(to)
		if err != nil {
			writeAPIError(w, invalidParamError(err, "timeout"))
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, s.now().Add(timeout))
		defer cancel()
	}
	opts, err := extractQueryOpts(r)
	if err != nil {
		writeAPIError(w, &apiError{typ: errTypeBadData, err: err})
		return
	}
	query := r.FormValue("query")
	val, warnings, closeQuery, err := s.qs.evalInstant(ctx, query, ts, opts)
	if err != nil {
		var pe *queryParamError
		if errors.As(err, &pe) {
			writeAPIError(w, invalidParamError(pe.err, "query"))
			return
		}
		writeAPIError(w, returnAPIError(err))
		return
	}
	warnings = withAbsentWarnings(warnings, s.qs.store.idx, query)
	s.respondSuccess(w, val, warnings, query)
	if closeQuery != nil {
		closeQuery()
	}
}

func (s *apiServer) respondSuccess(w http.ResponseWriter, value parser.Value, warnings annotations.Annotations, query string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := encodeSuccess(w, value, warnings, query); err != nil {
		fmt.Fprintf(s.stderr, "export-prom: encoding response: %v\n", err)
	}
}
