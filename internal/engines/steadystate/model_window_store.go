package steadystate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// The slo analyzer's v2 latency windows (slo.SwitchV2WindowEvidence) survive
// a controller restart in one ConfigMap per model in the controller's
// namespace: step 1 of docs/proposals/shared-evidence-per-consumer-estimates.md.
// One model's window, kept as steps, is about 326 KiB in the document of a
// large P/D model at the full window, so the windows do not fit beside the
// learned state in its one ConfigMap (learnedStateMaxBytes); one ConfigMap
// each gives every model the API server's 1 MiB object limit.
//
// The ConfigMaps are a fixed set of slots, scaling-manager-model-window-v1-0
// to -15: the analyzer keeps at most slo.ModelMaxWindows windows at once, so
// as many slots hold them all, and the names are known ahead. The Role
// (config/base/rbac/model-window-role.yaml) limits update and delete to
// these names; only create cannot be limited by name. Each slot's
// annotations, and its document, name the model it holds.
//
// The store runs only with LEARNED_STATE_SNAPSHOT on and the switch on in the
// slo analyzer (KeepsModelWindows). With either off it makes no API call, and
// the learned-state document is not touched either way.
//
// It follows the learned-state store's rules. Only the acting (leader)
// controller runs a cycle, so only it restores and writes. It restores once,
// on its first cycle, before the slo analyzer observes, from one list of the
// slots with their data; until that list has succeeded it writes nothing, so
// a store it could not read is never overwritten from an empty memory. The
// windows it restores are marked written, and are not written again until a
// step is cut or learnedStateRefresh has passed since they were.
//
// It writes at most once per learnedStateInterval, and a model's window only
// when a step was cut (its digest changed) or learnedStateRefresh has passed:
// the analyzer encodes only those windows, after its lock is released. Each
// write is a get of the model's slot, then a create or update, retried on a
// conflict; no list. A write that fails is retried no sooner than a backoff
// that doubles from learnedStateInterval to learnedStateRefresh, and a
// Forbidden ends the pass. A window whose document does not fit
// modelWindowMaxBytes is not written at all, never cut to fit: it stays in
// memory and the reason is logged.
//
// At most once per learnedStateRefresh it lists the slots' metadata alone,
// and frees the slots of models whose windows the analyzer no longer keeps.
// It deletes only its own: a slot labelled as one, whose document of this
// version was written in this namespace, for a model no longer kept. A slot
// that also holds another version's document loses only this version's; a
// slot it cannot read as its own is left as it is. A slot labelled as its
// own whose document of this version does not read (it does not decode, is
// of another version, or names no writer) is slotCorrupt: freed once its
// annotations name no model the analyzer keeps, or once it has stayed
// unreadable for learnedStateRefresh, and never while what it decodes as is
// another kept model's document. Each one freed is logged with its reason.
//
// Whether a slot is an orphan is judged by the writer's own kept windows. Two
// controllers acting at once across a leader handoff may judge each other's
// windows orphans and take each other's slots: no write is lost to another
// (each update carries the resourceVersion of its read), at most one model's
// window replaces another's, and the next restore sorts the slots out.
//
// The windows' models live
// in other namespaces than the controller's, and an owner reference cannot
// cross a namespace, so this sweep is the cleanup path.
const (
	// modelWindowPrefix opens each slot's name; its index ends it.
	modelWindowPrefix = "scaling-manager-model-window-v1-"
	// modelWindowSlots is how many slots there are: the most windows the
	// analyzer keeps at once.
	modelWindowSlots = slo.ModelMaxWindows
	// modelWindowComponent is the app.kubernetes.io/component label every
	// slot carries, and the store lists by.
	modelWindowComponent = "model-window"
	// modelWindowVersion is the document's format version, and part of its
	// data key, as for the learned state: a document of another version is
	// left in place on a write and on a sweep, and never restored.
	modelWindowVersion = 1
	// modelWindowMaxBytes bounds a document. modelWindowMaxData bounds all a
	// ConfigMap's data, other versions' documents included, below the API
	// server's 1 MiB object limit with room for its metadata.
	modelWindowMaxBytes = 900 << 10
	modelWindowMaxData  = 960 << 10
	// The annotations that name a slot's model. A label value cannot hold a
	// model ID (a "/" is not allowed).
	modelWindowNamespaceAnnotation = "llm-d.ai/model-namespace"
	modelWindowModelAnnotation     = "llm-d.ai/model-id"
)

