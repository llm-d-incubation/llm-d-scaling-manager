package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"
)

// Timing is one stage of a Server-Timing header: its milliseconds and how
// often it ran (the "n=" of its description; 0 where none is given).
type Timing struct {
	Ms    float64
	Calls int
}

// ParseServerTiming reads a Server-Timing header as the planner writes it:
// "name;dur=1.5;desc=\"n=2\", ...". It returns the stages by name and their
// order; an entry without a dur is an error. It reads only that format, not
// the general Server-Timing grammar: a quoted comma or semicolon, which the
// planner never writes, would split an entry.
func ParseServerTiming(h string) (map[string]Timing, []string, error) {
	out := map[string]Timing{}
	var order []string
	if strings.TrimSpace(h) == "" {
		return out, order, nil
	}
	for _, entry := range strings.Split(h, ",") {
		parts := strings.Split(strings.TrimSpace(entry), ";")
		name := strings.TrimSpace(parts[0])
		var t Timing
		dur := false
		for _, p := range parts[1:] {
			k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
			switch k {
			case "dur":
				x, err := strconv.ParseFloat(v, 64)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: dur %q: %w", name, v, err)
				}
				t.Ms, dur = x, true
			case "desc":
				if n, ok := strings.CutPrefix(strings.Trim(v, `"`), "n="); ok {
					c, err := strconv.Atoi(n)
					if err != nil {
						return nil, nil, fmt.Errorf("%s: desc %q: %w", name, v, err)
					}
					t.Calls = c
				}
			}
		}
		if !dur {
			return nil, nil, fmt.Errorf("%s: no dur", name)
		}
		if _, ok := out[name]; ok {
			return nil, nil, fmt.Errorf("%s: named twice", name)
		}
		out[name] = t
		order = append(order, name)
	}
	return out, order, nil
}

// Step is one request of a page session: what the page asked, its status,
// its wall time in the handler, its Server-Timing stages and its body.
type Step struct {
	Name   string
	Status int
	Wall   time.Duration
	Timing map[string]Timing
	Order  []string
	Body   []byte
}

// Count is how often the stage name ran over the steps.
func Count(steps []Step, name string) int {
	n := 0
	for _, s := range steps {
		n += s.Timing[name].Calls
	}
	return n
}

// session drives one handler as the page does.
type session struct {
	h     http.Handler
	steps []Step
	err   error
}

// do sends one request, timed, and records its step; the body decoded as an
// object, nil where it is not one.
func (s *session) do(name, method, path string, body any) (int, map[string]any) {
	if s.err != nil {
		return 0, nil
	}
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			s.err = err
			return 0, nil
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	start := time.Now()
	s.h.ServeHTTP(rec, req)
	wall := time.Since(start)
	tm, order, err := ParseServerTiming(rec.Header().Get("Server-Timing"))
	if err != nil {
		s.err = fmt.Errorf("%s: Server-Timing %q: %w", name, rec.Header().Get("Server-Timing"), err)
		return 0, nil
	}
	s.steps = append(s.steps, Step{Name: name, Status: rec.Code, Wall: wall, Timing: tm, Order: order, Body: rec.Body.Bytes()})
	var doc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)
	return rec.Code, doc
}

