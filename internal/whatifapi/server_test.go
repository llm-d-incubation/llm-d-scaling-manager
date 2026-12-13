package whatifapi

import (
	"bytes"
	"encoding/json"
	"flag"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi/apitest"
)

var update = flag.Bool("update", false, "rewrite testdata/schema-v1.txt")

// post posts body to path and returns the status and the response body.
func post(t *testing.T, h http.Handler, path string, body any) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// inputsOf resolves the stub's inputs on s and returns the id.
func inputsOf(t *testing.T, h http.Handler) string {
	t.Helper()
	code, body := post(t, h, "/v1/inputs", InputsRequest{Source: &SourceRequest{Kind: SourceRecording, Name: "run.jsonl.gz"}})
	require.Equal(t, http.StatusOK, code, string(body))
	var in InputsResponse
	require.NoError(t, json.Unmarshal(body, &in))
	require.True(t, strings.HasPrefix(in.InputsID, "sha256:"), in.InputsID)
	return in.InputsID
}

// plan posts a plan and decodes the response.
func plan(t *testing.T, h http.Handler, req PlanRequest) (PlanResponse, []byte) {
	t.Helper()
	code, body := post(t, h, "/v1/plan", req)
	require.Equal(t, http.StatusOK, code, string(body))
	var out PlanResponse
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&out))
	return out, body
}

func f64(x float64) *float64 { return &x }
func intp(n int) *int        { return &n }

// The wire's key list is pinned: every key path the request and response
// types can carry, with its JSON type, is in testdata/schema-v1.txt, checked
// as the CLI's schema-v*.txt is. -update rewrites it.
func TestSchemaIsPinned(t *testing.T) {
	var paths []string
	walked := map[string]reflect.Type{
		"inputsRequest": reflect.TypeFor[InputsRequest](), "inputs": reflect.TypeFor[InputsResponse](),
		"planRequest": reflect.TypeFor[PlanRequest](), "plan": reflect.TypeFor[PlanResponse](), "error": reflect.TypeFor[ErrorResponse](),
		"sources": reflect.TypeFor[SourcesResponse](), "version": reflect.TypeFor[VersionResponse](), "upload": reflect.TypeFor[UploadResponse](), "sizeRequest": reflect.TypeFor[SizeRequest](), "size": reflect.TypeFor[SizeResponse](),
		"reportRequest": reflect.TypeFor[ReportRequest](), "report": reflect.TypeFor[ReportResponse](),
		"backtestRequest": reflect.TypeFor[BacktestRequest](), "backtest": reflect.TypeFor[BacktestResponse](),
		"predictRequest": reflect.TypeFor[PredictRequest](), "prediction": reflect.TypeFor[Prediction](),
		"compareRequest": reflect.TypeFor[CompareRequest](),
		"replayRequest":  reflect.TypeFor[PlaybackRequest](), "replay": reflect.TypeFor[PlaybackState](),
		"dayPlanRequest": reflect.TypeFor[DayPlanRequest](), "dayPlan": reflect.TypeFor[DayPlanResponse](),
	}
	for typ, name := range namedTypes {
		walked[name] = typ
	}
	for name, typ := range walked {
		schemaPaths(typ, name, &paths)
	}
	slices.Sort(paths)
	got := strings.Join(paths, "\n") + "\n"
	path := filepath.Join("testdata", "schema-v1.txt")
	if *update {
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "a schema version with no pinned key list")
	assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), got,
		"the API's schema moved from its pinned list (SchemaVersion %d): bump it unless every change only adds a key", SchemaVersion)
	require.Greater(t, len(paths), 120, "walked too few key paths")
}

// namedTypes are the types listed once under their own name, and by name
// wherever they occur: a figure is one shape everywhere, and a size's plan is
// a plan.
var namedTypes = map[reflect.Type]string{
	reflect.TypeFor[Figure](): "Figure", reflect.TypeFor[Refusal](): "Refusal",
	reflect.TypeFor[Line](): "Line", reflect.TypeFor[Markers](): "Markers",
	reflect.TypeFor[PlanResponse](): "plan",
}

// schemaPaths walks a wire type and appends "path type" for every key. Mix
// is written as a string or an object (Mix.MarshalJSON).
func schemaPaths(t reflect.Type, prefix string, out *[]string) {
	if name, ok := namedTypes[t]; ok && prefix != name {
		*out = append(*out, prefix+" "+name)
		return
	}
	switch {
	case t == reflect.TypeFor[Mix]():
		*out = append(*out, prefix+" string|object")
		schemaPaths(reflect.TypeFor[struct {
			PromptTokens  float64 `json:"promptTokens"`
			OutputTokens  float64 `json:"outputTokens"`
			PrefixHitRate float64 `json:"prefixHitRate"`
		}](), prefix+"{}", out)
		return
	case t == reflect.TypeFor[time.Time]():
		*out = append(*out, prefix+" string")
		return
	case t == reflect.TypeFor[json.RawMessage]():
		*out = append(*out, prefix+" object")
		return
	}
	switch t.Kind() {
	case reflect.Pointer:
		schemaPaths(t.Elem(), prefix, out)
	case reflect.Slice:
		*out = append(*out, prefix+" array")
		schemaPaths(t.Elem(), prefix+"[]", out)
	case reflect.Map:
		*out = append(*out, prefix+" object")
		schemaPaths(t.Elem(), prefix+".*", out)
	case reflect.Struct:
		if !strings.HasSuffix(prefix, "{}") {
			*out = append(*out, prefix+" object")
		}
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			switch {
			case f.Anonymous && name == "":
				schemaPaths(f.Type, prefix+"{}", out)
			case name == "" || name == "-":
			default:
				schemaPaths(f.Type, strings.TrimSuffix(prefix, "{}")+"."+name, out)
			}
		}
	case reflect.String:
		*out = append(*out, prefix+" string")
	case reflect.Bool:
		*out = append(*out, prefix+" boolean")
	case reflect.Int, reflect.Float64:
		*out = append(*out, prefix+" number")
	default:
		*out = append(*out, prefix+" "+t.Kind().String())
	}
}