// What a slot holds, besides a model's key (namespace|model), which never
// begins with a NUL.
const (
	// slotFree is a slot with no document of this version: no ConfigMap, or
	// one holding another version's alone.
	slotFree = ""
	// slotOrphan is a slot whose document of this version this controller
	// wrote, but that names no model it can be read as.
	slotOrphan = "\x00orphan"
	// slotForeign is a slot the store does not write or delete: not
	// labelled as one of its own, or its document of this version not one
	// this controller wrote.
	slotForeign = "\x00foreign"
	// slotCorrupt is a slot labelled as one of the store's whose document
	// of this version does not read: it does not decode, is of another
	// version, or names no writer. It is reclaimable (reclaimable).
	slotCorrupt = "\x00corrupt"
)

// modelWindowUnread is what the store knows of a slotCorrupt slot: since
// when it has been seen so, the model its annotations name, and the model
// its document names where it decodes.
type modelWindowUnread struct {
	since     time.Time
	annotated string
	decoded   string
}

// errModelWindowSlotTaken says a slot turned out to hold another model's
// window, or a document not this store's, when it was read to be written.
var errModelWindowSlotTaken = errors.New("the slot holds another window")

// modelWindowLabels are the labels of every slot.
func modelWindowLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/component": modelWindowComponent,
		"app.kubernetes.io/part-of": "scaling-manager"}
}

// modelWindowKey is the ConfigMap data key this version's document lives
// under.
func modelWindowKey() string { return fmt.Sprintf("v%d", modelWindowVersion) }

// modelWindowSlotName is the name of slot i.
func modelWindowSlotName(i int) string { return modelWindowPrefix + strconv.Itoa(i) }

// modelWindowSlotNames is every slot's name, in order: the names the Role
// grants update and delete on.
func modelWindowSlotNames() []string {
	out := make([]string, modelWindowSlots)
	for i := range out {
		out[i] = modelWindowSlotName(i)
	}
	return out
}

// modelWindowSlotOf is the index of the slot named name, or false where the
// name is not a slot's.
func modelWindowSlotOf(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, modelWindowPrefix)
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(rest)
	if err != nil || i < 0 || i >= modelWindowSlots || modelWindowSlotName(i) != name {
		return 0, false
	}
	return i, true
}

// modelWindowDoc is one model's stored document.
type modelWindowDoc struct {
	Version   int                `json:"version"`
	WrittenAt time.Time          `json:"writtenAt"`
	Writer    learnedStateWriter `json:"writer"`
	// Model is the window's key, namespace|model: the restore checks it
	// against the slot's annotations, so a document copied under another
	// model's annotations is not taken for that model's.
	Model  string                  `json:"model"`
	Window slo.ModelWindowSnapshot `json:"window"`
}

