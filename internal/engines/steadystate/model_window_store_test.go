package steadystate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// windowSpy is the slo analyzer with its v2 windows' switch, export and
// restore replaced: it keeps windows when keeps is set, exports out as the
// analyzer does (only the windows due carry their Evidence, and those in
// errs do not encode), counts the windows it encodes, and records what it
// is handed.
type windowSpy struct {
	*slo.Analyzer
	keeps   bool
	out     map[string]slo.ModelWindowSnapshot
	errs    map[string]error
	in      map[string]slo.ModelWindowSnapshot
	encoded int
}

func (s *windowSpy) KeepsModelWindows() bool { return s.keeps }

func (s *windowSpy) ExportModelWindows(due func(string, slo.ModelWindowSnapshot) bool) (map[string]slo.ModelWindowSnapshot, map[string]error) {
	if len(s.out) == 0 {
		return nil, nil
	}
	out := map[string]slo.ModelWindowSnapshot{}
	var errs map[string]error
	for key, w := range s.out {
		bare := w
		bare.Evidence = ""
		out[key] = bare
		if due != nil && !due(key, bare) {
			continue
		}
		if err := s.errs[key]; err != nil {
			if errs == nil {
				errs = map[string]error{}
			}
			errs[key] = err
			continue
		}
		s.encoded++
		out[key] = w
	}
	return out, errs
}

func (s *windowSpy) RestoreModelWindows(w map[string]slo.ModelWindowSnapshot) slo.ModelWindowsRestore {
	s.in = w
	return slo.ModelWindowsRestore{Restored: len(w)}
}

func v2Windows(t0 time.Time) map[string]slo.ModelWindowSnapshot {
	return map[string]slo.ModelWindowSnapshot{
		"ns|a":       {Prefill: "p", Decode: "d", Seen: t0, Through: t0.Add(-5 * time.Minute), Steps: 3, Evidence: strings.Repeat("A", 4000)},
		"ns|org/b-1": {Prefill: "p", Decode: "d", Seen: t0.Add(-time.Hour), Steps: 1, Evidence: strings.Repeat("B", 4000)},
	}
}

// windowEngine is an engine with the snapshot on and spy as its slo
// analyzer.
func windowEngine(t *testing.T, c client.Client, spy *windowSpy) *Engine {
	t.Helper()
	e := snapshotEngine(t, c, &stateSpy{})
	e.sloAnalyzer = spy
	return e
}

func windowConfigMaps(t *testing.T, c client.Client) map[string]corev1.ConfigMap {
	t.Helper()
	var list corev1.ConfigMapList
	require.NoError(t, c.List(context.Background(), &list, client.InNamespace(config.SystemNamespace())))
	out := map[string]corev1.ConfigMap{}
	for _, cm := range list.Items {
		if cm.Name != learnedStateConfigMap && cm.Name != "kube-root-ca.crt" {
			out[cm.Name] = cm
		}
	}
	return out
}

// windowOf is the slot of cms holding the model key's window, by its
// annotations, and that slot's document.
func windowOf(t *testing.T, cms map[string]corev1.ConfigMap, key string) (string, modelWindowDoc) {
	t.Helper()
	for name, cm := range cms {
		if h, doc, _ := modelWindowHolder(&cm); h == key {
			return name, doc
		}
	}
	return "", modelWindowDoc{}
}

// callCounter counts every call a client makes, by verb.
type callCounter map[string]int

func (n callCounter) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			n["get"]++
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			n["list"]++
			if _, ok := list.(*metav1.PartialObjectMetadataList); ok {
				n["list-metadata"]++
			}
			return c.List(ctx, list, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			n["create"]++
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			n["update"]++
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			n["delete"]++
			return c.Delete(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			n["patch"]++
			return c.Patch(ctx, obj, patch, opts...)
		},
	}
}

// logLines captures every log line's message and fields.
func logLines(lines *[]map[string]any) context.Context {
	return logr.NewContext(context.Background(), funcr.NewJSON(func(obj string) {
		var line map[string]any
		if json.Unmarshal([]byte(obj), &line) == nil {
			*lines = append(*lines, line)
		}
	}, funcr.Options{}))
}

func TestModelWindowStore_SlotNamesAreFixedObjectNames(t *testing.T) {
	names := modelWindowSlotNames()
	require.Len(t, names, slo.ModelMaxWindows, "a slot for each window the analyzer keeps")
	for i, name := range names {
		assert.Regexp(t, `^scaling-manager-model-window-v1-[0-9]+$`, name)
		got, ok := modelWindowSlotOf(name)
		assert.True(t, ok, name)
		assert.Equal(t, i, got)
	}
	for _, name := range []string{"scaling-manager-model-window-v1-16", "scaling-manager-model-window-v1-01",
		"scaling-manager-model-window-v1--1", "scaling-manager-model-window-v2-0", "scaling-manager-v2-window-0123456789abcdef0123"} {
		_, ok := modelWindowSlotOf(name)
		assert.False(t, ok, "not a slot: %s", name)
	}
}

