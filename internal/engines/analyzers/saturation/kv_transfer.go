package saturation

import (
	"math"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchPlannerKVTransfer is the replay switch for the KV transfer
// bandwidth as a resource of the shared knee (docs/proposals/shared-knee.md,
// step 5, "4. KV transfer bandwidth"). On, each serving decode pod of a
// variant whose engine arguments name a KV connector or an offload is read
// every cycle for what it moved over the connector (NIXL: decode pulls), and
// the analyzer keeps, per variant and prompt bucket:
//
//   - the points the onset and the plateau are read from (whatif.KVTransferOf):
//     the bytes a second, the time per byte, the tokens it took over the
//     transfer, the requests it completed and the loads in flight;
//   - the transfer-capacity window: the bytes a second a pod carried, kept
//     beside the prefill throughput bound in its window form, one sample a
//     minute at the mean across pods and its held lower confidence bound
//     (prefill_bound_held.go), so the figure is the most a pod carried with
//     the noise taken out. Unlike the prefill bound it reads every serving
//     row, not only queuing ones: it is the "unsaturated" lower bound, which
//     never floors the controller (whatif.KVTransferFloor).
//
// KVTransferRow reads both through whatif.KVTransferOf into a resource row
// at a what-if rate and replica count, for the planner's knee and, once the
// switch is on in the controller, its floor; both read the same state.
//
// Planner-only: off from the constructor, on in the planner
// (learnreplay.PlannerSwitches). Off, nothing is recorded or read, and the
// collector issues no transfer query on its account (ReadsKVTransfer).
const SwitchPlannerKVTransfer = "planner-kv-transfer"

// kvTransferRole is the role field of the transfer-capacity window's key: a
// decode throughput key with its role replaced and its output bucket set to
// prefillOutputBucket, since the bytes a request moves are its prompt's, not
// its answer's. A distinct role keeps the window from ever being read as
// mu's, as the prefill bounds' are kept (isPrefillBoundKey).
const kvTransferRole = "kv-transfer"

// kvTransferPointsCap is the most points a key keeps for the onset and the
// plateau: a day of one pod read a minute. Stated, not measured: enough
// points past an onset for OnsetOf's windows on a fleet that saturated for
// an hour, bounded so a long-lived variant's memory is.
const kvTransferPointsCap = 1440

// kvTransferSeries is one key's points, with the engine arguments they were
// read under and what the arguments state.
type kvTransferSeries struct {
	args   string
	points []whatif.TransferPoint
	at     time.Time
	// inflightCap is --max-num-inflight-kv-loads, 0 unset; fallback the
	// model configuration's bytes a token, NaN where unread.
	inflightCap int
	fallback    float64
}

// kvTransferKey is the transfer-capacity window's key for a decode
// throughput key; empty for a key of any other shape or role.
func kvTransferKey(throughputKey string) string {
	f := strings.Split(throughputKey, "|")
	if len(f) != 9 || f[5] != domain.RoleDecode {
		return ""
	}
	f[5], f[7] = kvTransferRole, prefillOutputBucket
	return strings.Join(f, "|")
}

// isKVTransferKey reports whether key is a transfer-capacity window's key.
func isKVTransferKey(key string) bool {
	f := strings.Split(key, "|")
	return len(f) == 9 && f[5] == kvTransferRole
}

// NamesKVTransfer reports whether p's arguments name a KV connector or an
// offload: the variants whose transfer is read (and whose namespace issues
// the transfer queries on scaling cycles, collector ReadKVTransferInputsIn).
func NamesKVTransfer(p *capacity.EngineParams) bool {
	return p != nil && (p.KVConnector != "" || p.KVOffloadingSize > 0 || p.KVOffloadingBackend != "")
}

// ReadsKVTransfer reports whether the analyzer reads the KV transfer
// (SwitchPlannerKVTransfer): the engine names the namespaces that issue the
// transfer queries only when it does.
func (a *SaturationAnalyzer) ReadsKVTransfer() bool { return a.plannerKVTransfer }

// transferPointOf is rm's NIXL transfer as a point, and whether it has one.
func transferPointOf(rm domain.ReplicaMetrics) (whatif.TransferPoint, bool) {
	p := whatif.NotReadTransferPoint()
	found := false
	for _, t := range rm.KVTransferRates {
		if t.Kind == domain.KVTransferNIXL && t.ByteRate >= 0 && !math.IsInf(t.ByteRate, 0) {
			p.BytesPerSecond, p.SecondsPerSecond, found = t.ByteRate, t.SecondsRate, true
		}
	}
	if !found {
		return p, false
	}
	if rm.ExternalKVTransferTokenRateKnown {
		p.TokensPerSecond = rm.ExternalKVTransferTokenRate
	}
	if finitePositive(rm.RequestRate) {
		p.Rate = rm.RequestRate
	}
	if rm.KVFetchInProgressKnown {
		p.InFlight = rm.KVFetchInProgress
	}
	return p, true
}

// noteKVTransfer records a decode row's KV transfer (SwitchPlannerKVTransfer):
// its point, and its bytes a second on the transfer-capacity window. Nothing
// when the switch is off, the row is not a serving decode row, the variant's
// arguments name no connector or offload, or the row read no NIXL transfer.
// It moves no figure: KVTransferRow reads what it keeps.
func (a *SaturationAnalyzer) noteKVTransfer(rm domain.ReplicaMetrics, role, throughputKey, args string,
	params *capacity.EngineParams, adm admission) {
	if !a.plannerKVTransfer || domain.CanonicalRole(role) != domain.RoleDecode || !adm.serving() || !NamesKVTransfer(params) {
		return
	}
	key := kvTransferKey(throughputKey)
	p, ok := transferPointOf(rm)
	if key == "" || !ok {
		return
	}
	a.mu.Lock()
	a.throughputWindowUnderLocked(key, args)
	if a.kvTransfers == nil {
		a.kvTransfers = map[string]*kvTransferSeries{}
	}
	s := a.kvTransfers[key]
	if s == nil || s.args != args {
		// Read under other arguments: another engine's link, cleared.
		s = &kvTransferSeries{args: args}
		a.kvTransfers[key] = s
	}
	s.inflightCap = params.MaxNumInflightKVLoads
	s.fallback = params.ModelConfig.KVBytesPerToken(params.KvCacheDtype)
	s.at = a.now()
	s.points = append(s.points, p)
	if n := len(s.points); n > kvTransferPointsCap {
		s.points = append(s.points[:0], s.points[n-kvTransferPointsCap:]...)
	}
	a.mu.Unlock()
	if p.BytesPerSecond > 0 {
		a.notePrefillBoundSample(key, rm.PodName, p.BytesPerSecond, args, readEvidence{})
	}
}

// kvTransferLatestLocked is the variant's series last written, with its
// key; nil where none. Callers hold a.mu.
func (a *SaturationAnalyzer) kvTransferLatestLocked(namespace, modelID, variant string) (string, *kvTransferSeries) {
	prefix := namespace + "|" + variant + "|" + modelID + "|"
	var key string
	var latest *kvTransferSeries
	for k, s := range a.kvTransfers {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if latest == nil || s.at.After(latest.at) || (s.at.Equal(latest.at) && k < key) {
			key, latest = k, s
		}
	}
	return key, latest
}

// KVTransfer is the variant's KV transfer as the analyzer learned it, read
// through whatif.KVTransferOf on the series last written and its window's
// held figure, with prior the engine's own bytes a token (nil falls back to
// the model configuration's formula). False with the switch off or nothing
// read for the variant.
func (a *SaturationAnalyzer) KVTransfer(namespace, modelID, variant string, prior *whatif.KVBytesPrior) (whatif.KVTransfer, bool) {
	if !a.plannerKVTransfer {
		return whatif.KVTransfer{}, false
	}
	a.mu.Lock()
	key, s := a.kvTransferLatestLocked(namespace, modelID, variant)
	if s == nil {
		a.mu.Unlock()
		return whatif.KVTransfer{}, false
	}
	held := math.NaN()
	if ra, ok := a.saturatedThroughput[key]; ok && ra.Len() > 0 {
		held = max(ra.Average(), a.prefillBoundHeld[key].tokens)
	}
	in := whatif.KVTransferInputs{Points: append([]whatif.TransferPoint(nil), s.points...), Held: held,
		InflightCap: s.inflightCap, PortRate: math.NaN(), Prior: prior, Fallback: s.fallback}
	a.mu.Unlock()
	return whatif.KVTransferOf(in), true
}

// KVTransferRow is the variant's KV transfer row for a pod at fleetRate
// requests a second over replicas pods, each request moving
// tokensPerRequest tokens (NaN: the mix read): the call the shared knee's
// coordinator makes for a variant at a what-if rate and replica count. Its
// knee is measured where the onset or the plateau was read, a lower bound
// otherwise; False as KVTransfer is.
func (a *SaturationAnalyzer) KVTransferRow(namespace, modelID, variant string, prior *whatif.KVBytesPrior,
	fleetRate float64, replicas int, tokensPerRequest float64) (whatif.ResourceRow, bool) {
	t, ok := a.KVTransfer(namespace, modelID, variant, prior)
	if !ok {
		return whatif.ResourceRow{}, false
	}
	return t.RowAt(fleetRate, replicas, tokensPerRequest), true
}

// KVTransferFloor is the transfer knee the controller may floor the
// variant's count on: whatif.KVTransferFloor of its row at the current rate,
// OK only where the knee was measured or stated, so a link that never
// saturated, however high its rate climbed, never floors the fleet.
func (a *SaturationAnalyzer) KVTransferFloor(namespace, modelID, variant string, prior *whatif.KVBytesPrior,
	fleetRate float64, replicas int) whatif.Least {
	row, ok := a.KVTransferRow(namespace, modelID, variant, prior, fleetRate, replicas, math.NaN())
	if !ok {
		return whatif.Least{}
	}
	return whatif.KVTransferFloor(row)
}