// modelWindowHolder says what cm, a slot, holds (slotFree, slotOrphan,
// slotForeign, slotCorrupt, or the key of the model whose window it holds),
// its document where it holds this store's (for slotCorrupt, as much as
// decoded), and why it is not a model's window, or "".
func modelWindowHolder(cm *corev1.ConfigMap) (string, modelWindowDoc, string) {
	for k, v := range modelWindowLabels() {
		if cm.Labels[k] != v {
			return slotForeign, modelWindowDoc{}, "not labelled as a model window"
		}
	}
	raw, ok := cm.Data[modelWindowKey()]
	if !ok {
		return slotFree, modelWindowDoc{}, fmt.Sprintf("no document of version %d", modelWindowVersion)
	}
	var doc modelWindowDoc
	switch err := json.Unmarshal([]byte(raw), &doc); {
	case err != nil:
		return slotCorrupt, modelWindowDoc{}, "the document does not decode: " + err.Error()
	case doc.Version != modelWindowVersion:
		return slotCorrupt, modelWindowDoc{Model: doc.Model}, fmt.Sprintf("version %d, this controller reads %d", doc.Version, modelWindowVersion)
	case doc.Writer.Identity == "" || doc.Writer.Namespace == "":
		return slotCorrupt, modelWindowDoc{Model: doc.Model}, "the document names no writer"
	case doc.Writer.Namespace != config.SystemNamespace():
		return slotForeign, modelWindowDoc{}, "written by a controller in another namespace"
	case doc.Model == "" || strings.HasPrefix(doc.Model, "\x00") ||
		cm.Annotations[modelWindowNamespaceAnnotation]+"|"+cm.Annotations[modelWindowModelAnnotation] != doc.Model:
		return slotOrphan, modelWindowDoc{}, "the document names another model than the ConfigMap"
	}
	return doc.Model, doc, ""
}

// modelWindowKeeper is the part of the slo analyzer that exports and
// restores its v2 windows, taken as an optional interface as
// modelInputsObserver is.
type modelWindowKeeper interface {
	KeepsModelWindows() bool
	ExportModelWindows(due func(key string, s slo.ModelWindowSnapshot) bool) (map[string]slo.ModelWindowSnapshot, map[string]error)
	RestoreModelWindows(map[string]slo.ModelWindowSnapshot) slo.ModelWindowsRestore
}

var _ modelWindowKeeper = (*slo.Analyzer)(nil)

// modelWindowStoreState is the engine's between-cycle state for the store.
type modelWindowStoreState struct {
	// restored is set once a list has succeeded. Until then nothing is
	// written or deleted. listRetry paces the list until then.
	restored  bool
	listRetry modelWindowRetry
	lastPass  time.Time
	lastSweep time.Time
	// slots is what each slot holds, as last read or written.
	slots [modelWindowSlots]string
	// unread is, per slot holding slotCorrupt, what reclaimable judges it
	// by.
	unread [modelWindowSlots]modelWindowUnread
	// written is, per model key, what was last written and when.
	written map[string]modelWindowWritten
	// retry paces, per model key, a write that failed.
	retry map[string]*modelWindowRetry
	// lastErr is the last failure reported per operation and model, so each
	// is logged once per change (reportModelWindowErr).
	lastErr map[string]string
}

type modelWindowWritten struct {
	digest string
	at     time.Time
}

// modelWindowRetry is the backoff of a store operation that failed.
type modelWindowRetry struct {
	failures int
	next     time.Time
}

// failed records a failure at now, and is how long until the next try:
// learnedStateInterval, doubled with each failure in a row, at most
// learnedStateRefresh.
func (r *modelWindowRetry) failed(now time.Time) time.Duration {
	r.failures++
	d := min(learnedStateInterval<<min(r.failures-1, 8), learnedStateRefresh)
	r.next = now.Add(d)
	return d
}

// waiting says whether a try at now is too soon after a failure.
func (r *modelWindowRetry) waiting(now time.Time) bool {
	return r != nil && now.Before(r.next)
}

// due says whether the window w of the model key is to be written at now:
// not while its last write's backoff runs, and then when it was never
// written, a step was cut since, or its last write is learnedStateRefresh
// old.
func (st *modelWindowStoreState) due(key string, w slo.ModelWindowSnapshot, now time.Time) bool {
	if st.retry[key].waiting(now) {
		return false
	}
	last, ok := st.written[key]
	return !ok || last.digest != modelWindowDigest(w) || now.Sub(last.at) >= learnedStateRefresh
}

// slotOf is the slot holding the model key's window, or -1.
func (st *modelWindowStoreState) slotOf(key string) int {
	return slices.Index(st.slots[:], key)
}

// slotNameOf is the name of the slot holding the model key's window, or ""
// where none does.
func (st *modelWindowStoreState) slotNameOf(key string) string {
	if i := st.slotOf(key); i >= 0 {
		return modelWindowSlotName(i)
	}
	return ""
}