// No number where a refusal is: every plan of the synthetic fleets, answered
// and refused, passes the wire check, and a refused limit is a refusal.
func TestPlanRefusalShape(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		h := New(Config{Resolver: &stubResolver{refusePrefill: refuse}, WhatifSchema: "schema-v3"}).Handler()
		id := inputsOf(t, h)
		for _, req := range []PlanRequest{
			{InputsID: id},
			{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(30)}}}},
			{InputsID: id, SLO: &SLORequest{TPOT: &Objective{Statistic: "p90"}}},
			{InputsID: id, SLO: &SLORequest{TPOT: &Objective{Statistic: "p90"}}, Assume: &Assume{TPOTRatio: f64(1.3)},
				Views: &ViewRequest{AllTrafficPerBucket: true}},
		} {
			out, body := plan(t, h, req)
			assert.Empty(t, apitest.CheckFigures(body), "%s", body)
			if refuse {
				require.NotNil(t, out.Limits.Prefill.Refused)
				assert.Nil(t, out.Limits.Prefill.Value)
				assert.Equal(t, "NoPrefillCapacity", out.Limits.Fleet.Refused.Reason)
				assert.Nil(t, out.Limits.Fleet.Value)
				assert.NotNil(t, out.Limits.Chosen.Headroom.Refused, "a headroom under a refused limit is refused")
				// The cap is the lower of both knees: decode's alone is no cap.
				if oc := out.TTFT.Markers.OperatingCap; assert.NotNil(t, oc) && assert.NotNil(t, oc.Refused, "the cap off decode's knee alone") {
					assert.Equal(t, "NoPrefillCapacity", oc.Refused.Reason)
				}
			}
		}
	}
}

// A plan with no rate starts at headroom times the knee that priced when the
// other is refused: a 200 whose rateSource names the knee, with the cap and
// the fleet limit refused for the other knee's reason, and the priced role's
// curve and limit kept. Only a source with no prefill role at all (absent,
// not refused) keeps a cap off decode's knee alone. Before, a refused decode
// knee was a 400, and a refused prefill knee priced the cap and called the
// rate the operating point.
func TestPlanStartsOffTheKneeThatPrices(t *testing.T) {
	for name, c := range map[string]struct {
		r          *stubResolver
		rate       float64
		source     string
		capRefused string
		fleet      string
	}{
		"decode knee refused":  {&stubResolver{pinnedLine: true}, 0.85 * 10, RateSourcePrefillKnee, "PinnedDefaultB", "PinnedDefaultB"},
		"prefill knee refused": {&stubResolver{refusePrefill: true}, 0.85 * 12, RateSourceDecodeKnee, "NoPrefillCapacity", "NoPrefillCapacity"},
		"no prefill role":      {&stubResolver{noPrefillRole: true}, 0.85 * 12, RateSourceOperatingPoint, "", "NoPrefillReplicas"},
		"both knees priced":    {&stubResolver{}, 0.85 * 10, RateSourceOperatingPoint, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := New(Config{Resolver: c.r, WhatifSchema: "schema-v3"}).Handler()
			id := inputsOf(t, h)
			for _, tpot := range []*Objective{nil, {Statistic: "mean"}, {Statistic: "none"}} {
				// A TTFT target loose enough (10 s) that the TTFT's limit
				// sits over the cap. With a TPOT asked (the policy's 12 ms,
				// nil or mean) decode's TPOT limit is 7 r/s by hand, (0.012
				// - 0.005) x 1000: a fleet limit under the knee's start is
				// where the plan starts.
				out, body := plan(t, h, PlanRequest{InputsID: id, SLO: &SLORequest{TTFT: looseTTFT, TPOT: tpot}})
				assert.Empty(t, apitest.CheckFigures(body), "%s", body)
				rate, source := c.rate, c.source
				if c.fleet == "" && (tpot == nil || tpot.Statistic == statisticMean) && 7 < c.rate {
					rate, source = 7, RateSourceFleetLimit
				}
				assert.Equal(t, source, out.Limits.Chosen.RateSource)
				assert.InDelta(t, rate, out.Limits.Chosen.Rate, 1e-9)
				oc := out.TTFT.Markers.OperatingCap
				require.NotNil(t, oc)
				if c.capRefused == "" {
					require.NotNil(t, oc.Value, "the cap: %+v", oc.Refused)
					assert.InDelta(t, c.rate, *oc.Value, 1e-9)
				} else {
					assert.Nil(t, oc.Value, "a cap off one knee alone")
					if assert.NotNil(t, oc.Refused) {
						assert.Equal(t, c.capRefused, oc.Refused.Reason)
					}
				}
				if c.fleet == "" {
					assert.NotNil(t, out.Limits.Fleet.Value)
				} else {
					assert.Nil(t, out.Limits.Fleet.Value, "the fleet limit off one role alone")
					if assert.NotNil(t, out.Limits.Fleet.Refused) {
						assert.Equal(t, c.fleet, out.Limits.Fleet.Refused.Reason)
					}
				}
				assert.NotEmpty(t, out.TTFT.Line.Curve, "the curve up to the knee that priced")
				if c.source == RateSourcePrefillKnee {
					assert.NotNil(t, out.Limits.Prefill.Value, "the prefill limit stays")
					assert.NotNil(t, out.TTFT.Line.AtRate.Figure.Value, "the TTFT at the rate stays")
				}
			}
		})
	}
}