// The Role grants update and delete on the slots by name, and create alone
// on any name: the names it lists are the store's, exactly.
func TestModelWindowStore_RoleNamesTheSlots(t *testing.T) {
	role := rbacFrom[rbacv1.Role](t, "model-window-role.yaml")
	require.Len(t, role.Rules, 2)
	assert.Equal(t, modelWindowSlotNames(), role.Rules[0].ResourceNames)
	assert.ElementsMatch(t, []string{"update", "delete"}, role.Rules[0].Verbs)
	assert.Equal(t, []string{"configmaps"}, role.Rules[0].Resources)
	assert.Empty(t, role.Rules[1].ResourceNames, "create cannot be limited by name")
	assert.Equal(t, []string{"create"}, role.Rules[1].Verbs)
	assert.Equal(t, []string{"configmaps"}, role.Rules[1].Resources)
}

// Every update and delete the store makes, over writes, a refresh, a slot
// taken over and a sweep, names a slot: the calls the Role allows, and no
// other ConfigMap.
func TestModelWindowStore_UpdatesAndDeletesNameOnlySlots(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	var named []string
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			named = append(named, "update "+obj.GetName())
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			named = append(named, "delete "+obj.GetName())
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	delete(spy.out, "ns|org/b-1")
	e.writeModelWindows(context.Background(), t0.Add(learnedStateRefresh))
	e.writeModelWindows(context.Background(), t0.Add(2*learnedStateRefresh))
	require.NotEmpty(t, named, "precondition: the store updated and deleted")
	sawDelete := false
	for _, call := range named {
		verb, name, _ := strings.Cut(call, " ")
		_, ok := modelWindowSlotOf(name)
		assert.True(t, ok, "%s names a slot", call)
		sawDelete = sawDelete || verb == "delete"
	}
	assert.True(t, sawDelete, "precondition: a delete was made: %v", named)
}

// The document reads back as written; and its model is held to the
// annotations of the slot it is stored in.
func TestModelWindowStore_EncodeDecodeRoundTrip(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	w := v2Windows(t0)["ns|a"]
	raw, err := encodeModelWindow("ns|a", w, t0, modelWindowMaxBytes)
	require.NoError(t, err)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: modelWindowSlotName(0), Labels: modelWindowLabels(),
		Annotations: map[string]string{modelWindowNamespaceAnnotation: "ns", modelWindowModelAnnotation: "a"}},
		Data: map[string]string{modelWindowKey(): raw}}
	h, doc, why := modelWindowHolder(cm)
	require.Empty(t, why)
	assert.Equal(t, "ns|a", h)
	assert.Equal(t, "ns|a", doc.Model)
	assert.Equal(t, modelWindowVersion, doc.Version)
	assert.Equal(t, t0, doc.WrittenAt)
	assert.Equal(t, w, doc.Window)

	cm.Annotations[modelWindowModelAnnotation] = "renamed-model"
	h, _, why = modelWindowHolder(cm)
	assert.Equal(t, slotOrphan, h)
	assert.Equal(t, "the document names another model than the ConfigMap", why)
}

// A restart and a leader hand-off: one controller writes each model's window
// in its own slot, and the next controller's slo analyzer is handed them
// all.
func TestModelWindowStore_SurvivesARestart(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	old := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)})
	old.restoreModelWindows(context.Background(), t0)
	old.writeModelWindows(context.Background(), t0)
	cms := windowConfigMaps(t, c)
	require.Len(t, cms, 2, "one ConfigMap per model")
	assert.Contains(t, cms, modelWindowSlotName(0))
	assert.Contains(t, cms, modelWindowSlotName(1))
	name, _ := windowOf(t, cms, "ns|org/b-1")
	cm := cms[name]
	assert.Equal(t, "ns", cm.Annotations[modelWindowNamespaceAnnotation])
	assert.Equal(t, "org/b-1", cm.Annotations[modelWindowModelAnnotation])
	assert.Equal(t, modelWindowLabels(), cm.Labels)

	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true}
	next := windowEngine(t, c, spy)
	next.restoreModelWindows(context.Background(), t0.Add(time.Minute))
	assert.Equal(t, v2Windows(t0), spy.in, "the next controller's slo analyzer is handed them")

	_, lsCM := storedDocOrNil(t, c)
	assert.Nil(t, lsCM, "the learned-state ConfigMap is not touched")
}

func storedDocOrNil(t *testing.T, c client.Client) (string, *corev1.ConfigMap) {
	t.Helper()
	var cm corev1.ConfigMap
	err := c.Get(context.Background(), client.ObjectKey{Namespace: config.SystemNamespace(), Name: learnedStateConfigMap}, &cm)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	require.NoError(t, err)
	return cm.Data[learnedStateKey()], &cm
}

// With the switch off -- the constructor's setting -- or the snapshot off,
// the store makes no API call at all, over many cycles.
func TestModelWindowStore_OffMakesNoAPICall(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ keeps, snapshot bool }{
		"switch off":   {keeps: false, snapshot: true},
		"snapshot off": {keeps: true, snapshot: false},
	} {
		t.Run(name, func(t *testing.T) {
			calls := callCounter{}
			c := fake.NewClientBuilder().WithInterceptorFuncs(calls.funcs()).Build()
			e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: tc.keeps, out: v2Windows(t0)})
			config.SetLearnedStateSnapshotForTest(e.Config, tc.snapshot)
			for i := range 30 {
				now := t0.Add(time.Duration(i) * time.Minute)
				e.restoreModelWindows(context.Background(), now)
				e.writeModelWindows(context.Background(), now)
			}
			assert.Empty(t, calls, "no API call")
		})
	}
	// The real analyzer, from its constructor, keeps no window.
	assert.False(t, slo.New(nil, nil).KeepsModelWindows(), "off from the constructor")
	calls := callCounter{}
	c := fake.NewClientBuilder().WithInterceptorFuncs(calls.funcs()).Build()
	e := snapshotEngine(t, c, &stateSpy{})
	e.sloAnalyzer = slo.New(nil, nil)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	assert.Empty(t, calls, "no API call from the constructor's analyzer")
}