// freeSlot is a slot the window of the model key may take: a free one
// first, then one holding a window of this store's that the analyzer no
// longer keeps, then a slotCorrupt one it may reclaim at now; -1 when every
// slot holds a kept window or a document not this store's.
func (st *modelWindowStoreState) freeSlot(key string, kept map[string]slo.ModelWindowSnapshot, now time.Time) int {
	if i := slices.Index(st.slots[:], slotFree); i >= 0 {
		return i
	}
	if i := slices.IndexFunc(st.slots[:], func(h string) bool { return orphaned(h, kept) }); i >= 0 {
		return i
	}
	for i := range st.slots {
		if _, ok := st.reclaimable(i, key, kept, now); ok {
			return i
		}
	}
	return -1
}

// hold records that slot i holds h as read from cm at now. A slot that
// stays slotCorrupt keeps the time it was first seen so.
func (st *modelWindowStoreState) hold(i int, h string, cm *corev1.ConfigMap, doc modelWindowDoc, now time.Time) {
	if h != slotCorrupt {
		st.slots[i], st.unread[i] = h, modelWindowUnread{}
		return
	}
	since := now
	if st.slots[i] == slotCorrupt && !st.unread[i].since.IsZero() {
		since = st.unread[i].since
	}
	st.slots[i] = h
	st.unread[i] = modelWindowUnread{since: since, decoded: doc.Model,
		annotated: cm.Annotations[modelWindowNamespaceAnnotation] + "|" + cm.Annotations[modelWindowModelAnnotation]}
}

// reclaimable says whether slot i, where it holds slotCorrupt, may be taken
// at now by the window of the model key ("" for the sweep), and why. Never
// where its document decodes as another kept model's. Otherwise, where its
// annotations name key or no kept model, or it has stayed unreadable for
// learnedStateRefresh.
func (st *modelWindowStoreState) reclaimable(i int, key string, kept map[string]slo.ModelWindowSnapshot, now time.Time) (string, bool) {
	if st.slots[i] != slotCorrupt {
		return "", false
	}
	u := st.unread[i]
	if _, ok := kept[u.decoded]; ok && u.decoded != key {
		return "", false
	}
	if _, ok := kept[u.annotated]; !ok {
		return "its document does not read, and its annotations name no model whose window is kept", true
	}
	if u.annotated == key {
		return "its document does not read, and its annotations name the model written", true
	}
	if now.Sub(u.since) >= learnedStateRefresh {
		return fmt.Sprintf("its document has not read for %s", now.Sub(u.since)), true
	}
	return "", false
}

// orphaned says whether a slot holding h holds a window of this store's
// that the analyzer no longer keeps.
func orphaned(h string, kept map[string]slo.ModelWindowSnapshot) bool {
	if h == slotFree || h == slotForeign || h == slotCorrupt {
		return false
	}
	_, ok := kept[h]
	return !ok
}

// modelWindows is the slo analyzer as the keeper of its v2 windows, nil
// where it is not one or the store is off: LEARNED_STATE_SNAPSHOT off, or
// slo.SwitchV2WindowEvidence off.
func (e *Engine) modelWindows() modelWindowKeeper {
	if e.Config == nil || !e.Config.LearnedStateSnapshotEnabled() {
		return nil
	}
	k, _ := e.sloAnalyzer.(modelWindowKeeper)
	if k == nil || !k.KeepsModelWindows() {
		return nil
	}
	return k
}