// looseTTFT is a TTFT target (10 s) the stub's fleet limit sits over the
// cap at: 0.99 times the lower knee.
var looseTTFT = &Objective{Statistic: "p90", Target: ptr(10)}

// A plan with no rate starts at the operating-point cap: headroom times the
// lower knee at decode's safe edge, never above that cap. With decode's knee
// (12 r/s) banded down to 8, under the prefill knee (10), the cap is 0.85
// times 8, and so is the rate. Before, the rate was 0.85 times the point
// knee (8.5 r/s) over its own cap (6.8), and an estimate read its trend at
// the rate's share of the point knee (0.68) where the cap's share is 0.85.
// Under the policy's 0.2 s TTFT the stub's fleet limit is the TTFT's, 10
// times (1 - 0.1/0.2) = 5 r/s, under the cap: the plan starts there, at
// the rate its own fleet limit says it serves. Before, it started at the
// cap, 6.8, over that limit.
func TestPlanStartsAtTheCappedKnee(t *testing.T) {
	r := &stubResolver{decodeBand: &whatif.Interval{Lo: 8, Hi: 14}}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	for _, tpot := range []*Objective{nil, {Statistic: "mean"}, {Statistic: "none"}} {
		for _, c := range []struct {
			ttft   *Objective
			rate   float64
			source string
		}{{looseTTFT, 0.85 * 8, RateSourceOperatingPoint}, {nil, 10 * (1 - 0.1/0.2), RateSourceFleetLimit}} {
			out, body := plan(t, h, PlanRequest{InputsID: id, SLO: &SLORequest{TTFT: c.ttft, TPOT: tpot}})
			assert.Empty(t, apitest.CheckFigures(body), "%s", body)
			assert.Equal(t, c.source, out.Limits.Chosen.RateSource)
			oc := out.TTFT.Markers.OperatingCap
			require.NotNil(t, oc)
			require.NotNil(t, oc.Value, "the cap: %+v", oc.Refused)
			assert.InDelta(t, 0.85*8, *oc.Value, 1e-9, "the cap at decode's safe edge")
			assert.InDelta(t, c.rate, out.Limits.Chosen.Rate, 1e-9)
			assert.LessOrEqual(t, out.Limits.Chosen.Rate, *oc.Value, "the rate over its cap")
			if f := out.Limits.Fleet.Value; assert.NotNil(t, f, "the fleet's limit: %+v", out.Limits.Fleet.Refused) {
				assert.LessOrEqual(t, out.Limits.Chosen.Rate, *f, "the rate over the fleet's own limit")
			}
		}
	}
	fl, err := r.Fleet(Knobs{Prefill: 1, Decode: 1})
	require.NoError(t, err)
	cs, err := priceCurves(t.Context(), fl, false, true)
	require.NoError(t, err)
	assert.InDelta(t, 0.85, cs.kneeShare(0.85*8), 1e-12, "the rate's share of the cap's knee")
}

