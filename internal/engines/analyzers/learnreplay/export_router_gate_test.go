package learnreplay

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// Every word a gate holds is in the export's vocabulary.
func TestVocabulary_HoldsEveryRouterGateWord(t *testing.T) {
	for _, w := range domain.RouterGateWords() {
		assert.True(t, vocabulary[w], "%q is not in the export's vocabulary", w)
	}
}

// routerGateRecording is a recording of one Analyze whose input carries a
// router gate full of names a cluster gives: detector and step names, a
// build, the object a read stopped at, and notes quoting them.
func routerGateRecording(t *testing.T) []byte {
	t.Helper()
	const ns, model = "payroll", "acme-llm"
	in := ttftInput()
	in.Namespace, in.ModelID = ns, model
	row := &in.ReplicaMetrics[0]
	row.Namespace, row.ModelID, row.PodName = ns, model, "payroll-7f9c4-x7k2p"
	src := domain.ParamCluster
	in.RouterGate = &domain.RouterGate{
		Layout: domain.Param[string]{Value: domain.RouterLayoutCoordinated, Source: domain.ParamMetric},
		Form:   domain.Param[string]{Value: "b2", Source: domain.ParamProvided, Note: "--gate-form"},
		EPPs: []domain.EPPGate{{Role: domain.RoleDecode,
			Version:    domain.Param[string]{Value: "payroll-branch-build", Source: domain.ParamMetric},
			TTLSeconds: domain.Param[float64]{Value: 20, Source: src},
			Stages: []domain.GateStage{{Name: "payroll-decode-cap", Feed: domain.FeedOwnInFlight,
				Detector: domain.Param[string]{Value: domain.DetectorConcurrency, Source: src},
				Cap:      domain.Param[float64]{Value: 20, Source: src, Band: domain.ParamBand{Low: 10, High: 30}},
				Mode:     domain.Param[string]{Value: domain.ModeRequests, Source: src}}},
			Read:  domain.ConfigRead{Outcome: domain.ReadOK},
			Notes: []string{"detector payroll-decode-cap sets endpointOverrides"}},
			{Role: domain.RolePrefill, Stages: []domain.GateStage{{Stage: domain.RoleDecode, Name: "payroll-peer",
				Feed: domain.FeedUnresolved, Credit: domain.Param[bool]{Source: src, Note: `the in-flight producer "payroll-peer" is not in this config`}}},
				Read: domain.ConfigRead{Outcome: domain.ReadForbidden, Verb: "get", Resource: "configmaps", Namespace: ns,
					Name: "payroll-epp-config", Detail: "payroll-epp-config is forbidden"}}},
		Coordinator: &domain.CoordinatorGate{Steps: []string{"payroll-render", "prefill", "decode"}},
		Notes:       []string{"several EPPs serve payroll"},
	}
	f := newFixture(replayAt)
	f.buf.Reset()
	rec := learnrec.New(f.buf, 0)
	f.attach(rec)
	rec.Record(learnrec.KindStart, replayAt, defaultStart())
	f.store.FileScaleTarget(ns, model, "v", "H100", 1, capacity.EngineParams{Engine: inferenceengine.EngineVLLM,
		MaxNumSeqs: 64, ModelPath: model, Image: "img:1"}, false, replayAt)
	_, err := f.sat.Analyze(context.Background(), in)
	require.NoError(t, err)
	require.NoError(t, rec.Err())
	return bytes.Clone(f.buf.Bytes())
}

// A recording with a gate exports: the gate's words are kept, every name
// in it is renamed or redacted, and the export replays byte for byte.
func TestExport_KeepsTheRouterGateWordsAndHidesItsNames(t *testing.T) {
	raw := routerGateRecording(t)
	require.Contains(t, string(raw), `"RouterGate":`, "precondition: the recording holds the gate")
	require.Contains(t, string(raw), "payroll-decode-cap", "precondition: the recording holds a name")

	out, _, err := Export(raw, ExportOptions{Key: []byte("k")})
	require.NoError(t, err)
	assert.NotContains(t, string(out), "payroll", "the export kept a name")
	assert.NotContains(t, string(out), "acme-llm", "the export kept a name")
	for _, want := range []string{
		`"Value":"` + domain.RouterLayoutCoordinated + `"`, `"Value":"` + domain.DetectorConcurrency + `"`,
		`"Value":"` + domain.ModeRequests + `"`, `"Value":"b2"`, `"Feed":"` + domain.FeedOwnInFlight + `"`,
		`"Outcome":"forbidden"`, `"Verb":"get"`, `"Resource":"configmaps"`, `"Stage":"decode"`,
	} {
		assert.Contains(t, string(out), want, "the export changed a gate word")
	}

	r, err := Replay(context.Background(), out, Options{Mode: Fidelity})
	require.NoError(t, err)
	assert.Empty(t, r.Failed())
	assert.Empty(t, r.Mismatches)
	assert.Equal(t, string(out), string(r.Recording), "the export replays byte for byte")
}