// reportModelWindowErr logs a failure of op on what (a model key, a slot,
// or "" for the list) at Error once per change of its error, and its
// recovery once.
func (e *Engine) reportModelWindowErr(logger logr.Logger, op, what string, err error, msg string, kv ...any) {
	st := &e.modelWindowStore
	if st.lastErr == nil {
		st.lastErr = map[string]string{}
	}
	slot := op + "|" + what
	text := ""
	if err != nil {
		text = err.Error()
	}
	prev := st.lastErr[slot]
	if text == prev {
		return
	}
	if text == "" {
		delete(st.lastErr, slot)
	} else {
		st.lastErr[slot] = text
	}
	kv = append(kv, "namespace", config.SystemNamespace(), "operation", op)
	if what != "" {
		kv = append(kv, "model", what)
	}
	if err != nil {
		logger.Error(err, msg, kv...)
		return
	}
	if prev != "" {
		logger.Info("Model windows: the store works again", kv...)
	}
}

// restoreModelWindows runs at the start of a cycle until a list has
// succeeded, and hands the slo analyzer every stored window that is of this
// version, names its own model and was written in this namespace. The
// analyzer then leaves out a window last used too long ago. Each window left
// out is logged with its reason, and the model starts with an empty window.
// The windows restored are marked written as of their documents' WrittenAt.
func (e *Engine) restoreModelWindows(ctx context.Context, now time.Time) {
	k := e.modelWindows()
	if k == nil {
		return
	}
	st := &e.modelWindowStore
	if st.restored || st.listRetry.waiting(now) {
		return
	}
	logger := ctrl.LoggerFrom(ctx).WithName("model-windows")
	var list corev1.ConfigMapList
	if err := e.learnedStateReader().List(ctx, &list, client.InNamespace(config.SystemNamespace()),
		client.MatchingLabels(modelWindowLabels())); err != nil {
		d := st.listRetry.failed(now)
		e.reportModelWindowErr(logger, "read", "", err,
			"Model windows: could not list the stored windows; nothing restored, and nothing will be written until a list succeeds",
			"retryIn", d.String())
		return
	}
	e.reportModelWindowErr(logger, "read", "", nil, "")
	st.restored = true
	st.listRetry = modelWindowRetry{}
	docs, docSlot := map[string]modelWindowDoc{}, map[string]int{}
	rejected := 0
	slices.SortFunc(list.Items, func(x, y corev1.ConfigMap) int { return strings.Compare(x.Name, y.Name) })
	for i := range list.Items {
		cm := &list.Items[i]
		n, ok := modelWindowSlotOf(cm.Name)
		if !ok {
			rejected++
			logger.Info("Model windows: a ConfigMap labelled as a model window is not one of this version's slots; not restored, and left as it is",
				"configMap", cm.Name)
			continue
		}
		holder, doc, why := modelWindowHolder(cm)
		st.hold(n, holder, cm, doc, now)
		if why != "" {
			rejected++
			logger.Info("Model windows: a stored window is not restored; its model starts with an empty window",
				"configMap", cm.Name, "reason", why)
			continue
		}
		if j, dup := docSlot[holder]; dup {
			// Two slots hold one model: the newer is restored, and the other
			// is this store's orphan, for the sweep.
			older, newer := n, j
			if doc.WrittenAt.After(docs[holder].WrittenAt) {
				older, newer = j, n
			}
			st.slots[older], st.slots[newer] = slotOrphan, holder
			rejected++
			logger.Info("Model windows: a stored window is not restored; its model starts with an empty window",
				"configMap", modelWindowSlotName(older), "reason", "another slot holds a newer window of the same model")
			if newer == j {
				continue
			}
		}
		docs[holder], docSlot[holder] = doc, n
	}
	snap := make(map[string]slo.ModelWindowSnapshot, len(docs))
	for key, doc := range docs {
		snap[key] = doc.Window
	}
	rep := k.RestoreModelWindows(snap)
	for _, key := range slices.Sorted(maps.Keys(rep.Reasons)) {
		logger.Info("Model windows: a stored window is not restored; its model starts with an empty window",
			"configMap", st.slotNameOf(key), "model", key, "reason", rep.Reasons[key])
	}
	if st.written == nil {
		st.written = map[string]modelWindowWritten{}
	}
	for key, doc := range docs {
		if _, left := rep.Reasons[key]; !left {
			st.written[key] = modelWindowWritten{digest: modelWindowDigest(doc.Window), at: doc.WrittenAt}
		}
	}
	logger.Info("Model windows: stored windows restored", "stored", len(list.Items), "restored", rep.Restored,
		"rejected", rejected, "aged", rep.Aged, "unreadable", rep.Unreadable, "present", rep.Present,
		"overLimit", rep.OverLimit)
}