// The cap reads decode's knee as the planner's fleet limit holds it
// (whatif.KneeEdge): at its safe edge, the point with no band, the band's
// lower edge where it reaches under the point, the point where the band
// sits above it. A knee with no known safe edge (a band whose lower edge is
// 0, NaN or +Inf, a point NaN, or a knee answered at 0 in place of a
// refusal) is held as a refused one: at the rate decode served over the
// always-answer factor squared, the cap and the rate there, named "decode
// knee held as refused"; with nothing served the cap is refused, never read
// at decode's point or written as 0, and a plan given no rate starts at
// headroom times the prefill knee, as with decode's knee refused.
// Before, a point NaN banded from 8 left the cap at headroom times the
// prefill knee (17 r/s), over any rate decode is known to hold, and a knee
// answered at 0 in place of a refusal a cap of 0 named the operating point,
// where the planner holds the fleet at headroom times the served rate over
// the factor squared. Prefill 20 r/s (2 replicas), decode 12. A NaN or
// infinite band is not written on the wire (the decode knee's marker
// carries it), so those cases are read off the curve set the plan prices;
// the rest through a plan too.
func TestPlanCapReadsDecodesSafeEdge(t *testing.T) {
	const served = 15.0
	held := served / whatif.AlwaysAnswerFactor / whatif.AlwaysAnswerFactor
	nan := whatif.Answer{Value: math.NaN(), Band: &whatif.Interval{Lo: 8, Hi: 14}}
	// answered is the knee always answer gives in place of pinnedB with nothing
	// known, its flags written out by hand.
	answered := whatif.Answer{Value: 0, Band: &whatif.Interval{}, Flags: []whatif.Flag{"AnsweredRefusal", "RefusedPinnedDefaultB", "NothingKnown"}}
	for name, c := range map[string]struct {
		band   *whatif.Interval
		knee   whatif.Result // in place of decode's 12 r/s, banded
		served float64
		cap    float64 // 0: refused
		reason whatif.Reason
		rate   float64
		source string
		wire   bool
	}{
		"no band":                         {nil, nil, 0, 0.85 * 12, "", 0.85 * 12, RateSourceOperatingPoint, true},
		"band below the point":            {&whatif.Interval{Lo: 8, Hi: 14}, nil, 0, 0.85 * 8, "", 0.85 * 8, RateSourceOperatingPoint, true},
		"band above the point":            {&whatif.Interval{Lo: 13, Hi: 15}, nil, 0, 0.85 * 12, "", 0.85 * 12, RateSourceOperatingPoint, true},
		"lower edge 0":                    {&whatif.Interval{Lo: 0, Hi: 14}, nil, 0, 0, whatif.NoCapacity, 0.85 * 20, RateSourcePrefillKnee, true},
		"lower edge 0, a served rate":     {&whatif.Interval{Lo: 0, Hi: 14}, nil, served, 0.85 * held, "", 0.85 * held, RateSourceDecodeHeld, true},
		"lower edge NaN":                  {&whatif.Interval{Lo: math.NaN(), Hi: 14}, nil, 0, 0, whatif.NoCapacity, 0.85 * 20, RateSourcePrefillKnee, false},
		"lower edge +Inf":                 {&whatif.Interval{Lo: math.Inf(1), Hi: math.Inf(1)}, nil, 0, 0, whatif.NoCapacity, 0.85 * 20, RateSourcePrefillKnee, false},
		"point NaN, band from 8, served":  {nil, nan, served, 0.85 * held, "", 0.85 * held, RateSourceDecodeHeld, true},
		"point NaN, nothing served":       {nil, nan, 0, 0, whatif.NoCapacity, 0.85 * 20, RateSourcePrefillKnee, true},
		"answered refusal, a served rate": {nil, answered, served, 0.85 * held, "", 0.85 * held, RateSourceDecodeHeld, true},
		"answered refusal, none served":   {nil, answered, 0, 0, whatif.PinnedDefaultB, 0.85 * 20, RateSourcePrefillKnee, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := &stubResolver{decodeBand: c.band, decodeKneeAs: c.knee, decodeServed: c.served}
			fl, err := r.Fleet(Knobs{Prefill: 2, Decode: 1})
			require.NoError(t, err)
			cs, err := priceCurves(t.Context(), fl, false, true)
			require.NoError(t, err)
			check := func(what string, oc *Figure, source string, rate float64) {
				require.NotNil(t, oc, what)
				if c.cap == 0 {
					assert.Nil(t, oc.Value, "%s: the cap at decode's point, or at 0", what)
					if assert.NotNil(t, oc.Refused, what) {
						assert.Equal(t, string(c.reason), oc.Refused.Reason, what)
					}
				} else if assert.NotNil(t, oc.Value, "%s: %+v", what, oc.Refused) {
					assert.InDelta(t, c.cap, *oc.Value, 1e-9, what)
					if c.source == RateSourceDecodeHeld {
						assert.Contains(t, oc.Flags, string(whatif.AnsweredRefusal), "%s: a cap held as refused says so", what)
					}
				}
				assert.Equal(t, c.source, source, what)
				assert.InDelta(t, c.rate, rate, 1e-9, what)
			}
			k, _, ok := cs.capKnee()
			require.True(t, ok, "the prefill knee prices")
			check("curves", cs.markers(0.85).OperatingCap, cs.rateSource(), 0.85*k)
			if !c.wire {
				return
			}
			h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
			out, body := plan(t, h, PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2)}, SLO: &SLORequest{TTFT: looseTTFT, TPOT: &Objective{Statistic: "none"}}})
			assert.Empty(t, apitest.CheckFigures(body), "%s", body)
			// The stub's fleet limit is headroom times decode's point
			// (0.85 x 12 r/s), whatever its band: a plan started off the
			// prefill knee (17) starts under it, at it.
			rate, source := out.Limits.Chosen.Rate, out.Limits.Chosen.RateSource
			if c.rate > 0.85*12 {
				assert.Equal(t, RateSourceFleetLimit, source)
				assert.InDelta(t, 0.85*12, rate, 1e-9)
				rate, source = c.rate, c.source
			}
			check("plan", out.TTFT.Markers.OperatingCap, source, rate)
		})
	}
	// With no prefill knee to start from, an unknown edge with nothing
	// served leaves no rate, as the planner refuses the fleet; with a rate
	// served, the plan starts at the knee held as refused.
	r := &stubResolver{noPrefillRole: true, decodeBand: &whatif.Interval{Lo: 0, Hi: 14}}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	code, body := post(t, h, "/v1/plan", PlanRequest{InputsID: inputsOf(t, h)})
	assert.Equal(t, http.StatusBadRequest, code, "%s", body)
	// Each knee by its reason code: prefill's absent, decode's held at 0.
	assert.Contains(t, string(body), string(noPrefillVariant.Reason))
	assert.Contains(t, string(body), string(whatif.NoCapacity))
	r = &stubResolver{noPrefillRole: true, decodeKneeAs: pinnedB, decodeServed: served}
	h = New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	out, body := plan(t, h, PlanRequest{InputsID: inputsOf(t, h)})
	assert.Empty(t, apitest.CheckFigures(body), "%s", body)
	assert.Equal(t, RateSourceDecodeHeld, out.Limits.Chosen.RateSource)
	assert.InDelta(t, 0.85*held, out.Limits.Chosen.Rate, 1e-9)
}

