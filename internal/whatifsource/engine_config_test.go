package whatifsource

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// detailSteps is the steps of the engine-detail fixture: t0 to t0+45s.
const detailSteps = 4

// detailFleet is one decode Pod with its row's two series, and with withDetail
// the series the engine-detail option reads: the three timing histograms, a
// controller's llmsm_engine_config whose batch cap changes after the second
// step (scraped without honorLabels, so the variant's namespace is
// exported_namespace), another namespace's series that must not be read, and
// vLLM's cache_config_info.
func detailFleet(t *testing.T, withDetail bool) *promtest.Server {
	t.Helper()
	early := func(at time.Time) bool { return at.Before(t0.Add(30 * time.Second)) }
	late := func(at time.Time) bool { return !early(at) }
	always := func(time.Time) bool { return true }
	return engineDetailFleet(t, withDetail, []controllerSeries{{"256", early, testNS}, {"512", late, testNS},
		{"1", always, "other"}}, always)
}

// controllerSeries is one llmsm_engine_config series of the fixture: its
// batch cap, the steps it is exported at, and the variant namespace it names.
type controllerSeries struct {
	seqs   string
	during func(time.Time) bool
	ns     string
}

// stepAt is the fixture's step i.
func stepAt(i int) time.Time { return t0.Add(time.Duration(i) * 15 * time.Second) }

// engineDetailFleet is detailFleet with the controller's series given, and
// the cache series exported at the steps cacheDuring names.
func engineDetailFleet(t *testing.T, withDetail bool, controllers []controllerSeries,
	cacheDuring func(time.Time) bool) *promtest.Server {
	t.Helper()
	srv := promtest.New()
	baseFleet(t, srv, testPod)
	if !withDetail {
		return srv
	}
	for _, q := range []string{registration.QueryPrefillTimeBuckets, registration.QueryDecodeTimeBuckets,
		registration.QueryKVTransferTimeBuckets} {
		srv.Add(promQL(t, q),
			promtest.Const(podLabels(testPod, "le", "0.1"), 2),
			promtest.Const(podLabels(testPod, "le", "+Inf"), 3))
	}
	var series []promtest.Series
	for _, c := range controllers {
		series = append(series, promtest.Series{Labels: map[string]string{
			"namespace": "scaling-manager-system", "exported_namespace": c.ns, "pod": "controller-0", "instance": "10.0.0.9:8443",
			"model_name": testModel, "variant_name": "m-dec", "engine": "vllm", "accelerator": "H100", "gpus": "2",
			"effective_max_batched_tokens": "8192", "max_num_seqs": c.seqs, "tensor_parallel_size": "2",
			"pipeline_parallel_size": "1", "data_parallel_size": "1", "expert_parallel": "false",
			"kv_cache_dtype": "fp8", "kv_connector": "NixlConnector",
		}, Value: func(at time.Time) (float64, bool) { return 1, c.during(at) }})
	}
	srv.Add(engineConfigQuery(testNS), series...)
	srv.Add(cacheConfigQuery(testNS), promtest.Series{Labels: podLabels(testPod, "engine", "0", "block_size", "16",
		"cache_dtype", "fp8", "num_gpu_blocks", "1000", "enable_prefix_caching", "True"),
		Value: func(at time.Time) (float64, bool) { return 1, cacheDuring(at) }})
	return srv
}

// controllerConfig is the configuration labels the fixture's controller
// series of batch cap seqs states, its engine's name among them.
func controllerConfig(seqs string) map[string]string {
	return map[string]string{"engine": "vllm", "accelerator": "H100", "gpus": "2", "effective_max_batched_tokens": "8192",
		"max_num_seqs": seqs, "tensor_parallel_size": "2", "pipeline_parallel_size": "1", "data_parallel_size": "1",
		"expert_parallel": "false", "kv_cache_dtype": "fp8", "kv_connector": "NixlConnector"}
}

// cacheConfig is the configuration labels the fixture's cache series states,
// less its engine index.
var cacheConfig = map[string]string{"block_size": "16", "cache_dtype": "fp8", "num_gpu_blocks": "1000",
	"enable_prefix_caching": "True"}

func detailOpts(t *testing.T, srv *promtest.Server, on bool) Options {
	opts := roleOfOpts(t, srv)
	opts.To = t0.Add((detailSteps - 1) * 15 * time.Second)
	opts.RecordEngineDetail = on
	return opts
}