// stored puts a window document in slot as raw, labelled as a slot, with
// the annotations of the model its document names (or of model, where set).
func stored(t *testing.T, c client.Client, slot int, doc modelWindowDoc, extra map[string]string) {
	t.Helper()
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	ns, model, _ := strings.Cut(doc.Model, "|")
	data := map[string]string{modelWindowKey(): string(raw)}
	for k, v := range extra {
		data[k] = v
	}
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: modelWindowSlotName(slot), Namespace: config.SystemNamespace(), Labels: modelWindowLabels(),
			Annotations: map[string]string{modelWindowNamespaceAnnotation: ns, modelWindowModelAnnotation: model}},
		Data: data,
	}))
}

// A stored window of another version, of another model than its slot's
// annotations say, or written in another namespace is not restored: the
// model starts with an empty window and the reason is logged. The sweep then
// deletes the one this controller wrote, and the slot whose v1 document is
// of another version for a model no longer kept (it does not read); the
// document of another namespace, and a ConfigMap labelled as a window but
// not a slot, are left as they are.
func TestModelWindowStore_RestoreRejectsAMismatch(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	w := v2Windows(t0)["ns|a"]
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	stored(t, c, 0, modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|good", Window: w}, nil)
	stored(t, c, 1, modelWindowDoc{Version: modelWindowVersion + 1, Writer: writer, Model: "ns|v2", Window: w}, nil)
	stored(t, c, 2, modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|moved", Window: w}, nil)
	stored(t, c, 3, modelWindowDoc{Version: modelWindowVersion,
		Writer: learnedStateWriter{Namespace: "elsewhere", Identity: "old"}, Model: "ns|far", Window: w}, nil)
	var moved corev1.ConfigMap
	require.NoError(t, c.Get(context.Background(), client.ObjectKey{Namespace: config.SystemNamespace(), Name: modelWindowSlotName(2)}, &moved))
	moved.Annotations[modelWindowModelAnnotation] = "renamed-model"
	require.NoError(t, c.Update(context.Background(), &moved))
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "scaling-manager-v2-window-0123456789abcdef0123", Namespace: config.SystemNamespace(),
			Labels: modelWindowLabels()}, Data: map[string]string{modelWindowKey(): "{}"}}))

	var lines []map[string]any
	ctx := logLines(&lines)
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(ctx, t0)
	assert.Equal(t, map[string]slo.ModelWindowSnapshot{"ns|good": w}, spy.in, "only the matching window is handed over")
	reasons := map[string]string{}
	for _, l := range lines {
		if r, ok := l["reason"].(string); ok {
			reasons[l["configMap"].(string)] = r
		}
	}
	assert.Equal(t, map[string]string{
		modelWindowSlotName(1): "version 2, this controller reads 1",
		modelWindowSlotName(2): "the document names another model than the ConfigMap",
		modelWindowSlotName(3): "written by a controller in another namespace",
	}, reasons)

	spy.out = map[string]slo.ModelWindowSnapshot{"ns|good": w}
	e.writeModelWindows(ctx, t0)
	cms := windowConfigMaps(t, c)
	assert.ElementsMatch(t, []string{modelWindowSlotName(0), modelWindowSlotName(3),
		"scaling-manager-v2-window-0123456789abcdef0123"}, keysOf(cms),
		"only this controller's orphan and the unreadable slot are deleted")
}

func keysOf(cms map[string]corev1.ConfigMap) []string {
	out := make([]string, 0, len(cms))
	for name := range cms {
		out = append(out, name)
	}
	return out
}

// realEvidence is the evidence of a window of one cycle at at, as the
// analyzer encodes it.
func realEvidence(t *testing.T, at time.Time) string {
	t.Helper()
	ev, err := whatif.EncodeFitWindow(nil, []whatif.FitCycle{{At: at}})
	require.NoError(t, err)
	return ev
}

// A stored window ages on its last use (Seen), not on when it was written,
// in the slo analyzer itself: the learned state's rule. One last used longer
// ago than the window is left out, whether written long ago or just now; one
// used recently is restored, even when its document was written long ago.
func TestModelWindowStore_RestoreAgesOnLastUse(t *testing.T) {
	t0 := time.Now().UTC()
	old, recent := t0.Add(-slo.ModelWindow-time.Minute), t0.Add(-time.Minute)
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	for name, tc := range map[string]struct {
		written, seen time.Time
		restored      bool
	}{
		"old use, old write":   {written: old, seen: old},
		"old use, fresh write": {written: recent, seen: old},
		"fresh use, old write": {written: old, seen: recent, restored: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := fake.NewClientBuilder().Build()
			stored(t, c, 0, modelWindowDoc{Version: modelWindowVersion, WrittenAt: tc.written, Writer: writer, Model: "ns|m",
				Window: slo.ModelWindowSnapshot{Prefill: "p", Decode: "d", Seen: tc.seen, Evidence: realEvidence(t, recent)}}, nil)
			a := slo.New(nil, nil)
			require.NoError(t, a.SetSwitchesForReplay(map[string]bool{slo.SwitchV2WindowEvidence: true}))
			var lines []map[string]any
			e := snapshotEngine(t, c, &stateSpy{})
			e.sloAnalyzer = a
			e.restoreModelWindows(logLines(&lines), t0)
			got, errs := a.ExportModelWindows(nil)
			require.Empty(t, errs)
			if tc.restored {
				assert.Contains(t, got, "ns|m", "restored")
				return
			}
			assert.Empty(t, got, "nothing restored")
			found := false
			for _, l := range lines {
				if l["reason"] == slo.ModelWindowAged && l["model"] == "ns|m" {
					found = true
				}
			}
			assert.True(t, found, "the age is logged as the reason: %v", lines)
		})
	}
}