// A prefill knee at no finite positive rate (0 in place of a refusal with
// always answer on, flagged NothingKnown; or NaN) is refused, as decode's
// is: the cap is that refusal, the prefill knee's marker too, and a plan
// given no rate starts at headroom times decode's knee (12 r/s), named so.
// With decode's knee refused as well there is no rate to start at: a 400
// naming both, not a 500. Before, a knee answered at 0 read as a cap of 0
// and the plan started at 0; a NaN one priced a NaN rate.
func TestPlanRefusesAPrefillKneeAtNoRate(t *testing.T) {
	zero := whatif.Answer{Value: 0, Band: &whatif.Interval{},
		Flags: []whatif.Flag{"UnvalidatedTTFT", "AnsweredRefusal", "RefusedNoPrefillCapacity", "NothingKnown"}}
	for name, c := range map[string]struct {
		knee   whatif.Result
		reason whatif.Reason
	}{
		"answered at 0": {zero, whatif.NoPrefillCapacity},
		"NaN":           {whatif.Answer{Value: math.NaN()}, whatif.NoCapacity},
	} {
		t.Run(name, func(t *testing.T) {
			r := &stubResolver{prefillKneeAs: c.knee}
			fl, err := r.Fleet(Knobs{Prefill: 2, Decode: 1})
			require.NoError(t, err)
			cs, err := priceCurves(t.Context(), fl, false, true)
			require.NoError(t, err)
			_, _, ok := cs.capKnee()
			require.True(t, ok, "decode's knee prices")
			m := cs.markers(0.85)
			for what, f := range map[string]*Figure{"cap": m.OperatingCap, "prefill knee": m.PrefillKnee} {
				require.NotNil(t, f, what)
				assert.Nil(t, f.Value, "%s: read off the prefill knee", what)
				if assert.NotNil(t, f.Refused, what) {
					assert.Equal(t, string(c.reason), f.Refused.Reason, what)
				}
			}
			assert.Equal(t, RateSourceDecodeKnee, cs.rateSource())

			h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
			out, body := plan(t, h, PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2)},
				SLO: &SLORequest{TTFT: looseTTFT, TPOT: &Objective{Statistic: "none"}}})
			assert.Empty(t, apitest.CheckFigures(body), "%s", body)
			assert.Equal(t, RateSourceDecodeKnee, out.Limits.Chosen.RateSource)
			assert.InDelta(t, 0.85*12, out.Limits.Chosen.Rate, 1e-9)

			r = &stubResolver{prefillKneeAs: c.knee, decodeKneeAs: pinnedB}
			h = New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
			code, body := post(t, h, "/v1/plan", PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2)}})
			assert.Equal(t, http.StatusBadRequest, code, "%s", body)
			assert.Contains(t, string(body), string(c.reason))
			assert.Contains(t, string(body), string(pinnedB.Reason))
		})
	}
}

// The cap carries decode's knee's flags as the planner's fleet limit
// carries its hold's: where decode's edge sets the cap, and where the knee
// is held as refused whether or not its hold sets it. Prefill 20 r/s.
// Before, a held knee whose hold sat above the prefill knee left the cap
// with no AnsweredRefusal, where the planner's fleet limit carries it.
// A refused knee is held with a TPOT asked; with none, only with always
// answer on, where the plan reads the knee answered (AnsweredRefusal in
// place of the refusal, servedFleet.DecodeKnee): with it off, the cap is
// the knee's refusal (TestFleetLimitAndPlanCapByHand).
func TestPlanCapCarriesTheHoldsFlags(t *testing.T) {
	const prior = string(whatif.DecodeClassPrior)
	f := whatif.AlwaysAnswerFactor
	answered := whatif.AnswerRefused(pinnedB, 0, false)
	for name, c := range map[string]struct {
		knee      whatif.Result
		served    float64
		want      []string // a subset of the cap's flags
		absent    string
		noTPOT    bool // no TPOT asked, always answer on
		capAtHold bool // the cap is 0.85 x served / f^2
	}{
		"held, binding":                {knee: pinnedB, served: 15, want: []string{"AnsweredRefusal", "RefusedPinnedDefaultB"}, capAtHold: true},
		"held, not binding":            {knee: pinnedB, served: 30 * f * f, want: []string{"AnsweredRefusal", "RefusedPinnedDefaultB"}},
		"known, binding":               {knee: whatif.Answer{Value: 12, Flags: []whatif.Flag{whatif.DecodeClassPrior}}, want: []string{prior}},
		"known, not binding":           {knee: whatif.Answer{Value: 30, Flags: []whatif.Flag{whatif.DecodeClassPrior}}, absent: prior},
		"known, not binding, a served": {knee: whatif.Answer{Value: 30, Flags: []whatif.Flag{whatif.DecodeClassPrior}}, served: 15, absent: prior},
		"held, binding, no TPOT, always answer": {knee: answered, served: 15, noTPOT: true,
			want: []string{"AnsweredRefusal", "RefusedPinnedDefaultB"}, capAtHold: true},
		"held, not binding, no TPOT, always answer": {knee: answered, served: 30 * f * f, noTPOT: true,
			want: []string{"AnsweredRefusal", "RefusedPinnedDefaultB"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := &stubResolver{decodeKneeAs: c.knee, decodeServed: c.served, alwaysAnswer: c.noTPOT}
			fl, err := r.Fleet(Knobs{Prefill: 2, Decode: 1})
			require.NoError(t, err)
			cs, err := priceCurves(t.Context(), fl, !c.noTPOT, true)
			require.NoError(t, err)
			require.Equal(t, !c.noTPOT, cs.tpotAsked)
			oc := cs.markers(0.85).OperatingCap
			require.NotNil(t, oc)
			require.NotNil(t, oc.Value, "%+v", oc.Refused)
			assert.Subset(t, oc.Flags, c.want)
			if c.absent != "" {
				assert.NotContains(t, oc.Flags, c.absent)
			}
			if c.capAtHold {
				assert.InDelta(t, 0.85*c.served/f/f, *oc.Value, 1e-9, "the hold sets the cap")
			}
		})
	}
}

