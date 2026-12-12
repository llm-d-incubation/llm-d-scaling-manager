package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The split pair: a prefill role-EPP given as its ConfigMap, a decode
// role-EPP as its EndpointPickerConfig (synthetic values).
var splitPair = []string{
	"--router-config", "role=prefill:testdata/router-config/split-prefill-configmap.yaml",
	"--router-config", "role=decode:testdata/router-config/split-decode.yaml",
}

// A provided prefill and decode pair is read, the ConfigMap unwrapped, and
// every value flow control is priced on carries its source: provided, none
// assumed. The inputs document the panel draws names them too.
func TestRouterGate_AProvidedPairIsReadWithItsSources(t *testing.T) {
	r := parseRouterFlags(t, "--router-config=role=prefill:testdata/router-config/split-prefill-configmap.yaml",
		"--router-config=role=decode:testdata/router-config/split-decode.yaml")
	require.NoError(t, r.check(os.ReadFile))
	read := r.flowControlRead(nil)
	assert.Empty(t, read.Assumed)
	assert.Equal(t, domain.RolePrefill, read.Role)
	for _, c := range []struct {
		name string
		p    domain.Param[float64]
		want float64
	}{
		{"queueDepthThreshold", read.QueueThreshold, 4},
		{"kvCacheUtilThreshold", read.KVThreshold, 1},
		{"maxConcurrency", read.RequestCap, 8},
		{"maxTokenConcurrency", read.TokenCap, 1400000},
		{"prefill TTL", read.TTLSeconds, 900},
		{"decode TTL", read.DecodeTTLSeconds, 20},
	} {
		assert.Equal(t, c.want, c.p.Value, c.name)
		assert.Equal(t, domain.ParamProvided, c.p.Source, c.name)
	}
	assert.Equal(t, []string{"prefill-queue", "prefill-concurrency"}, read.Detectors, "the prefill stage's two detectors, in the configuration's order")

	params := r.routerParams(nil)
	var ttls []string
	for _, p := range params {
		if p.Param == "ttl" {
			ttls = append(ttls, p.Role+" "+p.Value+" "+p.Source)
		}
	}
	assert.Equal(t, []string{"prefill 900 s provided", "decode 20 s provided"}, ttls)
}

// With no configuration given and none recorded, every answer still reads
// the gate: the router's defaults, source default, flagged on the panel.
func TestRouterGate_NothingGivenIsTheDefaultsNamed(t *testing.T) {
	r := parseRouterFlags(t)
	require.NoError(t, r.check(os.ReadFile))
	read := r.flowControlRead(nil)
	assert.NotEmpty(t, read.Assumed)
	assert.Equal(t, [2]float64{domain.DefaultGateQueueDepth, domain.DefaultGateKVThreshold},
		[2]float64{read.QueueThreshold.Value, read.KVThreshold.Value})
	params := r.routerParams(nil)
	require.NotEmpty(t, params, "the panel names the defaults it priced")
	for _, p := range params {
		assert.Equal(t, string(domain.ParamDefault), p.Source, "%+v", p)
	}
}

// routerItem is an item of an answer's output that names the router's gate:
// a line from --router-config, the flow-control line, or its flag.
func routerItem(item string) bool {
	return strings.Contains(item, "(--"+routerConfigFlag+")") || strings.HasPrefix(item, "flow-control thresholds") ||
		strings.HasPrefix(item, "router flow-control gate") || item == string(flowControlThresholdsAssumed)
}

// withoutRouterItems is out with every item routerItem names taken out of
// each line. Each figure's envelope verdict is kept: a configuration that
// writes out the defaults states nothing (routerConfigFlags.statedOutside).
// An item ends at a "; " outside parentheses: a gate line's source says
// "default (band; ...)".
func withoutRouterItems(out string) string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		lead := strings.TrimSuffix(l, strings.TrimLeft(l, " "))
		body, prefix := strings.TrimLeft(l, " "), ""
		if rest, ok := strings.CutPrefix(body, "assumed "); ok {
			body, prefix = rest, "assumed "
		}
		kept := slices.DeleteFunc(splitItems(body), routerItem)
		lines[i] = lead + prefix + strings.Join(kept, "; ")
	}
	return strings.Join(lines, "\n")
}

// splitItems splits s at each "; " that no parenthesis encloses.
func splitItems(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '(':
			depth++
		case s[i] == ')':
			depth--
		case depth == 0 && strings.HasPrefix(s[i:], "; "):
			out = append(out, s[start:i])
			start = i + 2
			i++
		}
	}
	return append(out, s[start:])
}

// A configuration that writes out the router's defaults prices exactly what
// no configuration does: the answers are byte for byte the same but for the
// lines that name the gate and the flag that says it was assumed, every
// verdict included: the validation runs priced those defaults, so the file
// puts no figure outside the validated region. The second question is bound
// by the prefill flow-control onset, so a threshold that differed would move
// its rate.
func TestRouterGate_TheDefaultsWrittenOutAnswerAsNoConfiguration(t *testing.T) {
	for _, extra := range [][]string{nil, {"--router-wait-in-prefill=false"}} {
		base := q32TTFT(slices.Concat([]string{"slo-to-rate", "--ttft", "22.71s@p95", "--assume-prompt-cv", "0.0577", "--arrival-cv2", "4",
			"--flow-control", "on"}, extra)...)
		none, code := runCmd(t, base...)
		require.Equal(t, 0, code, none)
		given, code := runCmd(t, append(slices.Clone(base), "--router-config", "testdata/router-config/defaults-epp.yaml")...)
		require.Equal(t, 0, code, given)
		assert.Contains(t, none, string(flowControlThresholdsAssumed), "%v: nothing read: flagged", extra)
		assert.NotContains(t, given, string(flowControlThresholdsAssumed), "%v: read from the file: not flagged", extra)
		assert.NotEqual(t, none, given, "%v: the gate's lines differ", extra)
		assert.Equal(t, withoutRouterItems(none), withoutRouterItems(given), "%v", extra)
		assert.NotContains(t, given, "--router-config stated", "%v: the defaults written out state nothing", extra)
		if extra != nil {
			require.Regexp(t, `(?m)^prefill .*prefill flow-control onset`, none, "precondition: the onset binds")
			require.Contains(t, none, "validated in-sample", "precondition: a figure the file could put outside")
		}
	}
}