// A window whose document is over its bound is not written, nor cut to fit:
// it stays in memory, the reason is logged, and the other models' windows
// are written.
func TestModelWindowStore_AWindowOverItsBoundIsNotWritten(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	windows := v2Windows(t0)
	windows["ns|big"] = slo.ModelWindowSnapshot{Prefill: "p", Decode: "d", Seen: t0, Steps: 150,
		Evidence: strings.Repeat("Z", modelWindowMaxBytes)}
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: windows})
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	cms := windowConfigMaps(t, c)
	assert.Len(t, cms, 2)
	name, _ := windowOf(t, cms, "ns|big")
	assert.Empty(t, name, "not written, not truncated")
	assert.Len(t, windows["ns|big"].Evidence, modelWindowMaxBytes, "kept in memory as it was")
	logged := false
	for _, l := range lines {
		if l["model"] == "ns|big" && strings.Contains(l["error"].(string), "over its bound") {
			logged = true
		}
	}
	assert.True(t, logged, "the reason is logged")
	_, err := encodeModelWindow("ns|big", windows["ns|big"], t0, modelWindowMaxBytes)
	assert.ErrorContains(t, err, "kept in memory only")
}

// The bound of a document is what other versions' documents leave of
// modelWindowMaxData, where that is below modelWindowMaxBytes; a document of
// exactly the bound is written, one byte over is not.
func TestModelWindowStore_BudgetCountsOtherVersions(t *testing.T) {
	assert.Equal(t, modelWindowMaxBytes, modelWindowBudget(nil))
	assert.Equal(t, modelWindowMaxBytes, modelWindowBudget(map[string]string{modelWindowKey(): strings.Repeat("x", 500<<10)}),
		"this version's own document does not count")
	others := map[string]string{"v9": strings.Repeat("y", 200<<10)}
	want := modelWindowMaxData - len("v9") - 200<<10 - len(modelWindowKey())
	require.Less(t, want, modelWindowMaxBytes, "precondition: the other version pushes the bound below modelWindowMaxBytes")
	assert.Equal(t, want, modelWindowBudget(others))
	assert.Zero(t, modelWindowBudget(map[string]string{"v9": strings.Repeat("y", modelWindowMaxData)}), "never below zero")

	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	w := slo.ModelWindowSnapshot{Prefill: "p", Decode: "d", Seen: t0}
	empty, err := encodeModelWindow("ns|a", w, t0, modelWindowMaxBytes)
	require.NoError(t, err)
	w.Evidence = strings.Repeat("A", want-len(empty))
	at, err := encodeModelWindow("ns|a", w, t0, modelWindowBudget(others))
	require.NoError(t, err, "a document of exactly the bound fits")
	require.Len(t, at, want)
	w.Evidence += "A"
	_, err = encodeModelWindow("ns|a", w, t0, modelWindowBudget(others))
	assert.ErrorContains(t, err, fmt.Sprintf("over its bound of %d", want))

	// Through the store: a slot holding another version's document of 200
	// KiB is not written with a window that fits modelWindowMaxBytes but not
	// what is left, and the other version's document is kept.
	c := fake.NewClientBuilder().Build()
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: modelWindowSlotName(0), Namespace: config.SystemNamespace(), Labels: modelWindowLabels()},
		Data:       others}))
	var lines []map[string]any
	ctx := logLines(&lines)
	big := w
	big.Evidence = strings.Repeat("A", want+1000-len(empty))
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: map[string]slo.ModelWindowSnapshot{"ns|a": big}})
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	cm := windowConfigMaps(t, c)[modelWindowSlotName(0)]
	assert.NotContains(t, cm.Data, modelWindowKey(), "not written over the bound left")
	assert.Equal(t, others["v9"], cm.Data["v9"], "the other version's document is kept")
	logged := false
	for _, l := range lines {
		if s, _ := l["error"].(string); strings.Contains(s, fmt.Sprintf("over its bound of %d", want)) {
			logged = true
		}
	}
	assert.True(t, logged, "the bound left is the one logged: %v", lines)
}