// On a tie between the prefill knee and decode's knee held as refused, the
// cap is prefill's, as the planner's hold binds only strictly under the
// TTFT's knee (fleetRate): the plan's rate source is the operating point,
// not "decode knee held as refused". Before, the source was picked by
// comparing the cap's knee to decode's edge by value, which a tie passes.
// Prefill 20 r/s; decode's pinned knee held at a rate served that holds it
// at exactly 20.
// The same with no TPOT asked and always answer on, where the plan reads
// the knee answered in place of its refusal (with it off, the cap is the
// refusal).
func TestPlanRateSourceOnATieIsPrefills(t *testing.T) {
	f := whatif.AlwaysAnswerFactor
	served := 20 * f * f
	for i := 0; i < 64 && served/f/f != 20; i++ {
		served = math.Nextafter(served, math.Inf(int(math.Copysign(1, 20-served/f/f))))
	}
	for name, c := range map[string]struct {
		knee      whatif.Result
		tpotAsked bool
	}{
		"a TPOT asked":              {pinnedB, true},
		"no TPOT, always answer on": {whatif.AnswerRefused(pinnedB, 0, false), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := &stubResolver{decodeKneeAs: c.knee, decodeServed: served, alwaysAnswer: !c.tpotAsked}
			fl, err := r.Fleet(Knobs{Prefill: 2, Decode: 1})
			require.NoError(t, err)
			cs, err := priceCurves(t.Context(), fl, c.tpotAsked, true)
			require.NoError(t, err)
			require.Equal(t, whatif.KneeHeldAsRefused, cs.decode.How)
			require.Equal(t, 20.0, cs.decode.Edge, "the tie")
			k, fromDecode, ok := cs.capKnee()
			require.True(t, ok)
			assert.Equal(t, 20.0, k)
			assert.False(t, fromDecode, "a tie is prefill's")
			assert.Equal(t, RateSourceOperatingPoint, cs.rateSource())
		})
	}
}

// With always answer on, decode's knee with no known safe edge and nothing
// served is held at 0, and the planner answers the fleet's limit there:
// 0 r/s, flagged AnsweredRefusal, RefusedNoCapacity and NothingKnown. The
// plan writes that limit, with and without headroom and at each +1 step,
// as the refusal it stands for, the reason the cap is refused for: never a
// limit of 0 nor a negative headroom. The plan starts at headroom times
// the prefill knee, and the page says the fleet limit is refused, which it
// is. Before, limits.fleet read 0, the headroom -17 r/s.
//
// The limit here is the stub's, written by hand with one refusal flag: it
// checks how the plan writes such a limit, not which refusal the planner
// names. That the planner's limit at 0 names the cap's refusal whatever
// else is refused (it moves the binding bound's refusal last, fleetRate)
// is the capacity planner's TestFleetLimitAndPlanCapAgreeOnEveryKnee.
func TestPlanWritesAFleetLimitHeldAtNothingAsItsRefusal(t *testing.T) {
	// The planner's fleet limit as it answers it, its flags written out.
	zero := whatif.Answer{Value: 0, Band: &whatif.Interval{},
		Flags: []whatif.Flag{"AnsweredRefusal", "RefusedNoCapacity", "NothingKnown"}}
	for name, knee := range map[string]whatif.Result{
		"point NaN":    whatif.Answer{Value: math.NaN(), Band: &whatif.Interval{Lo: 8, Hi: 14}},
		"lower edge 0": nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := &stubResolver{decodeKneeAs: knee, alwaysAnswer: true, fleetAs: zero}
			if knee == nil {
				r.decodeBand = &whatif.Interval{Lo: 0, Hi: 14}
			}
			h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
			out, body := plan(t, h, PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2)},
				SLO: &SLORequest{TTFT: looseTTFT, TPOT: &Objective{Statistic: "none"}}})
			assert.Empty(t, apitest.CheckFigures(body), "%s", body)
			oc := out.TTFT.Markers.OperatingCap
			require.NotNil(t, oc)
			require.NotNil(t, oc.Refused, "the cap: %+v", oc.Value)
			assert.Equal(t, string(whatif.NoCapacity), oc.Refused.Reason)
			for what, f := range map[string]Figure{"fleet": out.Limits.Fleet.Figure, "without headroom": out.Limits.Fleet.WithoutHeadroom,
				"prefill +1": out.Marginal.PrefillPlusOne.Limit, "decode +1": out.Marginal.DecodePlusOne.Limit, "headroom": out.Limits.Chosen.Headroom} {
				assert.Nil(t, f.Value, "%s: written as 0", what)
				if assert.NotNil(t, f.Refused, what) {
					assert.Equal(t, oc.Refused.Reason, f.Refused.Reason, "%s: refused for the cap's reason", what)
				}
			}
			assert.Equal(t, RateSourcePrefillKnee, out.Limits.Chosen.RateSource)
			assert.InDelta(t, 0.85*20, out.Limits.Chosen.Rate, 1e-9)
		})
	}
}