// modelWindowDigest identifies a window by what changes when a step is cut:
// its last cycles change every cycle, and are written with the step, with
// the refresh, or not at all (a restart loses at most ModelStep of them).
func modelWindowDigest(w slo.ModelWindowSnapshot) string {
	return strings.Join([]string{w.Prefill, w.Decode, w.PrefillArgs, w.DecodeArgs,
		w.Through.UTC().Format(time.RFC3339Nano), strconv.Itoa(w.Steps)}, "|")
}

// encodeModelWindow is the document of the window w of the model key, or an
// error when it does not fit budget. Never cut to fit: a window with part of
// its steps refits to another fit than the controller's.
func encodeModelWindow(key string, w slo.ModelWindowSnapshot, now time.Time, budget int) (string, error) {
	raw, err := json.Marshal(modelWindowDoc{Version: modelWindowVersion, WrittenAt: now,
		Writer: learnedStateWriter{Namespace: config.SystemNamespace(), Identity: learnedStateIdentity()},
		Model:  key, Window: w})
	if err != nil {
		return "", err
	}
	if len(raw) > budget {
		return "", fmt.Errorf("the window's document is %d bytes, over its bound of %d; kept in memory only, and not written", len(raw), budget)
	}
	return string(raw), nil
}

// modelWindowBudget is the bound of this version's document in a ConfigMap
// holding data: modelWindowMaxBytes, less what the ConfigMap's other keys
// take past modelWindowMaxData.
func modelWindowBudget(data map[string]string) int {
	others := 0
	for dk, v := range data {
		if dk != modelWindowKey() {
			others += len(dk) + len(v)
		}
	}
	return max(min(modelWindowMaxBytes, modelWindowMaxData-others-len(modelWindowKey())), 0)
}

// writeModelWindows writes each model's window whose steps changed, or whose
// last write is learnedStateRefresh old, at most once per
// learnedStateInterval, and sweeps the slots of models whose windows the
// analyzer no longer keeps.
func (e *Engine) writeModelWindows(ctx context.Context, now time.Time) {
	k := e.modelWindows()
	if k == nil {
		return
	}
	st := &e.modelWindowStore
	if !st.restored || (!st.lastPass.IsZero() && now.Sub(st.lastPass) < learnedStateInterval) {
		return
	}
	st.lastPass = now
	logger := ctrl.LoggerFrom(ctx).WithName("model-windows")
	if st.written == nil {
		st.written = map[string]modelWindowWritten{}
	}
	if st.retry == nil {
		st.retry = map[string]*modelWindowRetry{}
	}
	fail := func(key string) time.Duration {
		r := st.retry[key]
		if r == nil {
			r = &modelWindowRetry{}
			st.retry[key] = r
		}
		return r.failed(now)
	}
	windows, encodeErrs := k.ExportModelWindows(func(key string, w slo.ModelWindowSnapshot) bool { return st.due(key, w, now) })
	for _, key := range slices.Sorted(maps.Keys(encodeErrs)) {
		d := fail(key)
		e.reportModelWindowErr(logger, "write", key, encodeErrs[key],
			"Model windows: the window does not encode; not written, and its stored copy is kept", "retryIn", d.String())
	}
	forbidden := false
	for _, key := range slices.Sorted(maps.Keys(windows)) {
		w := windows[key]
		if w.Evidence == "" || forbidden {
			// Not due, did not encode, or the pass ended on a Forbidden.
			continue
		}
		if err := e.writeModelWindow(ctx, key, w, now, windows); err != nil {
			d := fail(key)
			e.reportModelWindowErr(logger, "write", key, err, "Model windows: the window was not written",
				"configMap", st.slotNameOf(key), "retryIn", d.String())
			// Forbidden is the Role, not this model: the others would be
			// forbidden too.
			forbidden = apierrors.IsForbidden(err)
			continue
		}
		delete(st.retry, key)
		e.reportModelWindowErr(logger, "write", key, nil, "", "configMap", st.slotNameOf(key))
		st.written[key] = modelWindowWritten{digest: modelWindowDigest(w), at: now}
	}
	for key := range st.written {
		if _, ok := windows[key]; !ok {
			delete(st.written, key)
		}
	}
	for key := range st.retry {
		if _, ok := windows[key]; !ok {
			delete(st.retry, key)
		}
	}
	e.sweepModelWindows(ctx, logger, now, windows)
}