// Writes are paced: at most one pass per learnedStateInterval, and a window
// is written again only when a step was cut, or at the refresh. Only the
// windows due are encoded, and a pass lists nothing: the slots' metadata is
// listed once a refresh, and the data once, at the restore.
func TestModelWindowStore_WritesAreRateLimited(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	calls := callCounter{}
	c := fake.NewClientBuilder().WithInterceptorFuncs(calls.funcs()).Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e := windowEngine(t, c, spy)
	writes := func() int { return calls["create"] + calls["update"] }
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	require.Equal(t, 2, writes())
	require.Equal(t, 2, spy.encoded)

	a := spy.out["ns|a"]
	a.Steps, a.Through = 4, t0
	spy.out["ns|a"] = a
	e.writeModelWindows(context.Background(), t0.Add(30*time.Second))
	assert.Equal(t, 2, writes(), "within the interval, nothing")
	e.writeModelWindows(context.Background(), t0.Add(time.Minute))
	assert.Equal(t, 3, writes(), "past it, only the window whose steps changed")
	assert.Equal(t, 3, spy.encoded, "and only it is encoded")
	for i := 2; i < 15; i++ {
		e.writeModelWindows(context.Background(), t0.Add(time.Duration(i)*time.Minute))
	}
	assert.Equal(t, 3, writes(), "nothing changed, nothing written")
	assert.Equal(t, 3, spy.encoded, "nor encoded")
	e.writeModelWindows(context.Background(), t0.Add(learnedStateRefresh+time.Minute))
	assert.Equal(t, 5, writes(), "the refresh writes both")
	assert.Equal(t, 1+2, calls["list"], "the restore's list, and a metadata list at the first pass and at the refresh")
	assert.Equal(t, 2, calls["list-metadata"], "the sweeps list metadata alone")
}

// A window restored is not written again by the first pass after the
// restore: it is marked written as of its document's WrittenAt, and written
// again when a step is cut or the refresh comes.
func TestModelWindowStore_ARestoredWindowIsNotRewritten(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	calls := callCounter{}
	c := fake.NewClientBuilder().WithInterceptorFuncs(calls.funcs()).Build()
	old := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)})
	old.restoreModelWindows(context.Background(), t0)
	old.writeModelWindows(context.Background(), t0)
	require.Equal(t, 2, calls["create"])

	clear(calls)
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true}
	next := windowEngine(t, c, spy)
	next.restoreModelWindows(context.Background(), t0.Add(2*time.Minute))
	spy.out = spy.in
	next.writeModelWindows(context.Background(), t0.Add(2*time.Minute))
	assert.Zero(t, calls["create"]+calls["update"]+calls["delete"], "the restored windows are not written again")
	assert.Zero(t, spy.encoded, "nor encoded")
	next.writeModelWindows(context.Background(), t0.Add(learnedStateRefresh))
	assert.Equal(t, 2, calls["update"], "the refresh, counted from the stored WrittenAt, writes them")
}

// A write that fails is retried no sooner than a backoff that doubles from
// a minute to learnedStateRefresh, and a Forbidden ends the pass: the Role
// is missing, so every model's write would be forbidden. The failure is
// logged once, with when the next try is.
func TestModelWindowStore_AFailedWriteBacksOff(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	creates := 0
	var at []time.Duration
	now := t0
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			creates++
			at = append(at, now.Sub(t0))
			return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, obj.GetName(), errors.New("no Role"))
		},
	}).Build()
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)})
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	assert.Equal(t, 1, creates, "the Forbidden ends the pass: the second model is not tried")
	for i := 1; i <= 60; i++ {
		now = t0.Add(time.Duration(i) * time.Minute)
		e.writeModelWindows(ctx, now)
	}
	// Each model: tried at its first pass, then 1, 2, 4, 8 and 15 minutes
	// after each failure; with one model tried a pass, about 2 x 7 tries in
	// an hour, against 2 x 61 with none.
	assert.LessOrEqual(t, creates, 16, "tries backed off: %v", at)
	assert.GreaterOrEqual(t, creates, 8, "but retried: %v", at)
	errs := 0
	for _, l := range lines {
		if l["msg"] == "Model windows: the window was not written" {
			errs++
			assert.NotEmpty(t, l["retryIn"], "the next try is logged")
		}
	}
	assert.Equal(t, 2, errs, "logged once per model")
}

// An update that loses to another writer is retried on a fresh read, and
// lands.
func TestModelWindowStore_AConflictIsRetried(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	updates, conflicts := 0, 1
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			updates++
			if conflicts > 0 {
				conflicts--
				return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.GetName(), errors.New("moved"))
			}
			return c.Update(ctx, obj, opts...)
		},
	}).Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: map[string]slo.ModelWindowSnapshot{"ns|a": v2Windows(t0)["ns|a"]}}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	a := spy.out["ns|a"]
	a.Steps = 9
	spy.out["ns|a"] = a
	e.writeModelWindows(context.Background(), t0.Add(time.Minute))
	assert.Equal(t, 2, updates, "one conflict, one retry")
	_, doc := windowOf(t, windowConfigMaps(t, c), "ns|a")
	assert.Equal(t, 9, doc.Window.Steps, "the retry landed")
}

// A model whose window the analyzer no longer keeps -- the model deleted,
// forgotten or evicted -- loses its ConfigMap at the next sweep, which runs
// once a refresh.
func TestModelWindowStore_ADroppedModelIsCleanedUp(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	require.Len(t, windowConfigMaps(t, c), 2)
	delete(spy.out, "ns|org/b-1")
	e.writeModelWindows(context.Background(), t0.Add(time.Minute))
	assert.Len(t, windowConfigMaps(t, c), 2, "not before the sweep")
	e.writeModelWindows(context.Background(), t0.Add(learnedStateRefresh))
	cms := windowConfigMaps(t, c)
	assert.Len(t, cms, 1)
	name, _ := windowOf(t, cms, "ns|a")
	assert.NotEmpty(t, name)
}