// With the option, every row carries the timing histograms, the start line
// names SchemaTimings, and the window line records each configuration once
// per change, with the scrape's and the variant's own labels left out.
func TestCapture_EngineDetailRecordsTimingsAndConfigOncePerChange(t *testing.T) {
	srv := detailFleet(t, true)
	defer srv.Close()
	d, sum := capture(t, detailOpts(t, srv, true))

	assert.Equal(t, learnrec.SchemaTimings, d.start.Schema)
	require.Len(t, d.cycles, detailSteps)
	want := []domain.LatencyBucket{{UpperBound: 0.1, Rate: 2}, {UpperBound: math.Inf(1), Rate: 3}}
	for i, c := range d.cycles {
		require.Len(t, c.Input.ReplicaMetrics, 1)
		row := c.Input.ReplicaMetrics[0]
		assert.Equal(t, want, row.PrefillTimeBuckets, "cycle %d", i)
		assert.Equal(t, want, row.DecodeTimeBuckets, "cycle %d", i)
		assert.Equal(t, want, row.KVTransferTimeBuckets, "cycle %d", i)
	}

	assert.Equal(t, []learnreplay.CaptureEngineConfig{
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromController, From: stepAt(0), To: stepAt(1),
			Labels: controllerConfig("256")},
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromController, From: stepAt(2), To: stepAt(3),
			Labels: controllerConfig("512")},
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromCache, From: stepAt(0), To: stepAt(3),
			Labels: cacheConfig},
	}, d.window.EngineConfigs)
	assert.Equal(t, 3, sum.EngineConfigs)
	// The controller stated settings other than the capture's flags: the
	// window says so, and Generate's recording carries it as a caveat.
	require.Len(t, d.window.Variants, 1)
	differs := fmt.Sprintf(FlagEngineConfigDiffers, "m-dec", "max_num_seqs, tensor_parallel_size, kv_cache_dtype, kv_connector")
	assert.Contains(t, d.window.Flags, differs)
	assert.Contains(t, sum.Flags, differs)

	// The generated recording carries the schema and the histograms.
	rep, err := learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
	require.NoError(t, err)
	read, err := learnrec.Read(rep.Recording)
	require.NoError(t, err)
	var start learnrec.Start
	require.NoError(t, read.Events[0].DecodeData(&start))
	assert.Equal(t, learnrec.SchemaTimings, start.Schema)
	assert.Contains(t, string(rep.Recording), `"PrefillTimeBuckets":`)
}

func TestCapture_VLLMCacheConfigCaveats(t *testing.T) {
	for _, tc := range []struct {
		name          string
		engineArgs    []string
		prefixCaching string
		memory        string
		wantFields    string
	}{
		{
			name: "workload differs from capture defaults", prefixCaching: "False", memory: "0.8",
			wantFields: "enable_prefix_caching, gpu_memory_utilization",
		},
		{
			name:          "workload differs from explicit flags",
			engineArgs:    []string{"--no-enable-prefix-caching", "--gpu-memory-utilization=1"},
			prefixCaching: "True", memory: "0.8", wantFields: "enable_prefix_caching, gpu_memory_utilization",
		},
		{
			name:          "metric formatting differs but values match",
			engineArgs:    []string{"--no-enable-prefix-caching", "--gpu-memory-utilization=1"},
			prefixCaching: "False", memory: "1.0",
		},
		{
			name: "invalid metric labels", prefixCaching: "unknown", memory: "NaN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := engineDetailFleet(t, true, nil, func(time.Time) bool { return true })
			defer srv.Close()
			srv.Set(cacheConfigQuery(testNS), promtest.Const(podLabels(testPod,
				"enable_prefix_caching", tc.prefixCaching, "gpu_memory_utilization", tc.memory), 1))
			opts := detailOpts(t, srv, true)
			opts.EngineArgs = tc.engineArgs
			d, sum := capture(t, opts)

			require.Len(t, d.window.EngineConfigs, 1)
			require.Len(t, d.window.Variants, 1)
			params := d.window.Variants[0].Params
			assert.Equal(t, len(tc.engineArgs) > 0, params.PrefixCachingDisabled)
			assert.Equal(t, len(tc.engineArgs) > 0, params.GpuMemoryUtilizationSet)
			if params.GpuMemoryUtilizationSet {
				assert.Equal(t, 1.0, params.GpuMemoryUtilization)
			}

			rep, err := learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
			require.NoError(t, err)
			read, err := learnrec.Read(rep.Recording)
			require.NoError(t, err)
			var start learnrec.Start
			require.NoError(t, read.Events[0].DecodeData(&start))
			assert.Equal(t, d.window.Flags, start.Caveats)
			if tc.wantFields == "" {
				for _, caveat := range start.Caveats {
					assert.NotContains(t, caveat, "vllm:cache_config_info")
				}
				return
			}
			differs := fmt.Sprintf(FlagCacheConfigDiffers, "m-dec", tc.wantFields)
			assert.Contains(t, sum.Flags, differs)
			assert.Contains(t, start.Caveats, differs)
		})
	}
}