// writeModelWindow writes one model's window into its slot, taking a free
// slot for a model that holds none.
func (e *Engine) writeModelWindow(ctx context.Context, key string, w slo.ModelWindowSnapshot, now time.Time,
	kept map[string]slo.ModelWindowSnapshot) error {
	st := &e.modelWindowStore
	slot := st.slotOf(key)
	for range modelWindowSlots {
		if slot < 0 {
			if slot = st.freeSlot(key, kept, now); slot < 0 {
				break
			}
		}
		err := e.writeModelWindowSlot(ctx, slot, key, w, now, kept)
		if errors.Is(err, errModelWindowSlotTaken) {
			slot = -1
			continue
		}
		if err == nil {
			st.slots[slot], st.unread[slot] = key, modelWindowUnread{}
		}
		return err
	}
	return fmt.Errorf("no free slot: each of the %d holds another kept window or a document this controller did not write", modelWindowSlots)
}

// writeModelWindowSlot writes one model's window into slot in a
// read-modify-write, retried on a conflict or a create that lost a race.
// Other versions' documents in the ConfigMap are kept, and count against
// modelWindowMaxData. A slot that holds another kept model's window, or a
// document not this store's, is not written (errModelWindowSlotTaken).
func (e *Engine) writeModelWindowSlot(ctx context.Context, slot int, key string, w slo.ModelWindowSnapshot, now time.Time,
	kept map[string]slo.ModelWindowSnapshot) error {
	st := &e.modelWindowStore
	ns, model, _ := strings.Cut(key, "|")
	name := modelWindowSlotName(slot)
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		var cm corev1.ConfigMap
		err := e.learnedStateReader().Get(ctx, client.ObjectKey{Namespace: config.SystemNamespace(), Name: name}, &cm)
		found := err == nil
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		if found {
			h, doc, _ := modelWindowHolder(&cm)
			st.hold(slot, h, &cm, doc, now)
			why, reclaim := st.reclaimable(slot, key, kept, now)
			if h != slotFree && h != key && !orphaned(h, kept) && !reclaim {
				return errModelWindowSlotTaken
			}
			if reclaim {
				ctrl.LoggerFrom(ctx).WithName("model-windows").Info("Model windows: a slot whose document does not read is reclaimed",
					"configMap", name, "model", key, "reason", why)
			}
		}
		raw, err := encodeModelWindow(key, w, now, modelWindowBudget(cm.Data))
		if err != nil {
			return err
		}
		if !found {
			cm = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: config.SystemNamespace(),
				Labels:      modelWindowLabels(),
				Annotations: map[string]string{modelWindowNamespaceAnnotation: ns, modelWindowModelAnnotation: model}},
				Data: map[string]string{modelWindowKey(): raw}}
			return e.client.Create(ctx, &cm)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		if cm.Annotations == nil {
			cm.Annotations = map[string]string{}
		}
		cm.Data[modelWindowKey()] = raw
		cm.Annotations[modelWindowNamespaceAnnotation], cm.Annotations[modelWindowModelAnnotation] = ns, model
		return e.client.Update(ctx, &cm)
	})
}