// With every slot held, a new model takes the slot of a model no longer
// kept, at once; with every slot held by a kept window, it waits, and says
// so.
func TestModelWindowStore_ANewModelTakesAFreedSlot(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	out := map[string]slo.ModelWindowSnapshot{}
	for i := range modelWindowSlots {
		out[fmt.Sprintf("ns|m%02d", i)] = v2Windows(t0)["ns|a"]
	}
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: out}
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	require.Len(t, windowConfigMaps(t, c), modelWindowSlots)
	slot, _ := windowOf(t, windowConfigMaps(t, c), "ns|m03")

	delete(out, "ns|m03")
	out["ns|new"] = v2Windows(t0)["ns|a"]
	e.writeModelWindows(ctx, t0.Add(time.Minute))
	cms := windowConfigMaps(t, c)
	assert.Len(t, cms, modelWindowSlots)
	got, _ := windowOf(t, cms, "ns|new")
	assert.Equal(t, slot, got, "the new model took the dropped model's slot")

	out["ns|one-too-many"] = v2Windows(t0)["ns|a"]
	e.writeModelWindows(ctx, t0.Add(2*time.Minute))
	got, _ = windowOf(t, windowConfigMaps(t, c), "ns|one-too-many")
	assert.Empty(t, got)
	logged := false
	for _, l := range lines {
		if s, _ := l["error"].(string); l["model"] == "ns|one-too-many" && strings.Contains(s, "no free slot") {
			logged = true
		}
	}
	assert.True(t, logged, "the full slots are logged")
}

// The sweep never deletes, nor a write overwrites, what is not this
// store's: a slot holding a document written in another namespace, one not
// labelled as a window, and a ConfigMap labelled as one under another name.
func TestModelWindowStore_LeavesWhatIsNotItsOwn(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	stored(t, c, 0, modelWindowDoc{Version: modelWindowVersion, Writer: learnedStateWriter{Namespace: "elsewhere", Identity: "x"},
		Model: "ns|far", Window: v2Windows(t0)["ns|a"]}, nil)
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: modelWindowSlotName(1), Namespace: config.SystemNamespace()},
		Data:       map[string]string{"user": "data"}}))
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "scaling-manager-v2-window-0123456789abcdef0123", Namespace: config.SystemNamespace(),
			Labels: modelWindowLabels()}}))

	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(context.Background(), t0)
	// A slot written in another namespace after the restore: the store
	// holds it as free until the sweep reads it afresh.
	stored(t, c, 5, modelWindowDoc{Version: modelWindowVersion, Writer: learnedStateWriter{Namespace: "elsewhere", Identity: "y"},
		Model: "ns|late", Window: v2Windows(t0)["ns|a"]}, nil)
	before := windowConfigMaps(t, c)
	e.writeModelWindows(context.Background(), t0)
	spy.out = nil
	e.writeModelWindows(context.Background(), t0.Add(learnedStateRefresh))
	e.writeModelWindows(context.Background(), t0.Add(2*learnedStateRefresh))
	after := windowConfigMaps(t, c)
	for name, cm := range before {
		assert.Equal(t, cm.ResourceVersion, after[name].ResourceVersion, "%s is left as it is", name)
	}
	assert.Len(t, after, len(before), "and this store's own, no longer kept, are deleted")
}

// A list that fails restores nothing and writes nothing, until a restore's
// list works: an empty memory never replaces, nor deletes, a store it could
// not read. The list is retried on a backoff that doubles.
func TestModelWindowStore_AFailedListWritesNothing(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	fail := true
	calls := callCounter{}
	inner := calls.funcs()
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			calls["list"]++
			if fail {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no"))
			}
			return c.List(ctx, list, opts...)
		},
		Get: inner.Get, Create: inner.Create, Update: inner.Update, Delete: inner.Delete,
	}).Build()
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	stored(t, c, 0, modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|kept", Window: v2Windows(t0)["ns|a"]}, nil)
	clear(calls)
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)})
	for _, m := range []time.Duration{0, 30 * time.Second, time.Minute, 2 * time.Minute} {
		e.restoreModelWindows(context.Background(), t0.Add(m))
		e.writeModelWindows(context.Background(), t0.Add(m))
	}
	assert.Equal(t, 2, calls["list"], "tried at 0, then a minute after; then not before 3 minutes")
	assert.Len(t, calls, 1, "nothing but the lists: %v", calls)
	fail = false
	assert.Contains(t, windowConfigMaps(t, c), modelWindowSlotName(0))
	e.restoreModelWindows(context.Background(), t0.Add(3*time.Minute))
	e.writeModelWindows(context.Background(), t0.Add(3*time.Minute))
	assert.Equal(t, 2, calls["create"])
}

// Another version's document in a slot is kept beside this one's, as the
// learned-state store keeps it.
func TestModelWindowStore_KeepsAnotherVersionsDocument(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	name := modelWindowSlotName(0)
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: config.SystemNamespace(), Labels: modelWindowLabels()},
		Data:       map[string]string{"v9": "future"},
	}))
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true,
		out: map[string]slo.ModelWindowSnapshot{"ns|a": v2Windows(t0)["ns|a"]}})
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	cm := windowConfigMaps(t, c)[name]
	assert.Equal(t, "future", cm.Data["v9"])
	assert.Contains(t, cm.Data, modelWindowKey())
}