// The checker itself: a refusal beside a number, and a refusal written as 0,
// are each found.
func TestCheckFiguresFindsBreaches(t *testing.T) {
	assert.Len(t, apitest.CheckFigures([]byte(`{"limits": {"prefill": {"value": 3, "refused": {"reason": "Saturated"}}}}`)), 1)
	assert.Len(t, apitest.CheckFigures([]byte(`{"limits": {"prefill": {"value": 0}}}`)), 1)
	assert.Empty(t, apitest.CheckFigures([]byte(`{"limits": {"chosen": {"rate": 2, "headroom": {"value": 0}}}}`)))
}

// counted is a server on the stub with its curve sets and limit entries
// counted.
func counted(t *testing.T) (h http.Handler, curves, limits *int) {
	t.Helper()
	curves, limits = new(int), new(int)
	s := New(Config{Resolver: &stubResolver{}, WhatifSchema: "schema-v3"})
	s.onCurves = func() { *curves++ }
	s.onLimits = func() { *limits++ }
	return s.Handler(), curves, limits
}

// The curves follow the knobs, not the rate or the targets: the same scenario
// is the same id and the same bytes, priced once; a rate or a target moves the
// id and prices no curve; a replica count prices a new curve set.
func TestCaching(t *testing.T) {
	h, curves, limits := counted(t)
	id := inputsOf(t, h)
	base := PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(4)}}}}
	a, aBody := plan(t, h, base)
	require.Equal(t, 1, *curves)
	b, bBody := plan(t, h, base)
	assert.Equal(t, a.ScenarioID, b.ScenarioID)
	assert.Equal(t, aBody, bBody)
	assert.Equal(t, 1, *curves, "the same scenario priced its curves again")

	require.Equal(t, 1, *limits)

	// A rate move prices the points alone.
	moved := base
	moved.Traffic = &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(5)}}}
	c, _ := plan(t, h, moved)
	assert.NotEqual(t, a.ScenarioID, c.ScenarioID)
	assert.Equal(t, 5.0, c.Limits.Chosen.Rate)
	assert.Equal(t, 1, *curves, "a rate priced the curves again")
	assert.Equal(t, 1, *limits, "a rate priced the limits again")
	assert.Equal(t, a.Limits.Fleet, c.Limits.Fleet)

	// A target move prices the limits, not the curves.
	moved.SLO = &SLORequest{TTFT: &Objective{Target: f64(0.5)}}
	e, _ := plan(t, h, moved)
	assert.NotEqual(t, c.ScenarioID, e.ScenarioID)
	assert.Equal(t, 1, *curves, "a target priced the curves again")
	assert.Equal(t, 2, *limits, "a target must price its own limits")
	assert.Equal(t, []string{"Poisson arrivals", "a stub's note at the target", "a stub's note at the rate"}, e.Assumed)

	more := base
	more.Fleet = &FleetKnob{Prefill: intp(2)}
	d, _ := plan(t, h, more)
	assert.NotEqual(t, a.ScenarioID, d.ScenarioID)
	assert.Equal(t, 2, *curves, "a replica count must price its own curves")
	assert.Equal(t, 3, *limits, "a replica count must price its own limits")
}

// Every knob that reaches a fleet prices a curve set of its own: a cache key
// that dropped one would serve one fleet's curves for another.
func TestCachingEveryKnobKeysTheCurves(t *testing.T) {
	h, curves, _ := counted(t)
	id := inputsOf(t, h)
	at := func(r PlanRequest) PlanRequest {
		r.InputsID = id
		if r.Traffic == nil {
			r.Traffic = &Traffic{}
		}
		r.Traffic.Classes = &Classes{Critical: &ClassRate{Rate: f64(4)}}
		return r
	}
	base := PlanRequest{SLO: &SLORequest{TPOT: &Objective{Statistic: "none"}}}
	plan(t, h, at(base))
	require.Equal(t, 1, *curves)
	for name, r := range map[string]PlanRequest{
		"arrivalCV2":            {Traffic: &Traffic{ArrivalCV2: f64(2)}, SLO: base.SLO},
		"assume.vp":             {Assume: &Assume{VP: f64(1000)}, SLO: base.SLO},
		"assume.a":              {Assume: &Assume{A: f64(0.01)}, SLO: base.SLO},
		"assume.promptCV":       {Assume: &Assume{PromptCV: f64(1)}, SLO: base.SLO},
		"assume.routerHop":      {Assume: &Assume{RouterHop: f64(0.01)}, SLO: base.SLO},
		"mix.promptTokens":      {Traffic: &Traffic{Mix: &Mix{PromptTokens: 2000}}, SLO: base.SLO},
		"mix.outputTokens":      {Traffic: &Traffic{Mix: &Mix{OutputTokens: 500}}, SLO: base.SLO},
		"mix.prefixHitRate":     {Traffic: &Traffic{Mix: &Mix{PrefixHitRate: f64(0.5)}}, SLO: base.SLO},
		"ttft.statistic":        {SLO: &SLORequest{TTFT: &Objective{Statistic: "p95"}, TPOT: base.SLO.TPOT}},
		"tpot asked":            {SLO: &SLORequest{TPOT: &Objective{Statistic: "mean", Target: f64(0.012)}}},
		"tpot.statistic":        {SLO: &SLORequest{TPOT: &Objective{Statistic: "p90", Target: f64(0.012)}}},
		"assume.tpotRatio":      {SLO: &SLORequest{TPOT: &Objective{Statistic: "p90", Target: f64(0.012)}}, Assume: &Assume{TPOTRatio: f64(1.3)}},
		"fleet.decode":          {Fleet: &FleetKnob{Decode: intp(3)}, SLO: base.SLO},
		"fleet.prefill":         {Fleet: &FleetKnob{Prefill: intp(3)}, SLO: base.SLO},
		"headroom (no new set)": {Headroom: f64(0.5), SLO: base.SLO},
	} {
		before := *curves
		plan(t, h, at(r))
		want := before + 1
		if name == "headroom (no new set)" {
			want = before
		}
		assert.Equal(t, want, *curves, "%s", name)
	}
}