// sweepModelWindows, at most once per learnedStateRefresh, lists the slots'
// metadata and frees each slot holding a window of this store's that the
// analyzer no longer keeps (sweepModelWindowSlot). A slot it holds as a kept
// model's or as not its own is not read again.
func (e *Engine) sweepModelWindows(ctx context.Context, logger logr.Logger, now time.Time, kept map[string]slo.ModelWindowSnapshot) {
	st := &e.modelWindowStore
	if !st.lastSweep.IsZero() && now.Sub(st.lastSweep) < learnedStateRefresh {
		return
	}
	st.lastSweep = now
	var list metav1.PartialObjectMetadataList
	list.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMapList"))
	if err := e.learnedStateReader().List(ctx, &list, client.InNamespace(config.SystemNamespace()),
		client.MatchingLabels(modelWindowLabels())); err != nil {
		e.reportModelWindowErr(logger, "list", "", err, "Model windows: could not list the slots; none freed until the next sweep")
		return
	}
	e.reportModelWindowErr(logger, "list", "", nil, "")
	var listed [modelWindowSlots]bool
	for _, item := range list.Items {
		if i, ok := modelWindowSlotOf(item.Name); ok {
			listed[i] = true
		}
	}
	for i, h := range st.slots {
		_, keep := kept[h]
		switch {
		case !listed[i]:
			// Gone: a kept model's is written again in place.
			if !keep {
				st.slots[i], st.unread[i] = slotFree, modelWindowUnread{}
			}
		case h == slotForeign || keep:
		default:
			e.sweepModelWindowSlot(ctx, logger, now, i, kept)
		}
	}
}

// sweepModelWindowSlot reads slot i afresh and, where it holds this
// version's document of this store's for a model no longer kept, or a
// document that does not read and is reclaimable, deletes it: the
// ConfigMap, with preconditions on its UID and resourceVersion, or, where it
// also holds another key, this version's document alone.
func (e *Engine) sweepModelWindowSlot(ctx context.Context, logger logr.Logger, now time.Time, i int, kept map[string]slo.ModelWindowSnapshot) {
	st := &e.modelWindowStore
	name := modelWindowSlotName(i)
	var cm corev1.ConfigMap
	if err := e.learnedStateReader().Get(ctx, client.ObjectKey{Namespace: config.SystemNamespace(), Name: name}, &cm); err != nil {
		if apierrors.IsNotFound(err) {
			st.slots[i] = slotFree
			return
		}
		e.reportModelWindowErr(logger, "delete", name, err, "Model windows: could not read a slot to free it")
		return
	}
	h, doc, _ := modelWindowHolder(&cm)
	st.hold(i, h, &cm, doc, now)
	why, reclaim := st.reclaimable(i, "", kept, now)
	if !orphaned(h, kept) && !reclaim {
		return
	}
	msg := "Model windows: the stored window of a model whose window is no longer kept was deleted"
	if reclaim {
		msg = "Model windows: a slot whose document does not read was freed"
	}
	model := cm.Annotations[modelWindowNamespaceAnnotation] + "|" + cm.Annotations[modelWindowModelAnnotation]
	var err error
	if len(cm.Data) > 1 || len(cm.BinaryData) > 0 {
		delete(cm.Data, modelWindowKey())
		delete(cm.Annotations, modelWindowNamespaceAnnotation)
		delete(cm.Annotations, modelWindowModelAnnotation)
		err = e.client.Update(ctx, &cm)
	} else {
		err = e.client.Delete(ctx, &cm, client.Preconditions{UID: &cm.UID, ResourceVersion: &cm.ResourceVersion})
	}
	switch {
	case err == nil:
		st.slots[i], st.unread[i] = slotFree, modelWindowUnread{}
		kv := []any{"configMap", name, "model", model}
		if reclaim {
			kv = append(kv, "reason", why)
		}
		logger.Info(msg, kv...)
		e.reportModelWindowErr(logger, "delete", name, nil, "")
	case apierrors.IsNotFound(err), apierrors.IsConflict(err):
		// Gone already, or written since it was read: the next sweep judges
		// it again.
	default:
		e.reportModelWindowErr(logger, "delete", name, err, "Model windows: could not delete a stored window no longer kept")
	}
}