// Without the option a capture neither asks the detail's queries nor writes
// any of it: the same window captures to the same bytes whether or not the
// cluster exports the series, and names no schema.
func TestCapture_EngineDetailOffIsByteIdentical(t *testing.T) {
	with := detailFleet(t, true)
	defer with.Close()
	without := detailFleet(t, false)
	defer without.Close()
	var a, b bytes.Buffer
	_, err := Capture(context.Background(), detailOpts(t, with, false), &a)
	require.NoError(t, err)
	_, err = Capture(context.Background(), detailOpts(t, without, false), &b)
	require.NoError(t, err)
	rawA, rawB := gunzip(t, a.Bytes()), gunzip(t, b.Bytes())
	require.NotEmpty(t, rawA)
	assert.Equal(t, string(rawB), string(rawA), "an option that is off changes nothing")
	for _, name := range []string{"PrefillTimeBuckets", "DecodeTimeBuckets", "KVTransferTimeBuckets", "EngineConfigs", `"Schema"`} {
		assert.NotContains(t, string(rawA), name)
	}
	detail := []string{engineConfigQuery(testNS), cacheConfigQuery(testNS),
		promQL(t, registration.QueryPrefillTimeBuckets), promQL(t, registration.QueryDecodeTimeBuckets),
		promQL(t, registration.QueryKVTransferTimeBuckets)}
	asked := with.Queries()
	require.NotEmpty(t, asked)
	for _, q := range detail {
		assert.NotContains(t, asked, q, "option off: the detail's query was asked")
	}

	// The control: with the option, every one of them is asked.
	on := detailFleet(t, true)
	defer on.Close()
	_, err = Capture(context.Background(), detailOpts(t, on, true), &bytes.Buffer{})
	require.NoError(t, err)
	for _, q := range detail {
		assert.Contains(t, on.Queries(), q, "option on: the detail's query was not asked")
	}
}

// A newer reader refuses a capture of a schema newer than its own, by name.
func TestGenerate_RefusesANewerSchema(t *testing.T) {
	srv := detailFleet(t, false)
	defer srv.Close()
	d, _ := capture(t, detailOpts(t, srv, false))
	head, rest, ok := strings.Cut(string(d.raw), "\n")
	require.True(t, ok)
	read, err := learnrec.Read([]byte(head + "\n"))
	require.NoError(t, err)
	start := d.start
	start.Schema = learnrec.SchemaCurrent + 1
	line, err := learnrec.Marshal(learnrec.Event{Seq: 1, Now: read.Events[0].Now, Kind: learnrec.KindStart, Data: start})
	require.NoError(t, err)
	raw := string(line) + "\n" + rest
	_, err = learnreplay.Replay(context.Background(), []byte(raw), learnreplay.Options{Mode: learnreplay.Generate})
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("schema is %d", learnrec.SchemaCurrent+1))

	// The control: the capture as written plays.
	_, err = learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
	require.NoError(t, err)
}

// A one-step gap in a configuration's series does not end its entry: the
// controller's series is missing at step 1 and the cache series at step 2,
// and each still records one entry over the whole window, once.
func TestCapture_EngineConfigCarriedAcrossAOneStepGap(t *testing.T) {
	always := func(time.Time) bool { return true }
	hole := func(i int) func(time.Time) bool {
		return func(at time.Time) bool { return !at.Equal(stepAt(i)) }
	}
	srv := engineDetailFleet(t, true, []controllerSeries{{"256", hole(1), testNS}, {"1", always, "other"}}, hole(2))
	defer srv.Close()
	d, sum := capture(t, detailOpts(t, srv, true))
	assert.Equal(t, []learnreplay.CaptureEngineConfig{
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromController, From: stepAt(0), To: stepAt(3),
			Labels: controllerConfig("256")},
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromCache, From: stepAt(0), To: stepAt(3),
			Labels: cacheConfig},
	}, d.window.EngineConfigs)
	assert.Equal(t, 2, sum.EngineConfigs)
}