// PageSession drives h in the order the page sends its requests
// (internal/whatifapi/page/planner.js): the sources, the source opened
// (inputs, a POST /v1/inputs body), the first plan at the policy's targets
// and headroom, the terms the page's user types where the plan refuses them,
// the same plan again, the report and the two growth sizes the page asks in
// the background, a rate drag, the target changes, replica counts one and
// two up and back, the assumption moved, size mode, and the source opened
// again. Requests run one at a time. A request that fails stops the
// session where the page would stop: the steps up to it are returned.
//
// The order is copied by hand from planner.js's start, loadInputs, plan and
// execAnswers, and no test pins the two: a change to the page's requests
// there is a change here.
func PageSession(h http.Handler, inputs map[string]any) ([]Step, error) {
	s := &session{h: h}
	s.do("sources", http.MethodGet, "/v1/sources", nil)
	st, in := s.do("inputs", http.MethodPost, "/v1/inputs", inputs)
	if s.err != nil || st != http.StatusOK {
		return s.steps, s.stopped("inputs", st)
	}
	id, _ := in["inputsId"].(string)
	pol := object(in, "policy")
	ttft := map[string]any{"statistic": "p90", "target": 1.0}
	tpot := map[string]any{"statistic": "mean", "target": 0.05}
	if p := object(pol, "ttft"); p != nil {
		ttft = map[string]any{"statistic": p["statistic"], "target": p["seconds"]}
	}
	if p := object(pol, "tpot"); p != nil {
		tpot = map[string]any{"statistic": p["statistic"], "target": p["seconds"]}
	}
	headroom := 0.85
	if x, ok := number(pol, "headroom"); ok && x > 0 {
		headroom = x
	}
	prefill, decode := 0, 1
	if x, ok := number(in, "fleet", "prefill", "replicas"); ok {
		prefill = max(1, int(x))
	}
	if x, ok := number(in, "fleet", "decode", "replicas"); ok {
		decode = max(1, int(x))
	}
	assume := map[string]any{}
	plan := map[string]any{"inputsId": id, "headroom": headroom, "slo": map[string]any{"ttft": ttft, "tpot": tpot}}
	st, first := s.do("plan-first", http.MethodPost, "/v1/plan", plan)
	if st == http.StatusBadRequest {
		// No knee to set the operating point: the page names the refusals,
		// and its user assumes the terms named.
		msg, _ := first["error"].(string)
		if strings.Contains(msg, "NoFixedLatency") {
			assume["a"] = 0.009
		}
		if strings.Contains(msg, "PinnedDefaultB") {
			assume["itlBFromFloor"] = true
		}
		if len(assume) > 0 {
			plan["assume"] = clone(assume)
			st, first = s.do("plan-assumed-knee", http.MethodPost, "/v1/plan", plan)
		}
	}
	if s.err != nil || st != http.StatusOK {
		return s.steps, s.stopped("plan-first", st)
	}
	vp := 30000.0
	for range 3 {
		// TTFT refused for a term the source did not learn: the page's user
		// types it, and every move after prices with it.
		reason, _ := object(first, "limits", "prefill", "refused")["reason"].(string)
		term, v := "", 0.0
		switch reason {
		case "NoPrefillCapacity", "VPLowerBound":
			term, v = "vp", vp
		case "NoFixedLatency":
			term, v = "a", 0.009
		case "NoPromptSpread":
			term, v = "promptCV", 1.0
		}
		if term == "" || assume[term] != nil {
			break
		}
		assume[term] = v
		plan["assume"] = clone(assume)
		if st, first = s.do("plan-assumed-"+term, http.MethodPost, "/v1/plan", plan); s.err != nil || st != http.StatusOK {
			return s.steps, s.stopped("plan-assumed-"+term, st)
		}
	}
	s.do("plan-repeat", http.MethodPost, "/v1/plan", plan)
	rate, _ := number(first, "limits", "chosen", "rate")
	if rate <= 0 {
		rate = 1
	}
	rep := map[string]any{"inputsId": id, "loads": []string{"seen"}, "slo": plan["slo"], "headroom": headroom}
	if len(assume) > 0 {
		rep["assume"] = clone(assume)
	}
	_, report := s.do("report", http.MethodPost, "/v1/report", rep)
	size := func(name string, r float64) {
		q := withRate(plan, r)
		q["maxReplicas"] = map[string]any{"prefill": 32, "decode": 32}
		s.do(name, http.MethodPost, "/v1/size", q)
	}
	if seen, ok := number(report, "load", "rate", "value"); ok && seen > 0 {
		size("growth-1.25", 1.25*seen)
		size("growth-1.5", 1.5*seen)
	}
	for i, x := range []float64{0.6, 0.7, 0.8, 0.9, 1.0, 1.1} {
		s.do(fmt.Sprintf("rate-%d", i+1), http.MethodPost, "/v1/plan", withRate(plan, x*rate))
	}
	target := func(name, which string, x float64) {
		q := clone(plan)
		o := object(q, "slo", which)
		if t, ok := o["target"].(float64); ok {
			o["target"] = t * x
			s.do(name, http.MethodPost, "/v1/plan", q)
		}
	}
	target("ttft-target-1.2", "ttft", 1.2)
	target("tpot-target-1.2", "tpot", 1.2)
	target("ttft-target-1.5", "ttft", 1.5)
	fleet := func(name string, p, d int) {
		q := clone(plan)
		f := map[string]any{}
		if prefill > 0 && p != prefill {
			f["prefill"] = p
		}
		if d != decode {
			f["decode"] = d
		}
		if len(f) > 0 {
			q["fleet"] = f
		}
		s.do(name, http.MethodPost, "/v1/plan", q)
	}
	if prefill > 0 {
		fleet("prefill+1", prefill+1, decode)
		fleet("prefill+2", prefill+2, decode)
	}
	fleet("decode+1", prefill, decode+1)
	fleet("fleet-back", prefill, decode)
	for i, x := range []float64{0.9, 0.8} {
		q := clone(plan)
		a := clone(assume)
		a["vp"] = x * vp
		q["assume"] = a
		s.do(fmt.Sprintf("vp-%d", i+1), http.MethodPost, "/v1/plan", q)
	}
	size("size-1.5", 1.5*rate)
	size("size-2", 2*rate)
	s.do("inputs-again", http.MethodPost, "/v1/inputs", inputs)
	return s.steps, s.err
}

// stopped is the error of a session stopped at name with status st, nil
// where the request succeeded.
func (s *session) stopped(name string, st int) error {
	if s.err != nil || st == http.StatusOK {
		return s.err
	}
	body := ""
	if n := len(s.steps); n > 0 {
		body = string(s.steps[n-1].Body)
	}
	return fmt.Errorf("%s: status %d: %s", name, st, body)
}

// object is the object at path in m, nil where there is none.
func object(m any, path ...string) map[string]any {
	for _, p := range path {
		mm, ok := m.(map[string]any)
		if !ok {
			return nil
		}
		m = mm[p]
	}
	mm, _ := m.(map[string]any)
	return mm
}

// number is the number at path in m.
func number(m any, path ...string) (float64, bool) {
	for _, p := range path {
		mm, ok := m.(map[string]any)
		if !ok {
			return 0, false
		}
		m = mm[p]
	}
	x, ok := m.(float64)
	return x, ok
}

// clone is a deep copy of m, through JSON.
func clone(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// withRate is req at the critical class's rate r.
func withRate(req map[string]any, r float64) map[string]any {
	q := clone(req)
	tr, _ := q["traffic"].(map[string]any)
	if tr == nil {
		tr = map[string]any{}
	}
	tr["classes"] = map[string]any{"critical": map[string]any{"rate": r}}
	q["traffic"] = tr
	return q
}