// The sweep never deletes a ConfigMap that holds another version's
// document: a model no longer kept loses this version's document alone, and
// its annotations, and the other version's is kept.
func TestModelWindowStore_SweepKeepsAnotherVersionsDocument(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	stored(t, c, 0, modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|gone", Window: v2Windows(t0)["ns|a"]},
		map[string]string{"v2": "a newer controller's"})
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true})
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	cm, ok := windowConfigMaps(t, c)[modelWindowSlotName(0)]
	require.True(t, ok, "the ConfigMap is not deleted")
	assert.Equal(t, map[string]string{"v2": "a newer controller's"}, cm.Data, "only this version's document is removed")
	assert.NotContains(t, cm.Annotations, modelWindowModelAnnotation)
}

// A window that does not encode is not written, and its stored copy is
// kept: the sweep does not take it for a model no longer kept.
func TestModelWindowStore_AWindowThatDoesNotEncodeKeepsItsCopy(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	slot, _ := windowOf(t, windowConfigMaps(t, c), "ns|a")
	require.NotEmpty(t, slot)

	a := spy.out["ns|a"]
	a.Steps++
	spy.out["ns|a"] = a
	spy.errs = map[string]error{"ns|a": errors.New("does not encode")}
	var lines []map[string]any
	ctx := logLines(&lines)
	e.writeModelWindows(ctx, t0.Add(learnedStateRefresh))
	got, doc := windowOf(t, windowConfigMaps(t, c), "ns|a")
	assert.Equal(t, slot, got, "the stored copy is kept")
	assert.Equal(t, v2Windows(t0)["ns|a"].Steps, doc.Window.Steps, "as it was")
	logged := false
	for _, l := range lines {
		if l["model"] == "ns|a" && l["error"] == "does not encode" {
			logged = true
		}
	}
	assert.True(t, logged, "the failure is logged")
}

// storedRaw puts raw as the v1 document of slot, labelled as a slot and
// annotated with the model key ann.
func storedRaw(t *testing.T, c client.Client, slot int, ann, raw string) {
	t.Helper()
	ns, model, _ := strings.Cut(ann, "|")
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: modelWindowSlotName(slot), Namespace: config.SystemNamespace(), Labels: modelWindowLabels(),
			Annotations: map[string]string{modelWindowNamespaceAnnotation: ns, modelWindowModelAnnotation: model}},
		Data: map[string]string{modelWindowKey(): raw},
	}))
}

// loggedReason is the reason of the first line logged with msg for
// configMap, or "".
func loggedReason(lines []map[string]any, msg, configMap string) string {
	for _, l := range lines {
		if l["msg"] == msg && l["configMap"] == configMap {
			r, _ := l["reason"].(string)
			return r
		}
	}
	return ""
}

// A slot labelled as the store's whose document does not read is not held
// for ever: the sweep frees it at once where its annotations name no kept
// model, and once it has stayed unreadable for a refresh where they name
// one. One whose document decodes as another kept model's is never freed.
// Each one freed is logged with why.
func TestModelWindowStore_AnUnreadableSlotIsReclaimed(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	w := v2Windows(t0)["ns|a"]
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	storedRaw(t, c, 0, "ns|gone", "{half a docu")
	storedRaw(t, c, 1, "ns|b", "{half a docu")
	stored(t, c, 2, modelWindowDoc{Version: modelWindowVersion + 1, Writer: writer, Model: "ns|b2", Window: w}, nil)
	// ns|b and ns|b2 are kept but not written (they do not encode).
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true,
		out:  map[string]slo.ModelWindowSnapshot{"ns|a": w, "ns|b": w, "ns|b2": w},
		errs: map[string]error{"ns|b": errors.New("no"), "ns|b2": errors.New("no")}}
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	const freed = "Model windows: a slot whose document does not read was freed"
	cms := windowConfigMaps(t, c)
	assert.NotContains(t, cms, modelWindowSlotName(0), "its annotations name no kept model: freed at the first sweep")
	assert.Contains(t, loggedReason(lines, freed, modelWindowSlotName(0)), "name no model whose window is kept")
	require.Contains(t, cms, modelWindowSlotName(1), "it names a kept model: not before a refresh")
	require.Contains(t, cms, modelWindowSlotName(2))
	rv2 := cms[modelWindowSlotName(2)].ResourceVersion

	e.writeModelWindows(ctx, t0.Add(learnedStateRefresh))
	cms = windowConfigMaps(t, c)
	assert.NotContains(t, cms, modelWindowSlotName(1), "unreadable for a refresh: freed")
	assert.Contains(t, loggedReason(lines, freed, modelWindowSlotName(1)), "has not read for 15m0s")
	e.writeModelWindows(ctx, t0.Add(2*learnedStateRefresh))
	cms = windowConfigMaps(t, c)
	require.Contains(t, cms, modelWindowSlotName(2), "it decodes as another kept model's document: never freed")
	assert.Equal(t, rv2, cms[modelWindowSlotName(2)].ResourceVersion, "nor written")
	assert.Empty(t, loggedReason(lines, freed, modelWindowSlotName(2)))
}