// observe at the step level: a gap longer than carry ends an entry where it
// was last read; a changed field starts a new entry even inside carry, so a
// change and its revert are three entries, not one; and one configuration
// of two read at once that misses a step is carried, not split.
func TestEngineConfigRuns_CarryChangeAndGap(t *testing.T) {
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * time.Minute) }
	cfg := func(variant, src, seqs string) (string, learnreplay.CaptureEngineConfig) {
		labels := map[string]string{"max_num_seqs": seqs}
		return variant + "\x00" + src + "\x00" + labelsKey(labels),
			learnreplay.CaptureEngineConfig{ModelID: testModel, Variant: variant, Source: src, Labels: labels}
	}
	step := func(r *engineConfigRuns, i int, seen ...string) {
		m := map[string]learnreplay.CaptureEngineConfig{}
		for _, s := range seen {
			f := strings.SplitN(s, "/", 3)
			require.Len(t, f, 3)
			k, c := cfg(f[0], f[1], f[2])
			m[k] = c
		}
		r.observe(at(i), m)
	}
	entry := func(variant, src, seqs string, from, to int) learnreplay.CaptureEngineConfig {
		_, c := cfg(variant, src, seqs)
		c.From, c.To = at(from), at(to)
		return c
	}
	ctl := learnreplay.EngineConfigFromController
	cache := learnreplay.EngineConfigFromCache

	t.Run("a gap longer than carry ends the entry", func(t *testing.T) {
		r := newEngineConfigRuns()
		step(r, 0, "v/"+ctl+"/256")
		step(r, 1, "v/"+ctl+"/256")
		for i := 2; i <= 7; i++ { // six minutes absent: more than carry
			step(r, i)
		}
		step(r, 8, "v/"+ctl+"/256")
		assert.Equal(t, []learnreplay.CaptureEngineConfig{entry("v", ctl, "256", 0, 1), entry("v", ctl, "256", 8, 8)},
			r.runs())
	})
	t.Run("a gap within carry is carried", func(t *testing.T) {
		r := newEngineConfigRuns()
		step(r, 0, "v/"+ctl+"/256")
		for i := 1; i <= 5; i++ { // five minutes absent: carry itself
			step(r, i)
		}
		step(r, 6, "v/"+ctl+"/256")
		assert.Equal(t, []learnreplay.CaptureEngineConfig{entry("v", ctl, "256", 0, 6)}, r.runs())
	})
	t.Run("a change and its revert are three entries", func(t *testing.T) {
		r := newEngineConfigRuns()
		step(r, 0, "v/"+ctl+"/256")
		step(r, 1, "v/"+ctl+"/512")
		step(r, 2, "v/"+ctl+"/256")
		assert.Equal(t, []learnreplay.CaptureEngineConfig{
			entry("v", ctl, "256", 0, 0), entry("v", ctl, "512", 1, 1), entry("v", ctl, "256", 2, 2),
		}, r.runs())
	})
	t.Run("one of two configurations read at once misses a step", func(t *testing.T) {
		r := newEngineConfigRuns()
		step(r, 0, "v/"+cache+"/1000", "v/"+cache+"/2000")
		step(r, 1, "v/"+cache+"/2000")
		step(r, 2, "v/"+cache+"/1000", "v/"+cache+"/2000")
		assert.Equal(t, []learnreplay.CaptureEngineConfig{
			entry("v", cache, "1000", 0, 2), entry("v", cache, "2000", 0, 2),
		}, r.runs())
	})
	t.Run("a change of one variant does not end another's carried entry", func(t *testing.T) {
		r := newEngineConfigRuns()
		step(r, 0, "a/"+ctl+"/256", "b/"+ctl+"/256")
		step(r, 1, "a/"+ctl+"/512")
		step(r, 2, "a/"+ctl+"/512", "b/"+ctl+"/256")
		assert.Equal(t, []learnreplay.CaptureEngineConfig{
			entry("a", ctl, "256", 0, 0), entry("a", ctl, "512", 1, 2), entry("b", ctl, "256", 0, 2),
		}, r.runs())
	})
}

// The engine label is the engine's name on llmsm_engine_config and kept, and
// an engine index on vllm:cache_config_info and dropped.
func TestConfigLabels_EngineKeptOnlyWhereItIsASetting(t *testing.T) {
	m := model.Metric{"engine": "vllm", "pod": "p", "max_num_seqs": "256"}
	assert.Equal(t, map[string]string{"engine": "vllm", "max_num_seqs": "256"},
		configLabels(m, learnreplay.EngineConfigFromController))
	assert.Equal(t, map[string]string{"max_num_seqs": "256"}, configLabels(m, learnreplay.EngineConfigFromCache))
}