// A configuration states itself, and puts the figures outside the validated
// region, only where it moves a value flow control is priced on from the
// gate the answer reads without it; the gate-form flags whenever given. The
// server's copy of the flags, which no parse marks set, states the same.
func TestRouterGate_OnlyAGateThatMovesIsStated(t *testing.T) {
	const defaults = "--router-config=testdata/router-config/defaults-epp.yaml"
	recorded := &domain.RouterGate{EPPs: []domain.EPPGate{{Role: domain.RouterRoleSingle, Stages: []domain.GateStage{{
		Name: "utilization-detector", Detector: domain.Param[string]{Value: domain.DetectorUtilization, Source: domain.ParamMetric},
		Cap: domain.Param[float64]{Value: 3, Source: domain.ParamMetric}, KV: domain.Param[float64]{Value: 0.8, Source: domain.ParamMetric}}}}}}
	for _, c := range []struct {
		name     string
		args     []string
		recorded *domain.RouterGate
		want     []string
	}{
		{"nothing given", nil, nil, nil},
		{"the defaults written out", []string{defaults}, nil, nil},
		{"recorded, no file", []string{"--router-config=" + routerConfigRecorded}, nil, nil},
		{"the defaults written out, a threshold at its default", []string{defaults, "--gate-threshold=5"}, nil, nil},
		{"the defaults written out, the TTL only", []string{defaults, "--prefill-epp-ttl=900s"}, nil, nil},
		{"a stricter threshold", []string{defaults, "--gate-threshold=4"}, nil, []string{routerConfigFlag, "gate-threshold"}},
		{"the split pair", splitPair, nil, []string{routerConfigFlag}},
		{"the defaults over a recorded threshold of 3", []string{defaults}, recorded, nil},
		{"recorded, no file, over a recorded threshold of 3", []string{"--router-config=" + routerConfigRecorded}, recorded, nil},
		{"the defaults written out, a decode form", []string{defaults, "--gate-forms=a"}, nil, []string{"gate-forms"}},
	} {
		r := parseRouterFlags(t, c.args...)
		require.NoError(t, r.check(os.ReadFile), c.name)
		assert.Equal(t, c.want, r.statedOutside(c.recorded), c.name)
		f := &answerFlags{set: map[string]bool{}, router: *r}
		var want []string
		for _, name := range c.want {
			want = append(want, "--"+name)
		}
		assert.Equal(t, want, f.statedOutside(c.recorded), "%s: the server's flags, none marked set", c.name)
	}
}

var rateAtSLO = regexp.MustCompile(`(?m)^prefill\s+([0-9.]+) r/s`)

// prefillRate is the prefill row's rate at the SLO in an slo-to-rate answer.
func prefillRate(t *testing.T, out string) float64 {
	t.Helper()
	m := rateAtSLO.FindStringSubmatch(out)
	require.NotNil(t, m, out)
	v, err := strconv.ParseFloat(m[1], 64)
	require.NoError(t, err)
	return v
}

// The split pair gates prefill sooner than the router's defaults: at most 4
// waiting, not 5, and at most 8 in flight, so the rate the TTFT target
// holds is lower; never higher.
func TestRouterGate_TheSplitPairLowersTheRateAtTheTarget(t *testing.T) {
	base := q32TTFT("slo-to-rate", "--ttft", "22.71s@p95", "--assume-prompt-cv", "0.0577", "--arrival-cv2", "4", "--flow-control", "on",
		"--router-wait-in-prefill=false")
	none, code := runCmd(t, base...)
	require.Equal(t, 0, code, none)
	given, code := runCmd(t, append(slices.Clone(base), splitPair...)...)
	require.Equal(t, 0, code, given)
	before, after := prefillRate(t, none), prefillRate(t, given)
	assert.Less(t, after, before, "the stricter gate holds less rate:\n%s\n---\n%s", none, given)
}

// The planner and its server never read the cluster for the router's gate:
// no file of the planner, its API or its capture names the collector's API
// reader for the gate (SetRouterGateReader), turns on the gate's read
// (RecordRouterGate) or reads it (CollectRouterGate). The gate comes from
// the recording or the files given.
func TestRouterGate_ThePlannerNeverReadsTheCluster(t *testing.T) {
	var found []string
	for _, dir := range []string{".", "../../internal/whatifapi", "../../internal/whatifsource"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		require.NoError(t, err)
		require.NotEmpty(t, files, dir)
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, file, nil, 0)
			require.NoError(t, err, file)
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					switch x.Sel.Name {
					case "SetRouterGateReader", "RecordRouterGate", "CollectRouterGate":
						found = append(found, fset.Position(x.Pos()).String()+": "+x.Sel.Name)
					}
				case *ast.KeyValueExpr:
					if k, ok := x.Key.(*ast.Ident); ok && k.Name == "RecordRouterGate" {
						found = append(found, fset.Position(k.Pos()).String()+": sets RecordRouterGate")
					}
				}
				return true
			})
		}
	}
	assert.Empty(t, found, "the planner reads the router's gate from the recording or the files given, never the cluster")
}