// The per-bucket view is part of the limits' key: asking it prices a limit
// entry with every bucket line's point B.
func TestCachingTheViewKeysTheLimits(t *testing.T) {
	h, _, limits := counted(t)
	id := inputsOf(t, h)
	base := PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(4)}}}}
	out, _ := plan(t, h, base)
	require.Equal(t, 1, *limits)
	assert.Empty(t, out.TTFT.PerBucket)
	base.Views = &ViewRequest{AllTrafficPerBucket: true}
	out, _ = plan(t, h, base)
	assert.Equal(t, 2, *limits, "the view priced no limits of its own")
	require.Len(t, out.TTFT.PerBucket, len(defaultBuckets))
	for _, l := range out.TTFT.PerBucket {
		assert.True(t, l.AtTarget.Rate.Value != nil || l.AtTarget.Rate.Refused != nil, "bucket %s: no point B", l.Bucket)
	}
}

// The marginal steps read one more replica of each role, and the binding
// role is the one with the lower limit.
func TestMarginal(t *testing.T) {
	h := New(Config{Resolver: &stubResolver{}, WhatifSchema: "schema-v3"}).Handler()
	out, _ := plan(t, h, PlanRequest{InputsID: inputsOf(t, h)})
	assert.Equal(t, FleetCounts{Prefill: 2, Decode: 1}, out.Marginal.PrefillPlusOne.Fleet)
	assert.Equal(t, FleetCounts{Prefill: 1, Decode: 2}, out.Marginal.DecodePlusOne.Fleet)
	// Prefill: knee 10, limit 10 x (1 - 0.1/0.2) = 5. Decode: TPOT 12 ms
	// allows 7, under its cap 0.85 x 12. Prefill binds at 5.
	assert.Equal(t, []string{"prefill"}, out.Limits.Fleet.Binding)
	assert.InDelta(t, 5, *out.Limits.Fleet.Value, 1e-12)
	// +1 prefill: knee 20, the lower knee decode's 12, limit 6: +1.
	require.NotNil(t, out.Marginal.PrefillPlusOne.Delta.Value)
	assert.InDelta(t, 1, *out.Marginal.PrefillPlusOne.Delta.Value, 1e-12)
	// +1 decode: the role that does not bind changes nothing.
	require.NotNil(t, out.Marginal.DecodePlusOne.Delta.Value)
	assert.InDelta(t, 0, *out.Marginal.DecodePlusOne.Delta.Value, 1e-12)
	assert.Equal(t, []string{"prefill"}, out.Marginal.DecodePlusOne.Binding)
}

// A request asked wrongly is a 400 naming the field; an unknown id a 404.
func TestRequestsRefused(t *testing.T) {
	h := New(Config{Resolver: &stubResolver{}, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	for name, c := range map[string]struct {
		body any
		code int
		want string
	}{
		"regular class":   {PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Regular: &ClassRate{Rate: f64(1)}}}}, 400, "regular"},
		"zero rate":       {PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(0)}}}}, 400, "critical.rate"},
		"replicas":        {PlanRequest{InputsID: id, Fleet: &FleetKnob{Decode: intp(65)}}, 400, "fleet.decode"},
		"statistic":       {PlanRequest{InputsID: id, SLO: &SLORequest{TTFT: &Objective{Statistic: "p100"}}}, 400, "slo.ttft.statistic"},
		"headroom":        {PlanRequest{InputsID: id, Headroom: f64(1.5)}, 400, "headroom"},
		"ratio on mean":   {PlanRequest{InputsID: id, Assume: &Assume{TPOTRatio: f64(1.3)}}, 400, "tpotRatio"},
		"bucket no view":  {PlanRequest{InputsID: id, SLO: &SLORequest{TTFT: &Objective{BucketTargets: map[string]float64{"8k": 1}}}}, 400, "allTrafficPerBucket"},
		"no such bucket":  {PlanRequest{InputsID: id, Views: &ViewRequest{AllTrafficPerBucket: true}, SLO: &SLORequest{TTFT: &Objective{BucketTargets: map[string]float64{"2k": 1}}}}, 400, "no such bucket"},
		"fleet's own":     {PlanRequest{InputsID: id, Assume: &Assume{VP: f64(2e9)}}, 400, "assume-vp"},
		"unknown id":      {PlanRequest{InputsID: "sha256:none"}, 404, "unknown inputsId"},
		"unknown field":   {map[string]any{"inputsId": id, "rate": 3}, 400, "unknown field"},
		"resolver's":      {InputsRequest{Model: "bad"}, 400, "no model bad"},
		"mix not a shape": {map[string]any{"inputsId": id, "traffic": map[string]any{"mix": "recorded"}}, 400, "mix"},
	} {
		t.Run(name, func(t *testing.T) {
			path := "/v1/plan"
			if _, ok := c.body.(InputsRequest); ok {
				path = "/v1/inputs"
			}
			code, body := post(t, h, path, c.body)
			assert.Equal(t, c.code, code, "%s", body)
			assert.Contains(t, string(body), c.want)
		})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code, "GET /v1/models is not built")
}