// A variant whose controller entries state what its parameters from flags do
// gets no caveat; one that states another value of a compared field gets one
// naming each such field once, in engineConfigCompared order. A field not
// compared, and a cache entry, are not read.
func TestEngineConfigFlags_NameEachDifferingField(t *testing.T) {
	params := capacity.EngineParams{Engine: "vllm", EffectiveMaxBatchedTokens: 8192, MaxNumSeqs: 256,
		TensorParallelSize: 2, KvCacheDtype: "fp8", KVConnector: "NixlConnector"}
	v := learnreplay.CaptureVariant{ModelID: testModel, Name: "m-dec", Params: params}
	labels := func(edit map[string]string) map[string]string {
		out := controllerConfig("256")
		maps.Copy(out, edit)
		return out
	}
	entry := func(src string, l map[string]string) learnreplay.CaptureEngineConfig {
		return learnreplay.CaptureEngineConfig{ModelID: testModel, Variant: "m-dec", Source: src, Labels: l}
	}
	ctl := learnreplay.EngineConfigFromController

	assert.Empty(t, engineConfigFlags([]learnreplay.CaptureEngineConfig{entry(ctl, labels(nil))},
		[]learnreplay.CaptureVariant{v}), "the same settings: no caveat")
	assert.Empty(t, engineConfigFlags([]learnreplay.CaptureEngineConfig{
		entry(ctl, labels(map[string]string{"image": "other", "gpus": "8"})),
		entry(learnreplay.EngineConfigFromCache, map[string]string{"max_num_seqs": "1"}),
	}, []learnreplay.CaptureVariant{v}), "a field not compared, and a cache entry: no caveat")
	assert.Equal(t, []string{fmt.Sprintf(FlagEngineConfigDiffers, "m-dec", "max_num_seqs, data_parallel_size")},
		engineConfigFlags([]learnreplay.CaptureEngineConfig{
			entry(ctl, labels(map[string]string{"data_parallel_size": "4"})),
			entry(ctl, labels(map[string]string{"max_num_seqs": "512"})),
			entry(ctl, labels(map[string]string{"max_num_seqs": "96"})),
		}, []learnreplay.CaptureVariant{v}))
}

// A capture whose flags state no speculative configuration and a default block
// size, of an engine whose controller published speculative_config and
// block_size, and whose cache series states block_size 128: each statement is
// compared and named. Before speculative_config and block_size were compared,
// a speculative engine filed as K = 0 raised no caveat.
func TestEngineConfigFlags_SpeculationAndBlockSize(t *testing.T) {
	v := learnreplay.CaptureVariant{ModelID: testModel, Name: "m-dec",
		Params: capacity.EngineParams{Engine: "vllm", BlockSize: 16, MaxNumSeqs: 256}}
	entry := func(src string, l map[string]string) learnreplay.CaptureEngineConfig {
		return learnreplay.CaptureEngineConfig{ModelID: testModel, Variant: "m-dec", Source: src, Labels: l}
	}
	got := engineConfigFlags([]learnreplay.CaptureEngineConfig{
		entry(learnreplay.EngineConfigFromController, map[string]string{"max_num_seqs": "256",
			"speculative_config": `{"method":"mtp","num_speculative_tokens":3}`, "block_size": "128"}),
		entry(learnreplay.EngineConfigFromCache, map[string]string{"block_size": "128", "num_gpu_blocks": "1000"}),
	}, []learnreplay.CaptureVariant{v})
	assert.Equal(t, []string{
		fmt.Sprintf(FlagEngineConfigDiffers, "m-dec", "speculative_config, block_size"),
		fmt.Sprintf(FlagCacheConfigDiffers, "m-dec", "block_size"),
	}, got)

	// The same statements as the flags: no caveat.
	v.Params.SpeculativeConfig, v.Params.BlockSize = `{"method":"mtp","num_speculative_tokens":3}`, 128
	assert.Empty(t, engineConfigFlags([]learnreplay.CaptureEngineConfig{
		entry(learnreplay.EngineConfigFromController, map[string]string{
			"speculative_config": `{"method":"mtp","num_speculative_tokens":3}`, "block_size": "128"}),
		entry(learnreplay.EngineConfigFromCache, map[string]string{"block_size": "128"}),
	}, []learnreplay.CaptureVariant{v}))
}