// With every slot held, a model whose own slot (by its annotations) holds a
// document that does not read writes its window there, at once, and says
// why.
func TestModelWindowStore_AModelReclaimsItsUnreadableSlot(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	w := v2Windows(t0)["ns|a"]
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	out := map[string]slo.ModelWindowSnapshot{"ns|new": w}
	errs := map[string]error{}
	for i := range modelWindowSlots - 1 {
		key := fmt.Sprintf("ns|m%02d", i)
		stored(t, c, i, modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: key, Window: w}, nil)
		out[key], errs[key] = w, errors.New("no")
	}
	last := modelWindowSlots - 1
	storedRaw(t, c, last, "ns|new", "not json")
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: out, errs: errs})
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	got, doc := windowOf(t, windowConfigMaps(t, c), "ns|new")
	assert.Equal(t, modelWindowSlotName(last), got, "the model took its own unreadable slot")
	assert.Equal(t, w.Steps, doc.Window.Steps)
	assert.Contains(t, loggedReason(lines, "Model windows: a slot whose document does not read is reclaimed", got),
		"name the model written")
}

// A slot that, read to be written, holds another kept model's window is not
// overwritten: the model takes another slot, or, with none left, its window
// stays in memory and the reason is logged.
func TestModelWindowStore_ASlotTakenByAnotherKeptModelIsNotOverwritten(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	w := v2Windows(t0)["ns|a"]
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "other"}
	out := map[string]slo.ModelWindowSnapshot{"ns|a": w, "ns|b": w}
	errs := map[string]error{"ns|b": errors.New("no")}
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: out, errs: errs})
	e.restoreModelWindows(ctx, t0)
	// After the restore, so the store holds slot 0 as free.
	stored(t, c, 0, modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|b", Window: w}, nil)
	before := windowConfigMaps(t, c)[modelWindowSlotName(0)]
	e.writeModelWindows(ctx, t0)
	cms := windowConfigMaps(t, c)
	assert.Equal(t, before.ResourceVersion, cms[modelWindowSlotName(0)].ResourceVersion, "ns|b's slot is not written")
	_, doc := windowOf(t, cms, "ns|b")
	assert.Equal(t, "ns|b", doc.Model)
	got, _ := windowOf(t, cms, "ns|a")
	assert.Equal(t, modelWindowSlotName(1), got, "ns|a took the next slot")

	// Every other slot taken by a kept model since: ns|c has none.
	for i := 2; i < modelWindowSlots; i++ {
		key := fmt.Sprintf("ns|k%02d", i)
		stored(t, c, i, modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: key, Window: w}, nil)
		out[key], errs[key] = w, errors.New("no")
	}
	out["ns|c"] = w
	before2 := windowConfigMaps(t, c)
	e.writeModelWindows(ctx, t0.Add(time.Minute))
	after := windowConfigMaps(t, c)
	for name, cm := range before2 {
		assert.Equal(t, cm.ResourceVersion, after[name].ResourceVersion, "%s is not overwritten", name)
	}
	got, _ = windowOf(t, after, "ns|c")
	assert.Empty(t, got, "ns|c is held in memory")
	logged := false
	for _, l := range lines {
		if s, _ := l["error"].(string); l["model"] == "ns|c" && strings.Contains(s, "no free slot") {
			logged = true
		}
	}
	assert.True(t, logged, "and the reason is logged")
}

// A Forbidden in the sweep, on its list or on a slot's read, is reported as
// a Forbidden, is never read as the slot being gone, and deletes nothing.
// Once the reads work, the slot is freed.
func TestModelWindowStore_AForbiddenSweepFreesNothing(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	forbidList, forbidGet := false, ""
	deletes := 0
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no Role"))
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*metav1.PartialObjectMetadataList); ok && forbidList {
				return forbidden
			}
			return c.List(ctx, list, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == forbidGet {
				return forbidden
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			deletes++
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	const b = "ns|org/b-1"
	slotB, _ := windowOf(t, windowConfigMaps(t, c), b)
	require.NotEmpty(t, slotB)
	i, _ := modelWindowSlotOf(slotB)
	delete(spy.out, b)
	forbiddenLogged := func(op, what string) bool {
		for _, l := range lines {
			s, _ := l["error"].(string)
			if l["operation"] == op && (what == "" || l["model"] == what) && strings.Contains(s, "forbidden") {
				return true
			}
		}
		return false
	}

	forbidList = true
	e.writeModelWindows(ctx, t0.Add(learnedStateRefresh))
	assert.True(t, forbiddenLogged("list", ""), "the list's Forbidden is reported: %v", lines)
	assert.Equal(t, 0, deletes)
	assert.Contains(t, windowConfigMaps(t, c), slotB)
	assert.Equal(t, b, e.modelWindowStore.slots[i], "the slot is not read as gone")

	forbidList, forbidGet = false, slotB
	e.writeModelWindows(ctx, t0.Add(2*learnedStateRefresh))
	assert.True(t, forbiddenLogged("delete", slotB), "the read's Forbidden is reported: %v", lines)
	assert.Equal(t, 0, deletes)
	assert.Contains(t, windowConfigMaps(t, c), slotB)
	assert.Equal(t, b, e.modelWindowStore.slots[i], "the slot is not read as gone")

	forbidGet = ""
	e.writeModelWindows(ctx, t0.Add(3*learnedStateRefresh))
	assert.Equal(t, 1, deletes, "once the reads work, the slot is freed")
	assert.NotContains(t, windowConfigMaps(t, c), slotB)
}
