// The capacity panel at /panel: the Capacity Panel Mock's two tabs, fed by
// the planner's API. Live shows the source's window, measured, beside what
// the planner predicts and the replicas it suggests; What if prices seven
// tied traffic sliders and the fleet on POST /v1/plan as they move. What it
// reads from the answers, the figures' model chips and bands, the tie
// solver and the reading of the Live window are panelcore.js's, which the
// planner's page shares; replay mode is replay.js's. The functions above the
// DOM part take answers and return values or markup, so
// hack/check-planner-panelview.mjs runs them under node.
//
// Needed and Planned are the controller's X and Y (llmsm_replicas_suggested
// before the share and limits, llmsm_replicas_provided after), as the
// source carries them (dayplan buckets[].controller), labelled "controller"
// live and "controller (recorded)" from a recording. In replay mode, on a
// recording that has none, and on a live Prometheus window that has none,
// they are the controller replayed over it at the page's SLO (dayplan
// buckets[].controllerReplayed): an SLO change replays it again, and the
// charts say re-pricing until it reaches the cursor or the window's end.
// Elsewhere, where the source has none, both are the planner's and say so. The latency at Planned and at
// Needed is the planner priced at those counts (POST /v1/plan), and the
// controller's own prediction (llmsm_slo_predicted_*) is drawn where the
// source carries it. Nothing is drawn that the API did not answer.

// PV_DAY_STEP is the Live window's step: the backtest's, five minutes.
const PV_DAY_STEP = "5m";

// PV_STAT_OPTIONS are the statistics the SLO bar offers: the backtest's.
const PV_STAT_OPTIONS = PANEL_STATS;

// PV_TRAFFIC are the Live charts of each mode: the quantity, what it is in
// an operator's words (source), and the API field it is read from (field,
// the hover; lI, C and U are derived from lambda, I and h).
const PV_TRAFFIC = {
  requests: [
    {key: "lambda", source: "measured, mean of each 5 min", field: "dayplan buckets[].rate.mean"},
    {key: "I", source: "measured mean prompt length", field: "dayplan buckets[].shape.promptTokens"},
    {key: "h", source: "share of input tokens served from cache", field: "dayplan buckets[].shape.prefixHitRate"},
    {key: "O", source: "measured mean output length", field: "dayplan buckets[].shape.outputTokens"},
  ],
  tokens: [
    {key: "lI", source: "λ·I = C + U", field: "λ·I"},
    {key: "C", source: "λ·I·h", field: "λ·I·h"},
    {key: "U", source: "λ·I·(1−h)", field: "λ·I·(1−h)"},
    {key: "G", source: "λ·O", field: "λ·O"},
  ],
};

// pvSrcHTML is a traffic chart's source line: the words, the API field
// its hover.
function pvSrcHTML(spec) {
  return `<div class="tsrc" title="${esc(spec.field || spec.source)}">${esc(spec.source)}</div>`;
}

// PV_GROUPS are the traffic group's title and subtitle in each mode.
const PV_GROUPS = {
  requests: {title: "Requests", sub: "request rate and the per-request means · token rates under Tokens"},
  tokens: {title: "Tokens", sub: "input (cached + uncached) and output token rates · request rate under Requests"},
};

// pvDef is a traffic quantity's symbol, label, unit and format: the tie's
// (PANEL_TIE_DEFS), and lambda*I, which only the Live tab draws.
function pvDef(key) {
  if (key === "lI") return {sym: "λ·I", label: "Input tokens λ·I", unit: "tok/s", fmt: x => panelFixed(x, 0)};
  return PANEL_TIE_DEFS[key];
}

// pvSeedUp is a measured latency as a target: two significant figures,
// rounded up and never below the measured value (a fleet that met it is
// not drawn missing it by the rounding), then up to the SLO bar's
// resolution, 1 ms for TTFT, 0.1 ms for TPOT.
function pvSeedUp(kind, v) {
  if (!(v > 0) || !isFinite(v)) return null;
  const e = Math.pow(10, Math.floor(Math.log10(v)) - 1);
  let t = Math.ceil(v / e - 1e-9) * e;
  const res = kind === "ttft" ? 1e-3 : 1e-4;
  t = Math.ceil(t / res - 1e-9) * res;
  if (t < v) t += res;
  return +t.toPrecision(12);
}

// pvAboveEdge is a target strictly above a histogram bucket's edge: the
// next value at two significant figures (5 s reads 5.1 s, 20 ms 21 ms),
// then up to the SLO bar's resolution. A statistic the histogram can only
// bracket may sit anywhere up to the edge, and a bucket of the window the
// histogram places at the edge reads at the edge: at the edge itself the
// target would read that bucket as meeting it by a hair, or, with a
// reading past the edge, as already missing it; one step above, the
// current fleet's buckets at the edge meet it.
function pvAboveEdge(kind, edge) {
  if (!(edge > 0) || !isFinite(edge)) return null;
  const e = Math.pow(10, Math.floor(Math.log10(edge)) - 1);
  return pvSeedUp(kind, (Math.floor(edge / e + 1e-9) + 1) * e);
}

// pvMeasuredSeed is the target the measured window gives kind at stat:
// the router's figure over the source's busiest UTC hour (inputs.measured),
// rounded up (pvSeedUp); a statistic its histogram brackets but cannot
// place is a bucket edge, not a measurement, and takes a target one step
// above the bucket's top (pvAboveEdge). from and to are the cycles it was
// measured over, within the window drawn (inputs.source): never the clock
// hour past the window's ends. Null, with why, where it measured none.
function pvMeasuredSeed(inputs, kind, stat) {
  const m = inputs && inputs.measured;
  if (!m) return {seed: null, why: "the source has no router histogram to measure it from"};
  const s = (m[kind] || []).find(x => x.statistic === stat);
  if (!s) return {seed: null, why: "the window measures no " + kind.toUpperCase() + " " + stat};
  const v = s.value != null ? s.value : s.bucket && s.bucket.hi != null && isFinite(s.bucket.hi) ? s.bucket.hi : null;
  if (v == null) return {seed: null, why: kind.toUpperCase() + " " + stat + " not measured" + (s.why ? " (" + s.why + ")" : "")};
  const span = measuredHourSpan(m, inputs && inputs.source);
  const bracket = s.value == null;
  return {seed: bracket ? pvAboveEdge(kind, v) : pvSeedUp(kind, v), measured: v, bracket,
    lo: bracket && s.bucket ? s.bucket.lo : null, from: span.from || null, to: span.to || null};
}

// PV_SLO_FROM are the words of where an objective came from.
const PV_SLO_FROM = {policy: "from the policy", server: "from the server (serve --ttft-target, --tpot-target)",
  measured: "from the measured window (the policy sets none)", page: "the page's default (the policy sets none and the window measured none)",
  loading: "the page's default, until the source loads", edited: "edited on the page"};

// pvSLOFromWords is where the SLO on screen came from, in words: one phrase
// where both objectives share it, else each's.
function pvSLOFromWords(src) {
  if (src.ttft === src.tpot) return PV_SLO_FROM[src.ttft];
  return "TTFT " + PV_SLO_FROM[src.ttft] + "; TPOT " + PV_SLO_FROM[src.tpot];
}

// pvSLO is the SLO a source starts from, objective by objective: its
// policy's, which always wins, or the server's (serve --ttft-target,
// --tpot-target; from "server"); else the window's measured figure at the
// page's statistic (PAGE_TTFT p90, PAGE_TPOT mean), rounded up
// (pvMeasuredSeed); else the page's default, and notes say why. With no
// inputs (the source still loading) it is the page's default. src says
// where each came from, from the same in words.
function pvSLO(inputs) {
  const p = (inputs && inputs.policy) || {};
  const src = {}, notes = [], out = {};
  for (const [kind, def, S, T] of [["ttft", PAGE_TTFT, "ttftStat", "ttftT"], ["tpot", PAGE_TPOT, "tpotStat", "tpotT"]]) {
    const pol = p[kind];
    if (pol) {
      out[S] = pol.statistic;
      out[T] = pol.seconds;
      src[kind] = pol.from === "server" ? "server" : "policy";
      continue;
    }
    out[S] = def.statistic;
    out[T] = def.seconds;
    if (!inputs) { src[kind] = "loading"; continue; }
    const m = pvMeasuredSeed(inputs, kind, def.statistic);
    if (m.seed != null) {
      out[T] = m.seed;
      src[kind] = "measured";
      const over = m.from ? " over " + m.from.slice(11, 16) + "–" + m.to.slice(11, 16) + " UTC" : "";
      notes.push(kind.toUpperCase() + " " + def.statistic + " target " + panelSec(m.seed) + ": " + (m.bracket ?
        "the router's histogram puts the " + def.statistic + over + " in its bucket " + (m.lo != null ? panelSec(m.lo) + " to " : "up to ") + panelSec(m.measured) +
        " (a bucket edge, not a measured value: the " + def.statistic + " is somewhere in that bucket); the target is set just above the edge, " +
        "at two significant figures (here " + panelSec(m.measured) + " becomes " + panelSec(m.seed) + ")" :
        "measured " + panelSec(m.measured) + over + ", rounded up") + "; the policy sets none");
    } else {
      src[kind] = "page";
      notes.push(kind.toUpperCase() + " " + def.statistic + " target " + panelSec(def.seconds) + " is the page's default, not the policy's: the policy sets none and " + m.why);
    }
  }
  return Object.assign(out, {src, notes, from: pvSLOFromWords(src)});
}

// pvBase is the request every view of the panel shares: the inputs, the
// policy's headroom and the SLO.
function pvBase(inputs, slo) {
  const p = (inputs && inputs.policy) || {};
  return {inputsId: inputs.inputsId, headroom: p.headroom || 0.85,
    slo: {ttft: {statistic: slo.ttftStat, target: slo.ttftT}, tpot: {statistic: slo.tpotStat, target: slo.tpotT}}};
}

// pvDayRequest is the Live window's day plan: the base at five-minute
// buckets, priced with the experimental models where the inputs were
// resolved with one, as the planner's page asks it. ctlSet, where given,
// asks for the controller replayed over the recording with that switch set
// (panelWantsReplay says when).
function pvDayRequest(inputs, slo, ctlSet) {
  const req = Object.assign(pvBase(inputs, slo), {step: PV_DAY_STEP});
  if ((inputs.ttftModel && inputs.ttftModel.model) || (inputs.tpotModel && inputs.tpotModel.model)) req.experimentalModels = true;
  if (ctlSet) req.controllerReplay = ctlSet;
  // Where the SLO came from, echoed on the answer's controllerReplay.sloSource.
  const from = slo && Object.keys(PV_SLO_FROM).find(k => PV_SLO_FROM[k] === slo.from);
  if (ctlSet && from) req.controllerReplaySLOSource = from;
  return req;
}

// PV_CHECK_WORDS name the prediction the latency cards and charts show at
// Serving: the check of the planner (POST /v1/backtest), not the plan
// over the whole window the grid and the replicas read.
const PV_CHECK_WORDS = {split: "the planner's check (fitted on the window's first half)", replay: "the planner's check (at the snapshot)"};

// pvBacktestRequest is the Live window's check of the planner: in replay
// mode the planner at the snapshot, predicting each step (replay.js); else
// the planner fitted on the first half, predicting the second.
function pvBacktestRequest(inputsId, replayed) {
  return replayed ? replayBacktestRequest(inputsId) : {inputsId, step: PV_DAY_STEP, split: "50%"};
}

// pvLivePoint is the live point (panelLastComplete): the latest complete
// bucket that served traffic and was sized, or null. The cards, the
// replica notes, the Why card, the candidate fleets and the What-if tab
// all read it, so no two of them show different buckets at once.
function pvLivePoint(live) {
  return panelLastComplete(live);
}

// pvAtWords names the live point's bucket in a few words, its five minutes
// in UTC ("18:20–18:25 UTC"), so each card says which bucket it reads.
function pvAtWords(at, live) {
  if (!at) return "";
  if (!isFinite(at.t) || !(live && live.step > 0)) return "the last complete bucket";
  const hhmm = t => new Date(t * 1000).toISOString().slice(11, 16);
  return hhmm(at.t) + "–" + hhmm(at.t + live.step) + " UTC";
}

// pvClock is t as HH:MM UTC, and how long before the window's end.
function pvClock(t, t1, step) {
  const hhmm = new Date(t * 1000).toISOString().slice(11, 16);
  const ago = Math.max(0, Math.round((t1 - step - t) / 60));
  if (ago === 0) return hhmm + " (now)";
  return hhmm + " (−" + (ago >= 60 ? Math.floor(ago / 60) + "h " : "") + (ago % 60) + "m)";
}

// pvTicks are a window's time labels: count of them, the first the
// window's length before its end, the last "now".
function pvTicks(t0, t1, count) {
  const hrs = (t1 - t0) / 3600, out = [];
  for (let i = 0; i < count; i++) {
    const left = hrs * (1 - i / (count - 1));
    out.push(i === count - 1 ? "now" : "−" + (Number.isInteger(+left.toFixed(1)) ? left.toFixed(0) : left.toFixed(1)) + "h");
  }
  return out;
}

// pvRuns are the unbroken runs of points [x, y] with a value.
function pvRuns(pts) {
  const runs = [];
  let cur = [];
  for (const p of pts) {
    if (p[1] == null || !isFinite(p[1])) {
      if (cur.length) runs.push(cur);
      cur = [];
      continue;
    }
    cur.push(p);
  }
  if (cur.length) runs.push(cur);
  return runs;
}

// pvPath is a path through runs of points, broken between them.
function pvPath(runs) {
  return runs.map(r => r.map((p, i) => (i ? "L" : "M") + p[0].toFixed(1) + "," + p[1].toFixed(2)).join("")).join("");
}

// pvTrafficChart is one Live traffic chart: the quantity's series over the
// window as a line over a filled area, the y range it spans, and its value
// at the row the crosshair is on (the latest where none).
function pvTrafficChart(live, spec, row) {
  const d = pvDef(spec.key);
  const vals = live.traffic.map(r => r[spec.key]).filter(v => v != null && isFinite(v));
  const out = {key: spec.key, label: d.label, unit: d.unit, source: spec.source, field: spec.field, has: vals.length > 0, line: "", area: "", ymax: "", ymin: ""};
  const at = row || pvLivePoint(live) || live.traffic[live.traffic.length - 1];
  const v = at ? at[spec.key] : null;
  out.value = v != null && isFinite(v) ? d.fmt(v) : "-";
  if (!out.has) return out;
  let lo = Math.min(...vals), hi = Math.max(...vals);
  const pad = (hi - lo) * 0.08 || Math.max(Math.abs(hi) * 0.08, 1e-3);
  lo -= pad;
  hi += pad;
  const X = t => (t - live.t0) / Math.max(live.t1 - live.t0, 1) * 1000;
  const Y = x => 6 + (1 - (x - lo) / (hi - lo)) * 88;
  const runs = pvRuns(live.traffic.map(r => [X(r.t), r[spec.key] != null && isFinite(r[spec.key]) ? Y(r[spec.key]) : null]));
  out.line = pvPath(runs);
  out.area = runs.map(r => "M" + r[0][0].toFixed(1) + ",100" + r.map(p => "L" + p[0].toFixed(1) + "," + p[1].toFixed(2)).join("") +
    "L" + r[r.length - 1][0].toFixed(1) + ",100Z").join("");
  out.ymax = d.fmt(hi - pad);
  out.ymin = d.fmt(lo + pad);
  out.yOf = x => Y(x);
  out.aria = d.label + " over the window, " + d.fmt(vals[0]) + " to " + d.fmt(vals[vals.length - 1]) + " " + d.unit;
  return out;
}

// pvTrafficHTML is a traffic chart's markup. The crosshair and the dot are
// placed by the page (pvShowCross), as styles the policy allows set by
// script.
function pvTrafficHTML(c, ticks) {
  const box = c.has ?
    `<svg viewBox="0 0 1000 100" preserveAspectRatio="none" role="img" aria-label="${esc(c.aria)}">` +
      `<line class="gl" x1="0" y1="6" x2="1000" y2="6" vector-effect="non-scaling-stroke"/>` +
      `<line class="gl" x1="0" y1="50" x2="1000" y2="50" vector-effect="non-scaling-stroke"/>` +
      `<line class="gl" x1="0" y1="94" x2="1000" y2="94" vector-effect="non-scaling-stroke"/>` +
      `<path class="area" d="${c.area}"/><path class="ser" d="${c.line}" vector-effect="non-scaling-stroke"/></svg>` +
      `<div class="ty top">${esc(c.ymax)}</div><div class="ty bot">${esc(c.ymin)}</div>` :
    `<div class="tna">${esc(PANEL_NOT_ON_SOURCE)}</div>`;
  return `<div class="tcell" data-key="${esc(c.key)}"><div class="thead"><div><div class="tlabel">${esc(c.label)} <span class="muted">${esc(c.unit)}</span></div>` +
    pvSrcHTML(c) + `</div><div class="tval" data-val="${esc(c.key)}">${esc(c.value)}</div></div>` +
    `<div class="tbox" data-tbox="${esc(c.key)}">${box}<div class="tcross"></div><div class="tdot"></div></div>` +
    `<div class="tticks">${ticks.map(t => `<span>${esc(t)}</span>`).join("")}</div></div>`;
}

// pvReadout is the readout over the traffic charts: the time, and each of
// the mode's quantities there.
function pvReadout(live, mode, row, hovering) {
  if (!row) return {at: "No bucket of the window served traffic.", items: []};
  return {at: (hovering ? "At " : "Now ") + pvClock(row.t, live.t1, live.step) + ":",
    items: PV_TRAFFIC[mode].map(s => { const d = pvDef(s.key); return {sym: d.sym, val: row[s.key] != null && isFinite(row[s.key]) ? d.fmt(row[s.key]) : "-", unit: d.unit}; })};
}

// pvNiceUp rounds v up to 1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6 or 8 times a power
// of ten.
function pvNiceUp(v) {
  if (!(v > 0)) return 1;
  const e = Math.pow(10, Math.floor(Math.log10(v))), ms = [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10];
  for (const m of ms) if (m * e >= v * (1 - 1e-12)) return m * e;
  return 10 * e;
}

// pvFigValue is a figure's value, or its fallback estimate's, or null.
function pvFigValue(f) {
  if (!f) return null;
  if (f.value != null) return f.value;
  return f.estimate && f.estimate.value != null ? f.estimate.value : null;
}

// pvTargetText is a target as the slider's thumb writes it: a TTFT as
// every other TTFT on the page (panelSec: "4.10 s", never "4101 ms"), a
// TPOT in ms to 0.1 ms (PAGE-AUDIT-9q dev 11).
function pvTargetText(kind, T) {
  return kind === "ttft" ? panelSec(T) : (Math.round(T * 10000) / 10) + " ms";
}

// pvRoundTarget snaps a dragged target: 10 ms for TTFT, 1 ms for TPOT.
function pvRoundTarget(kind, v) {
  return kind === "ttft" ? Math.max(0.01, Math.round(v * 100) / 100) : Math.max(0.001, Math.round(v * 1000) / 1000);
}

// pvThumb is the target slider beside a chart's y axis: the dashed target
// line, the track and the thumb, on the chart's y scale (py1 is 0, py0 is
// yMax), so the thumb sits on the line. Every part carries data-drag, which
// the page wires (pvWireDrag).
function pvThumb(kind, stat, T, yMax, py0, py1, x0, x1, trackX) {
  const y = py1 - Math.min(T, yMax) / yMax * (py1 - py0);
  const text = pvTargetText(kind, T);
  return `<line class="track" x1="${trackX}" y1="${py0}" x2="${trackX}" y2="${py1}"/>` +
    `<rect class="trackhit" data-drag="${kind}" x="${trackX - 18}" y="${py0 - 4}" width="36" height="${py1 - py0 + 8}"/>` +
    `<line class="thumbline" x1="-10" y1="${y.toFixed(2)}" x2="${x0}" y2="${y.toFixed(2)}"/>` +
    `<line class="tgt" x1="${x0}" y1="${y.toFixed(2)}" x2="${x1}" y2="${y.toFixed(2)}"/>` +
    `<line class="tgthit" data-drag="${kind}" x1="${x0}" y1="${y.toFixed(2)}" x2="${x1}" y2="${y.toFixed(2)}"/>` +
    `<g class="thumb" data-drag="${kind}" role="slider" tabindex="0" aria-orientation="vertical" aria-label="${esc(kind.toUpperCase() + " " + stat + " target, ms")}" ` +
    `aria-valuemin="0" aria-valuemax="${kind === "ttft" ? Math.round(yMax * 1000) : Math.round(yMax * 10000) / 10}" aria-valuenow="${kind === "ttft" ? Math.round(T * 1000) : Math.round(T * 10000) / 10}" aria-valuetext="${esc(text)}">` +
    `<rect x="${trackX - 30}" y="${(y - 14).toFixed(2)}" width="100" height="28" rx="5"/>` +
    `<text x="${trackX + 20}" y="${(y + 6).toFixed(2)}" text-anchor="middle">${esc(text)}</text></g>`;
}

// pvOverloaded is the steps of the window where the planner gave no
// figure of a kind because it calls the fleet overloaded there.
function pvOverloaded(live, kind) {
  const out = [];
  for (const r of live.latency) {
    if (r.excluded) continue;
    const any = Object.values(r[kind]).some(p => p.predicted && p.predicted.refused && p.predicted.refused.reason === "Saturated");
    if (any) out.push(r.t);
  }
  return out;
}

// PV_LAT is the Live latency chart's frame: the viewBox and the plot.
const PV_LAT = {vb: "-68 0 708 220", vbX: -68, vbW: 708, vbH: 220, x0: 40, x1: 630, py0: 20, py1: 170, track: -38};

// pvStepPath is a path through a line's points held over each bucket,
// [t, t + step): a count holds for its bucket, and a bucket alone still
// draws. It breaks where a point is null.
function pvStepPath(pts, X, Y, step) {
  let d = "", open = false;
  for (const [t, v] of pts) {
    if (v == null || !isFinite(v)) { open = false; continue; }
    const y = Y(v).toFixed(1);
    d += (open ? "L" : "M") + X(t).toFixed(1) + "," + y + "L" + X(t + step).toFixed(1) + "," + y;
    open = true;
  }
  return d;
}

// pvBandPath is the shaded band of a line's [t, lo, hi] points, one closed
// shape per run.
function pvBandPath(pts, X, Y) {
  let d = "", run = [];
  const flush = () => {
    if (run.length) {
      d += "M" + run.map(p => X(p[0]).toFixed(1) + "," + Y(p[2]).toFixed(1)).join("L") + "L" +
        run.slice().reverse().map(p => X(p[0]).toFixed(1) + "," + Y(p[1]).toFixed(1)).join("L") + "Z";
    }
    run = [];
  };
  for (const p of pts) {
    if (p[1] == null) flush();
    else run.push(p);
  }
  flush();
  return d;
}

// PV_BUCKET_LINES are the lines drawn per day-plan bucket, held over it;
// the others are drawn through the backtest's steps.
const PV_BUCKET_LINES = ["atPlanned", "atNeeded", "controllerLat"];

// pvChips is a chart's legend: one toggle per line it offers, pressed where
// the line shows (on, or auto: shown where it says something).
function pvChips(live, chart, state, sourceKind, extra) {
  return `<div class="legend chips" role="group" aria-label="lines">` + panelLinesOffered(live, chart).map(l => {
    const st = state[l.key];
    return `<button type="button" class="lchip${st === "off" ? " off" : ""}" data-line="${l.key}" aria-pressed="${st !== "off"}"` +
      (st === "auto" ? ` title="shown where Needed is above Planned"` : "") + `><span class="sw ${l.cls}"></span> ${esc(panelLineLabel(l.key, live, sourceKind))}` +
      (st === "auto" ? ` <i class="auto">auto</i>` : "") + `</button>`;
  }).join("") + (extra || "") + `</div>`;
}

// pvLatChart is one Live latency chart at the SLO's statistic: the lines
// panelLatLines draws under state (measured, the planner's prediction at
// Serving and, where the counts differ, at Planned and at Needed, its band,
// the controller's own prediction), the target as a line with its slider,
// and the steps the planner calls overloaded marked along the top. at holds
// the plans at each bucket's counts. The y scale holds the target (1.25x
// it) unless a drag froze it (yFrozen). It returns the markup and what the
// chart says now: the verdict, the latest measured and predicted.
function pvLatChart(live, kind, slo, ctx, yFrozen, state, at) {
  const stat = kind === "ttft" ? slo.ttftStat : slo.tpotStat, T = kind === "ttft" ? slo.ttftT : slo.tpotT;
  const s = PANEL_STATS.includes(stat) ? stat : "p90";
  const name = kind.toUpperCase();
  const lines = panelLatLines(live, kind, s, state, at);
  const yMax = yFrozen && T <= yFrozen ? yFrozen : pvLatYMax(lines, T);
  const F = PV_LAT;
  const X = t => F.x0 + (Math.min(Math.max(t, live.t0), live.t1) - live.t0) / Math.max(live.t1 - live.t0, 1) * (F.x1 - F.x0);
  const Y = v => F.py1 - Math.min(v, yMax) / yMax * (F.py1 - F.py0);
  // A value over the scale is no line along the top edge: the line breaks
  // there and a mark on the edge says it is off scale, with its value.
  const off = [];
  const clip = l => l.key === "band" ? l : Object.assign({}, l, {pts: l.pts.map(p => {
    if (p[1] != null && isFinite(p[1]) && p[1] > yMax) { off.push({t: p[0], v: p[1], key: l.key}); return [p[0], null]; }
    return p;
  })});
  const drawn = lines.map(clip);
  const fTick = v => kind === "ttft" ? String(Math.round(v * 100) / 100) + " s" : String(Math.round(v * 10000) / 10) + " ms";
  let g = "";
  for (const f of [1 / 3, 2 / 3, 1]) {
    const y = F.py1 - f * (F.py1 - F.py0);
    g += `<line class="gl" x1="${F.x0}" y1="${y.toFixed(1)}" x2="${F.x1}" y2="${y.toFixed(1)}"/>` +
      `<text class="ax" x="${F.x0 - 6}" y="${(y + 3).toFixed(1)}" text-anchor="end">${esc(fTick(yMax * f))}</text>`;
  }
  g += `<line class="gl0" x1="${F.x0}" y1="${F.py1}" x2="${F.x1}" y2="${F.py1}"/><text class="ax" x="${F.x0 - 6}" y="${F.py1 + 3}" text-anchor="end">0</text>`;
  const ticks = pvTicks(live.t0, live.t1, 3);
  g += `<text class="ax" x="${F.x0}" y="190">${esc(ticks[0])}</text><text class="ax" x="${(F.x0 + F.x1) / 2}" y="190" text-anchor="middle">${esc(ticks[1])}</text>` +
    `<text class="ax" x="${F.x1}" y="190" text-anchor="end">${esc(ticks[2])}</text>`;
  const over = pvOverloaded(live, kind);
  for (const t of over) {
    const x = X(t), w = Math.max(2, X(t + live.step) - x);
    g += `<rect class="ovl" data-overloaded="${kind}" x="${x.toFixed(1)}" y="${F.py0 - 10}" width="${w.toFixed(1)}" height="5"><title>no figure: the planner calls the fleet overloaded here</title></rect>`;
  }
  if (state.target !== "off") g += pvThumb(kind, s, T, yMax, F.py0, F.py1, F.x0, F.x1, F.track);
  const band = drawn.find(l => l.key === "band");
  if (band) g += `<path class="${band.cls}" data-series="${kind}-band" d="${pvBandPath(band.pts, X, Y)}"/>`;
  for (const l of drawn) {
    if (l.key === "band") continue;
    const d = PV_BUCKET_LINES.includes(l.key) ? pvStepPath(l.pts, X, Y, live.step) :
      pvPath(pvRuns(l.pts.map(p => [X(p[0]), p[1] != null && isFinite(p[1]) ? Y(p[1]) : null])));
    g += `<path class="${l.cls}" data-series="${kind}-${l.key}" d="${d}"/>`;
  }
  for (const o of off) {
    const x = X(o.t + (PV_BUCKET_LINES.includes(o.key) ? live.step / 2 : 0));
    g += `<path class="offscale" data-offscale="${kind}-${o.key}" d="M${(x - 5).toFixed(1)},${F.py0 + 7}L${x.toFixed(1)},${F.py0 - 1}L${(x + 5).toFixed(1)},${F.py0 + 7}Z">` +
      `<title>${esc(panelLine(o.key).label + ": " + panelSec(o.v) + ", off this scale")}</title></path>`;
  }
  g += `<line class="xcross pcross" x1="0" x2="0" y1="${F.py0}" y2="${F.py1}" visibility="hidden"/>`;
  // now is what was measured at the latest step the router read; pred is
  // the planner's figure at Serving at the live point (POST /v1/plan, the
  // fit of Planned and Needed), never the check's.
  const now = panelLatencyNow(live, kind, s, ctx);
  const pred = panelPredictedNow(live, at, kind, ctx, s);
  // The share over the target counts the steps the check judged: a warm-up
  // or scaling step it excluded is no step of the check, as in
  // panelLatencyNow.
  const judged = live.latency.filter(r => !r.excluded).map(r => r[kind][s] ? r[kind][s].measured : null).filter(v => v != null && isFinite(v));
  const overT = judged.filter(v => v > T).length;
  // A step the check judged with no measured figure at this statistic (a
  // p90 the histogram cannot resolve) is not "no step judged": the note
  // under the chart shows the check's figure there (PAGE-AUDIT-9q dev 6).
  let verdict = now ? "the router measured no " + s + " at the check's last judged step" : "the check of the planner has not judged a step", tone = "";
  if (now && now.measured != null) {
    const ok = now.measured <= T;
    tone = ok ? "good" : "bad";
    verdict = (ok ? "meets" : "misses") + " the target now (measured " + panelSec(now.measured) + (ok ? " ≤ " : " > ") + panelSec(T) + ") · over it " +
      Math.round(overT / Math.max(1, judged.length) * 100) + " % of the " + judged.length + " steps checked";
  }
  if (pred && pred.prov && pred.prov.value != null) verdict += " · predicted at Serving " + panelSec(pred.prov.value);
  const aria = name + " " + s + ": " + lines.map(l => panelLine(l.key).label).join(", ") + "; target " + panelSec(T);
  const markup = `<svg class="chart" viewBox="${F.vb}" data-chart="lat" data-kind="${kind}" data-ymax="${yMax}" role="img" aria-label="${esc(aria)}"><title>${esc(aria)}</title>${g}</svg>`;
  return {markup, verdict, tone, now, pred, stat: s, overloaded: over.length, yMax, lines, offScale: off.length};
}

// pvLatYMax is a latency chart's y scale: the target with room above it
// (1.25x), and the lines drawn, but no higher than the larger of 1.5x the
// highest measured value and 3x the target. A wide band or a prediction
// far off the measured one is not what sets the scale: what is over it is
// marked off scale (pvLatChart).
function pvLatYMax(lines, T) {
  const top = key => {
    let m = 0;
    for (const l of lines) if (key(l.key)) for (const p of l.pts) for (const v of p.slice(1)) if (v != null && isFinite(v) && v > m) m = v;
    return m;
  };
  const all = top(k => k !== "band"), measured = top(k => k === "measured");
  const cap = Math.max(measured * 1.5, T * 3);
  return pvNiceUp(Math.max(T * 1.25, Math.min(all * 1.1, cap)));
}

// pvRepChart is one role's replicas over the window: the lines
// panelRepLines draws under state (Serving, Planned, Needed, the planner's
// figure), the gap between Serving and Planned shaded, short or to spare,
// and where Needed and Planned differ a marker naming why. The note under
// it says where the latest bucket stands.
function pvRepChart(live, role, state, sourceKind) {
  const lines = panelRepLines(live, role, state);
  const all = [];
  for (const l of lines) for (const p of l.pts) if (p[1] != null) all.push(p[1]);
  const rMax = Math.max(6, all.length ? Math.max(...all) + 1 : 0);
  const X = t => 40 + (Math.min(Math.max(t, live.t0), live.t1) - live.t0) / Math.max(live.t1 - live.t0, 1) * 590;
  const Y = v => 170 - v / rMax * 150;
  const rStep = rMax > 24 ? 8 : rMax > 12 ? 4 : 2;
  let g = "";
  for (let t = 0; t <= rMax; t += rStep) {
    g += `<line class="gl" x1="40" y1="${Y(t).toFixed(1)}" x2="630" y2="${Y(t).toFixed(1)}"/><text class="ax" x="30" y="${(Y(t) + 3).toFixed(1)}" text-anchor="end">${t}</text>`;
  }
  const ticks = pvTicks(live.t0, live.t1, 3);
  g += `<text class="ax" x="40" y="190">${esc(ticks[0])}</text><text class="ax" x="335" y="190" text-anchor="middle">${esc(ticks[1])}</text><text class="ax" x="630" y="190" text-anchor="end">${esc(ticks[2])}</text>`;
  // The replayed controller's warm-up, shaded behind every line: its first
  // cycles start with no learned state.
  for (const w of panelWarmUps(live)) {
    const x0 = X(w.t0), x1 = X(w.t1);
    g += `<g class="warmup" data-warmup="${role}"><rect x="${x0.toFixed(1)}" y="20" width="${Math.max(1, x1 - x0).toFixed(1)}" height="150"/>` +
      `<text x="${(x0 + 3).toFixed(1)}" y="30">warm-up</text><title>${esc(PANEL_WARMUP_NOTE)}</title></g>`;
  }
  if (state.running !== "off" && state.planned !== "off") {
    for (const sh of panelRepShade(live, role)) {
      const x = X(sh.t), w = Math.max(1, X(sh.t + live.step) - x);
      g += `<rect class="shade-${sh.kind}" data-shade="${role}-${sh.kind}" x="${x.toFixed(1)}" y="${Y(sh.hi).toFixed(1)}" width="${w.toFixed(1)}" height="${(Y(sh.lo) - Y(sh.hi)).toFixed(1)}"><title>${esc(panelShadeText(sh))}</title></rect>`;
    }
  }
  for (const l of lines) g += `<path class="${l.cls}" data-series="${role}-${l.key}" d="${pvStepPath(l.pts, X, Y, live.step)}"/>`;
  // Where the controller's count (the replay at the default policy, else
  // Planned where it is the controller's) misses the SLO at the planner's
  // price, a mark on its line says so.
  const missKey = live.advisory ? "ctlReplay" : live.controller ? "planned" : "";
  const missLine = lines.find(l => l.key === missKey);
  if (missLine) {
    for (const r of live.traffic) {
      const words = panelCountMissWords(live, r, pv.at, pv.slo), v = panelCounts(r[missKey], role);
      if (!words || v == null) continue;
      g += `<circle class="slomiss" data-slomiss="${role}" cx="${X(r.t + live.step / 2).toFixed(1)}" cy="${Y(v).toFixed(1)}" r="3"><title>${esc(words)}</title></circle>`;
    }
  }
  for (const m of panelRepMarks(live, role)) {
    const x0 = X(m.t0), x1 = X(m.t1);
    g += `<g class="mark" data-mark="${role}"><line x1="${x0.toFixed(1)}" x2="${x1.toFixed(1)}" y1="14" y2="14"/>` +
      `<text x="${((x0 + x1) / 2).toFixed(1)}" y="11" text-anchor="middle">${esc(m.cause)}</text><title>${esc("Needed is not Planned here: " + m.cause)}</title></g>`;
  }
  g += `<line class="xcross pcross" x1="0" x2="0" y1="20" y2="170" visibility="hidden"/>`;
  const name = role[0].toUpperCase() + role.slice(1);
  const aria = name + " replicas: " + lines.map(l => panelLineLabel(l.key, live, sourceKind)).join(", ") + ", over the window";
  return {markup: `<svg class="chart" viewBox="0 0 640 220" data-chart="rep" data-role="${role}" role="img" aria-label="${esc(aria)}">${g}</svg>`, note: pvRepNote(live, role)};
}

// pvCycleStep is the cycle the rows are spaced at: the median gap between
// one cycle and the next, in seconds; 30 with fewer than two.
function pvCycleStep(rows) {
  const gaps = [];
  for (let i = 1; i < rows.length; i++) if (rows[i].t > rows[i - 1].t) gaps.push(rows[i].t - rows[i - 1].t);
  gaps.sort((a, b) => a - b);
  return gaps.length ? gaps[Math.floor(gaps.length / 2)] : 30;
}

// pvCycleChart is one role's replayed controller cycle by cycle: what it
// recommended at each cycle as a step line, the running count as the
// reference, and the warm-up shaded; each cycle that moved the count
// carries its time, counts and reasons on hover.
function pvCycleChart(live, role, rows) {
  const vals = [];
  for (const r of rows) for (const v of [r.rec, r.run]) if (v != null) vals.push(v);
  const rMax = Math.max(6, vals.length ? Math.max(...vals) + 1 : 0);
  const t0 = Math.min(live.t0, rows.length ? rows[0].t : live.t0), t1 = Math.max(live.t1, rows.length ? rows[rows.length - 1].t : live.t1);
  const X = t => 40 + (Math.min(Math.max(t, t0), t1) - t0) / Math.max(t1 - t0, 1) * 590;
  const Y = v => 170 - v / rMax * 150;
  const rStep = rMax > 24 ? 8 : rMax > 12 ? 4 : 2;
  let g = "";
  for (let v = 0; v <= rMax; v += rStep) {
    g += `<line class="gl" x1="40" y1="${Y(v).toFixed(1)}" x2="630" y2="${Y(v).toFixed(1)}"/><text class="ax" x="30" y="${(Y(v) + 3).toFixed(1)}" text-anchor="end">${v}</text>`;
  }
  const ticks = pvTicks(t0, t1, 3);
  g += `<text class="ax" x="40" y="190">${esc(ticks[0])}</text><text class="ax" x="335" y="190" text-anchor="middle">${esc(ticks[1])}</text><text class="ax" x="630" y="190" text-anchor="end">${esc(ticks[2])}</text>`;
  const step = pvCycleStep(rows);
  const warm = rows.filter(r => r.warmUp);
  if (warm.length) {
    const x0 = X(warm[0].t), x1 = X(warm[warm.length - 1].t + step);
    g += `<g class="warmup" data-warmup="cyc-${role}"><rect x="${x0.toFixed(1)}" y="20" width="${Math.max(1, x1 - x0).toFixed(1)}" height="150"/>` +
      `<text x="${(x0 + 3).toFixed(1)}" y="30">warm-up</text><title>${esc(PANEL_WARMUP_NOTE)}</title></g>`;
  }
  g += `<path class="ln-running" data-series="cyc-${role}-running" d="${pvStepPath(rows.map(r => [r.t, r.run]), X, Y, step)}"/>`;
  g += `<path class="ln-rec" data-series="cyc-${role}-recommended" d="${pvStepPath(rows.map(r => [r.t, r.rec]), X, Y, step)}"/>`;
  const hhmmss = t => new Date(t * 1000).toISOString().slice(11, 19);
  for (let i = 1; i < rows.length; i++) {
    const a = rows[i - 1], b = rows[i];
    if (a.rec == null || b.rec == null || a.rec === b.rec) continue;
    const tip = hhmmss(b.t) + " UTC, cycle " + b.cycle + ": recommended " + a.rec + " → " + b.rec +
      (b.needed != null ? " (asked " + b.needed + ")" : "") + (b.run != null ? ", running " + b.run : "") + (b.why.length ? " · " + b.why.join(", ") : "");
    g += `<circle class="cycmove" data-move="${role}" cx="${X(b.t).toFixed(1)}" cy="${Y(b.rec).toFixed(1)}" r="2.5"><title>${esc(tip)}</title></circle>`;
  }
  const name = role[0].toUpperCase() + role.slice(1);
  const aria = name + " replicas, cycle by cycle: recommended against running, " + panelPassiveLabel(live);
  return `<svg class="chart" viewBox="0 0 640 220" data-chart="cyc" data-role="${role}" role="img" aria-label="${esc(aria)}"><title>${esc(aria)}</title>${g}</svg>`;
}

// pvRenderCycles draws, per role, the replayed controller's recommendation
// cycle by cycle (dayplan controllerCycles[]) beside the running count, with
// its summary; hidden where the day plan has no cycles (no replay ran, or
// the source carries the controller's own figures).
function pvRenderCycles(live, hasPrefill) {
  const any = !!(pv.day && pv.day.controllerCycles && pv.day.controllerCycles.length);
  el("pvcycles").hidden = !any;
  if (!any) return;
  for (const role of ["prefill", "decode"]) {
    const box = el("pvcyc-" + role);
    box.hidden = role === "prefill" && !hasPrefill;
    if (box.hidden) continue;
    const rows = panelCycleRows(pv.day, role), sum = panelCycleSummary(rows);
    box.innerHTML = `<div class="lathead"><h2>${role[0].toUpperCase() + role.slice(1)} replicas, cycle by cycle</h2></div>` +
      `<div class="legend chips"><span class="psv">${esc(panelPassiveLabel(live))}</span><span><span class="sw ln-rec"></span> recommended</span><span><span class="sw ln-running"></span> running</span></div>` +
      `<div class="pvplot">` + pvCycleChart(live, role, rows) + `</div>` +
      `<div class="verdict" data-cycles="${role}">${esc(panelCycleText(sum))}</div>` +
      `<div class="chartnote">Each dot is one controller cycle's recommended count; the replica charts above draw each bucket's median. Hover a dot for the cycle's counts and reasons.</div>`;
  }
}

// pvRepNote is where a role stands at the live point (pvLivePoint), the
// bucket the cards read, and says which bucket that is: short or to spare,
// and why Needed is not Planned where it is not. Only where no bucket
// served traffic is it the latest bucket with Serving and Planned.
function pvRepNote(live, role) {
  const at = pvLivePoint(live);
  if (at) {
    const run = panelCounts(at.running, role), plan = panelCounts(at.planned, role), need = panelCounts(at.needed, role);
    const when = "At " + pvAtWords(at, live) + ": ";
    if (run == null) return when + "no running count for " + role;
    if (plan == null) return when + "Serving " + run + "; " + (live.controller ? "the controller has no figure for this bucket yet" : "the planner did not size this bucket");
    const gap = run === plan ? "Serving = Planned" : panelShadeText({kind: plan > run ? "short" : "spare", n: Math.abs(plan - run)});
    const cut = live.controller && need != null && need !== plan ? ` · Needed ${need}, ${panelCause(at, role)}` : "";
    return `${when}Serving ${run}, Planned ${plan}: ${gap}${cut}`;
  }
  for (let i = live.traffic.length - 1; i >= 0; i--) {
    const r = live.traffic[i];
    const run = panelCounts(r.running, role), plan = panelCounts(r.planned, role), need = panelCounts(r.needed, role);
    if (run == null || plan == null) continue;
    const gap = run === plan ? "Serving = Planned" : panelShadeText({kind: plan > run ? "short" : "spare", n: Math.abs(plan - run)});
    const cut = live.controller && need != null && need !== plan ? ` · Needed ${need}, ${panelCause(r, role)}` : "";
    return `Serving ${run}, Planned ${plan}: ${gap}${cut}`;
  }
  return live.controller ? "no bucket of the window has the controller's figure" : "no bucket of the window was sized";
}

// pvKpis are the Live tab's cards: the rate, each latency measured now
// with the planner's prediction and its chip, each role provided and
// suggested, and the headroom of the fleet provided at the SLO, read off
// the provided fleet's plan in the candidate grid.
function pvKpis(live, slo, ctx, grid, hasPrefill, atFigs) {
  const at = pvLivePoint(live);
  const cards = [];
  const when = at ? " · " + pvAtWords(at, live) : "";
  cards.push({label: "Request rate", value: at ? panelNum(at.lambda, "r/s") : "-", unit: "r/s", note: "measured" + (at ? ", " + pvAtWords(at, live) : "")});
  for (const kind of ["ttft", "tpot"]) {
    const stat = kind === "ttft" ? slo.ttftStat : slo.tpotStat, T = kind === "ttft" ? slo.ttftT : slo.tpotT;
    const s = PANEL_STATS.includes(stat) ? stat : "p90";
    const now = panelLatencyNow(live, kind, s, ctx);
    if (!now || now.measured == null) {
      // With no check of the planner, the day plan's own reading of the
      // router's TTFT at the live point stands in; TPOT has none.
      const dm = kind === "ttft" && at && at.measuredTTFT != null ? at.measuredTTFT : null;
      if (dm != null) {
        const sec = panelSec(dm).split(" ");
        cards.push({label: "TTFT " + s + " · measured", value: sec[0], unit: sec[1] || "", tone: dm <= T ? "good" : "bad",
          note: (dm <= T ? "meets" : "misses") + " target " + panelSec(T) + " · the router's reading in the day plan" +
            (live.checkFailed ? "; the check of the planner could not run, so nothing predicted" : "")});
        continue;
      }
      cards.push({label: kind.toUpperCase() + " " + s, value: "-", unit: "",
        note: live.checkFailed ? "measured: the check of the planner could not run" : "measured: the check of the planner has not judged a step"});
      continue;
    }
    const ok = now.measured <= T;
    const sec = panelSec(now.measured).split(" ");
    // The prediction beside it is the plan at Serving at the live point, at
    // the measured load; the one at the rate Planned and Needed are priced
    // at follows, for the count comparison. Each names its rate. The check
    // of the planner is fitted on part of the window and is its own line.
    const pred = panelPredictedNow(live, atFigs, kind, ctx, s, "atMeasured");
    const cmp = panelPredictedNow(live, atFigs, kind, ctx, s, "running");
    let predHTML = pred && pred.prov ? `predicted at Serving${esc(pvPredRateWords(pred))} ${panelFigureHTML(pred.prov)}` :
      pred ? "predicted at Serving: pricing the plan at the running count" : "predicted at Serving: no running count at the live point";
    if (cmp && cmp.prov && !(pred && pred.prov && pred.rate === cmp.rate)) predHTML += ` · at Serving${esc(pvPredRateWords(cmp))}, as Planned and Needed are priced: ${panelFigureHTML(cmp.prov)}`;
    cards.push({label: kind.toUpperCase() + " " + s + " · measured", value: sec[0], unit: sec[1] || "", tone: ok ? "good" : "bad",
      noteHTML: `${ok ? "meets" : "misses"} target ${esc(panelSec(T))} · ${predHTML}`});
  }
  for (const role of hasPrefill ? ["prefill", "decode"] : ["decode"]) {
    const has = at ? panelCounts(at.provided, role) : null, wants = at ? panelCounts(at.suggested, role) : null;
    cards.push({label: role[0].toUpperCase() + role.slice(1) + " replicas", value: has == null ? "-" : String(has),
      after: "→ " + (wants == null ? "none" : (at.suggested.atLeast ? "≥ " : "") + wants),
      // Nothing plans on a source with no controller: the arrow is to the
      // planner's need there, never "planned" (PAGE-AUDIT-9q dev 2).
      note: pvServingWords(at, role) + (live.controller ? "running → planned" : "serving → needed at your SLO") + when + " · " + panelControllerSource(live, pvSourceKind()) +
        (role === "decode" && panelTPOTFloorWords(at) ? " · planner's decode: " + panelTPOTFloorWords(at) : "") + pvCtlCardWords(live, at, role, atFigs, slo)});
  }
  const prow = grid && grid.rows ? grid.rows.find(r => r.cand.labels.includes("provided") && r.plan) : null;
  if (prow && at) {
    const lim = prow.plan.limits.fleet, L = panelLimit(lim, prow.plan.limits);
    const none = pvNoHeadroom(prow.plan, L);
    // Over the rate the grid priced the fleet at: the rate the day plan
    // sized the live point's bucket for, as Needed was sized.
    const rate = grid.rate > 0 ? grid.rate : at.lambda;
    const rateWords = panelPricedRateWords(rate, grid.rate > 0 ? grid.rateFrom : "mean", at.lambda);
    const context = pvHeadroomContext(at, grid, rate, hasPrefill);
    if (panelSaturatedAt(prow.plan, rate)) {
      cards.push({label: "Headroom", value: "saturated", unit: "", tone: "bad",
        note: "the fleet serving is saturated at " + rateWords + ": decode cannot keep up, so no TPOT holds there" + context.after});
    } else if (panelPastMeasuredAt(prow.plan, rate)) {
      cards.push({label: "Headroom", value: "past the measured range", unit: "", tone: "bad",
        note: "the fleet serving at " + rateWords + " is " + PANEL_PAST_MEASURED_WORDS + context.after});
    } else if (none) {
      cards.push({label: "Headroom", value: "no figure", unit: "", note: none + context.after});
    } else if (L.value != null) {
      const head = (L.value / rate - 1) * 100;
      cards.push({label: "Headroom", value: (L.rel ? L.rel + " " : "") + (head >= 0 ? "+" : "") + head.toFixed(0), unit: "%", tone: head >= 0 ? "" : "bad",
        note: (head < 0 ? context.short : "") + "serves up to " + panelLimitWords(L) + " at the SLO, " + panelLimitBinding(lim, L) + " · over " +
          rateWords + (L.fallback ? " · " + L.note : "") + context.after});
    } else {
      cards.push({label: "Headroom", value: "no figure", unit: "", note: L.note});
    }
  } else {
    cards.push({label: "Headroom", value: "-", unit: "", note: grid ? "the provided fleet was not priced" : "pricing the provided fleet"});
  }
  return cards;
}

// pvCtlCardWords is what a replicas card adds of the controller at the
// live point at: where it ran at the default policy (live.advisory), its
// count, said as not sized to the SLO; and where its count (that one, or
// Planned where it is the controller's) misses the SLO at the planner's
// price (atFigs, slo), that too. "" where there is nothing to add.
function pvCtlCardWords(live, at, role, atFigs, slo) {
  if (!at || !live) return "";
  let out = "";
  if (live.advisory) {
    const n = panelCounts(at.ctlReplay, role);
    if (n != null) out += " · our controller at the default policy would run " + n + " (not sized to your SLO)";
  }
  const miss = panelCountMissWords(live, at, atFigs, slo);
  if (miss) out += " · " + miss;
  return out;
}

// pvServingWords says, for a replicas card, how many of the role serve
// against the fleet the deployment settles at (at.settled: a rolling update
// or a restart takes replicas out of serving until their replacements are
// Ready) and how many are starting (at.notServing). Each is said apart and
// none is subtracted from the count serving; "" with neither.
function pvServingWords(at, role) {
  if (!at) return "";
  const has = panelCounts(at.provided, role), full = panelCounts(at.settled, role), starting = panelCounts(at.notServing, role);
  const parts = [];
  if (has != null && full != null && full > has) parts.push(`${has} of ${full} serving: rolling update or restart`);
  if (starting > 0) parts.push(`${starting} starting`);
  return parts.length ? parts.join(", ") + " · " : "";
}

// pvFleetText is a fleet as the page writes a count pair: "5/10", or the
// decode pods alone on a fleet with no prefill role.
function pvFleetText(f, hasPrefill) {
  return hasPrefill ? `${f.prefill}/${f.decode}` : String(f.decode);
}

// pvHeadroomContext is what the Live Headroom card says beside the
// headroom of the fleet serving at rate. after: where fewer serve than the
// deployment settles at (at.settled), that a rollout or restart is under
// way, how many of each role serve, and the headroom at the settled fleet,
// priced in the grid (PANEL_GRID_SETTLED). short: for a negative headroom,
// what the planner needs at the sized rate (at.planner, the day plan's
// need, priced as the headroom is; the controller's, labelled, only where
// the planner sized none), so a shortfall reads as one. Below the settled
// fleet it is compared with the settled fleet, whose missing replicas are
// already starting: "covers it", or how many beyond it. "Needs 1 more
// decode" at 4/8 of a settled 5/10 read as "add a replica" where the
// settled fleet held the rate.
function pvHeadroomContext(at, grid, rate, hasPrefill) {
  const out = {short: "", after: ""};
  if (!at) return out;
  const roles = hasPrefill ? ["decode", "prefill"] : ["decode"];
  // The planner's need, else the controller's own (ctlNeeded), else what
  // the controller plans, said as a plan: Planned is no need.
  const need = at.planner || at.ctlNeeded || at.suggested || null;
  const who = at.planner ? "the planner needs" : at.ctlNeeded ? "the controller needs" : "the controller plans";
  const s = at.settled;
  const below = s ? roles.filter(role => panelCounts(s, role) > panelCounts(at.provided, role)) : [];
  const beyond = from => roles.map(role => {
    const has = panelCounts(from, role), want = panelCounts(need, role);
    return has != null && want != null && want > has ? `${want - has} more ${role}` : "";
  }).filter(Boolean);
  if (below.length && need) {
    const more = beyond(s);
    out.short = more.length ? `short at this rate: ${who} ${more.join(" and ")} beyond the settled ${pvFleetText(s, hasPrefill)} at the sized rate · ` :
      `short while replicas start: the settled ${pvFleetText(s, hasPrefill)} covers the sized rate (${who} ${pvFleetText(need, hasPrefill)}) · `;
  } else {
    const more = beyond(at.provided);
    out.short = "short at this rate" + (more.length ? `: ${who} ${more.join(" and ")} at the sized rate` : "") + " · ";
  }
  if (!below.length) return out;
  const serving = below.map(role => `${panelCounts(at.provided, role)} of ${panelCounts(s, role)} ${role}`).join(", ");
  const srow = grid && grid.rows ? grid.rows.find(r => r.cand.labels.includes(PANEL_GRID_SETTLED) && r.plan) : null;
  const full = "the settled " + pvFleetText(s, hasPrefill);
  let at2 = full + " is being priced";
  if (srow) {
    const L = panelLimit(srow.plan.limits.fleet, srow.plan.limits);
    if (panelSaturatedAt(srow.plan, rate)) at2 = full + " is saturated at this rate too";
    else if (L.value != null) {
      const h = (L.value / rate - 1) * 100;
      at2 = "headroom at " + full + " would be " + (L.rel ? L.rel + " " : "") + (h >= 0 ? "+" : "") + h.toFixed(0) + " %";
    } else at2 = "no headroom figure at " + full;
  }
  out.after = ` · during a rolling update or restart: ${serving} serving; ${at2}`;
  return out;
}

// pvNoHeadroom says why a plan gives no headroom figure, or "" where it
// gives one: the fleet's limit refused and its fallback only a bound
// ("≤ 12.1"), or refused because the TTFT target is under the TTFT at zero
// load (TargetBelowFloor), where no replica count meets the target and a
// percentage over the rate would read as a margin that is not there.
function pvNoHeadroom(plan, L) {
  const lim = (plan && plan.limits && plan.limits.fleet) || {};
  const why = (lim.refused && lim.refused.reason) || (lim.estimate && lim.estimate.modelRefused) || "";
  const pre = plan && plan.limits && plan.limits.prefill;
  const preWhy = (pre && pre.refused && pre.refused.reason) || (pre && pre.estimate && pre.estimate.modelRefused) || "";
  const tpot = pvTPOTFloorWords(plan);
  if (tpot) return "no headroom figure: " + tpot + ". Raise the TPOT target above the floor.";
  if (why === "TargetBelowFloor" || preWhy === "TargetBelowFloor" || /TargetBelowFloor/.test((lim.estimate && lim.estimate.reason) || "")) {
    const floor = pvFloorOf(plan);
    return "no headroom figure: the TTFT target is below the zero-load floor" + (floor != null ? " (" + panelSec(floor) + ")" : "") +
      ", so no replica count meets it. Raise the TTFT target above the floor.";
  }
  if (why && L.bound) return "no headroom figure: the model refused the fleet's limit (" + panelPlain(why) + ") and gives only a bound, " + L.text + " r/s";
  return "";
}

// pvTPOTFloorWords is, where plan's decode limit is refused because the
// TPOT target is under the measured TPOT floor (TargetBelowFloor on decode,
// or a detail naming the TPOT floor), the server's own words for it: no
// replica count reaches it. "" otherwise: a TTFT floor is said as one.
function pvTPOTFloorWords(plan) {
  const dec = plan && plan.limits && plan.limits.decode;
  const fleet = plan && plan.limits && plan.limits.fleet;
  const r = (dec && dec.refused) || null, fr = (fleet && fleet.refused) || null;
  const detail = (r && r.detail) || (fr && /TPOT/.test(fr.detail || "") ? fr.detail : "") || "";
  const reason = (r && r.reason) || "";
  if (reason !== "TargetBelowFloor" && !/TPOT floor|TPOTFloorUnreachable/.test(detail)) return "";
  return detail ? panelPlain(detail) : "the TPOT target is below the measured TPOT floor: not reachable by adding replicas";
}

// pvMaxNote is the What-if "Max requests at SLO" card's note in plain
// words: the role that sets the figure and, where it is the fallback's, that
// it is an estimate, why the model gave none and how far off it may be. The
// server's own reasoning (L.note) is its hover.
function pvMaxNote(L, bound) {
  const by = String(bound || "").replace(/^bound by /, "");
  const sets = by && by !== "-" ? by + " sets this limit" : "";
  const role = /decode/.test(by) ? "decode" : /prefill/.test(by) ? "prefill" : "";
  if (L.value == null) return pvRefusedPlain(L.note, L.reason, role);
  if (!L.fallback) return sets;
  const parts = [(L.rel === "≤" ? "at most, an estimate: " : L.rel === "≥" ? "at least, an estimate: " : "an estimate: ") + pvRefusedPlain(L.note, L.reason, role)];
  if (L.band === "band too wide to plan on") parts.push("too uncertain to plan on");
  else if (L.band && L.band !== "no band") parts.push(L.band);
  if (sets) parts.push(sets);
  return parts.join(" · ");
}

// pvRefusedPlain is why the model gave no figure, in plain words: a target
// below its floor said as such, the TPOT floor where decode sets the limit
// (role) or the text names TPOT, else the TTFT at zero load; else the
// refusal's reason (the code reason where panelLimit gives it, else the one
// text names).
function pvRefusedPlain(text, reason, role) {
  const t = String(text || "");
  if ((reason === "TargetBelowFloor" || /TargetBelowFloor/.test(t)) && (role === "decode" || /TPOT/.test(t))) {
    return "the TPOT target is below the measured TPOT floor, so no replica count reaches it";
  }
  if (reason === "TargetBelowFloor" || /TargetBelowFloor/.test(t)) return "the TTFT target is below the TTFT at zero load, so no request rate meets it";
  const m = reason ? [reason, reason] : /\(([A-Za-z]+)\)/.exec(t) || /refused:? ([A-Za-z]+)/.exec(t);
  return "the model gives no figure here" + (m ? " (" + panelPlain(m[1]) + ")" : "");
}

// pvSizeNote is why the What-if size found no fleet, in words that fit the
// refusal: a TTFT target below the zero-load floor is no replica bound that
// ran out, so it is said as the floor; "" where the size has an answer.
function pvSizeNote(s) {
  if (!s || s.answer) return "";
  const u = s.unmet || {}, r = u.refused || null;
  if (r && r.reason === "TargetBelowFloor" && (u.role === "decode" || /TPOT/.test(r.detail || ""))) {
    return "no fleet meets the TPOT target: " + (r.detail ? panelPlain(r.detail) : "it is below the measured TPOT floor, not reachable by adding replicas");
  }
  if (r && r.reason === "TargetBelowFloor") {
    const m = /floor ([0-9.]+) s/.exec(r.detail || "");
    return "no fleet meets the TTFT target: it is below " + (u.role || "prefill") + "'s TTFT at zero load" + (m ? " (" + panelSec(+m[1]) + ")" : "") +
      ", whatever the replicas";
  }
  // In words, never the reason's name (PAGE-AUDIT-9q W6).
  if (r && r.reason === "ReplicaBoundReached") return "no fleet within the replica bound" + (u.role ? " (" + u.role + " is still short at the bound)" : "");
  return "no fleet within the replica bound" + (r && r.reason ? " (" + (u.role ? u.role + ": " : "") + panelPlain(r.reason) + ")" : "");
}

// PV_SIZING_WORDS is the need card while the size is searched: past the
// knee the search runs up to the bound and takes tens of seconds, so it
// says so (PAGE-AUDIT-9q W5). On the live P/D recording a size at 12 r/s
// priced 70 fleets, one plan each, and took 79-121 s.
const PV_SIZING_WORDS = "sizing (searching fleets; past the knee this can take two minutes)";

// pvSizingWords is PV_SIZING_WORDS with the seconds the search has run,
// from startedMs, so a long search is never a silent wait.
function pvSizingWords(startedMs, nowMs) {
  const s = startedMs > 0 && nowMs >= startedMs ? Math.floor((nowMs - startedMs) / 1000) : 0;
  return s >= 1 ? PV_SIZING_WORDS.replace("(searching fleets;", "(searching fleets, " + s + " s so far;") : PV_SIZING_WORDS;
}

// pvSizeLegend is a size note (pvSizeNote) short enough for a chart's
// legend entry, which does not wrap; the full note is in the need card.
function pvSizeLegend(note) {
  if (!note || note === "sizing") return "sizing";
  if (/^no fleet meets the TTFT target/.test(note)) return "none (TTFT target below the floor)";
  if (/^no fleet meets the TPOT target/.test(note)) return "none (TPOT target below the floor)";
  if (/^no fleet within the replica bound/.test(note)) return "none within the replica bound";
  return note.length > 40 ? note.slice(0, 37) + "..." : note;
}

// pvFloorOf is the TTFT at zero load that plan reads: the floor its
// limits' refusal names, else prefill's floor; null where it reads none.
// The banner and Headroom both name the provided fleet's plan at the live
// point (pvProvidedPlan), so the page says one floor.
function pvFloorOf(plan) {
  const lim = (plan && plan.limits && plan.limits.fleet) || {};
  const pre = plan && plan.limits && plan.limits.prefill;
  const m = /floor ([0-9.]+) s/.exec([lim, pre].map(x => (x && x.refused && x.refused.detail) || "").join(" "));
  return m ? +m[1] : pre && pre.floor != null ? pre.floor : null;
}

// pvProvidedPlan is the plan of the provided fleet at the live point, the
// candidate grid's provided row; null until it is priced.
function pvProvidedPlan(grid) {
  const r = grid && grid.rows ? grid.rows.find(x => x.cand.labels.includes("provided") && x.plan) : null;
  return r ? r.plan : null;
}

// pvKpiHTML is a card's markup.
function pvKpiHTML(c) {
  const note = c.noteHTML != null ? c.noteHTML : esc(c.note || "");
  return `<div class="kpi"><div class="kl">${esc(c.label)}</div><div class="kv${c.tone ? " " + c.tone : ""}">${esc(c.value)}` +
    (c.unit ? ` <span class="ku">${esc(c.unit)}</span>` : "") + (c.after ? ` <span class="ku amber">${esc(c.after)}</span>` : "") +
    `</div><div class="kn">${note}</div></div>`;
}

// pvCapacity is the per-replica table: each role's limit at the SLO over
// its replicas, from the provided fleet's plan (limits.prefill and
// limits.decode), how busy the rate keeps it, and the prefix hit priced.
function pvCapacity(grid, at, slo, inputs) {
  const rows = [];
  const prow = grid && grid.rows ? grid.rows.find(r => r.cand.labels.includes("provided") && r.plan) : null;
  const roles = inputs.fleet.prefill ? ["prefill", "decode"] : ["decode"];
  for (const role of roles) {
    const what = role === "prefill" ? `Prefill, at TTFT ${slo.ttftStat} ≤ ${panelSec(slo.ttftT)}` : `Decode, at TPOT ${slo.tpotStat} ≤ ${panelSec(slo.tpotT)}`;
    const lim = prow ? prow.plan.limits[role] : null;
    const n = prow ? prow.cand.fleet[role] : null;
    const L = panelLimit(lim);
    if (!lim || L.value == null || !(n > 0)) {
      rows.push({what, per: lim ? L.text + (L.note ? " (" + L.note + ")" : "") : "pricing the provided fleet", busy: "-"});
      continue;
    }
    const rel = L.rel ? L.rel + " " : "";
    rows.push({what, per: rel + panelNum(L.value / n, "r/s") + " r/s" + (L.fallback ? " (" + L.band + ", " + L.source + ")" : ""),
      busy: at ? (L.rel === "≥" ? "≤ " : L.rel === "≤" ? "≥ " : rel) + Math.round(at.lambda / L.value * 100) + " %" : "-",
      title: "the role's limit at the SLO, " + panelLimitWords(L) + ", over its " + n + " replicas" + (L.fallback ? "; " + L.note : "")});
  }
  // The hit observed is the decode rows': on a P/D fleet it is reported,
  // not priced (the prefill pods' computed tokens price the prompt), so it
  // is never called priced there.
  const ph = inputs.observed && inputs.observed.prefixHitRate;
  rows.push({what: inputs.fleet.prefill ? "Prefix hit (decode rows; reported, not priced)" : "Prefix hit (measured)",
    per: ph && ph.value != null ? ph.value.toFixed(2) : PANEL_NOT_ON_SOURCE, busy: "external tier: " + PANEL_NOT_ON_SOURCE,
    title: inputs.fleet.prefill ? "the decode rows' prefix-cache hit over the window; the prefill pods' computed tokens per request price the prompt" : ""});
  return rows;
}

// pvGridRows are the candidate fleets' rows, each figure with its chip and
// band (panelFigureHTML) and its notes as footnotes, coloured against the
// target and the verdict as the mock colours them.
function pvGridRows(grid, slo, foot) {
  const out = [];
  for (const r of grid.rows) {
    const fleet = `${r.cand.fleet.prefill} / ${r.cand.fleet.decode}` + (r.cand.labels.length ? " · " + r.cand.labels.join(" · ") : "");
    if (r.error) {
      out.push({fleet, error: "could not price: " + r.error});
      continue;
    }
    const tone = (p, T) => p && p.value != null && p.value > T ? "bad" : "";
    const spare = r.meets && r.max > grid.rate * 1.25;
    // The verdict is a word; the numbers it rests on are the row's own
    // cells, and the sentence with the fallback is its hover.
    const word = !r.meets ? (r.max == null ? "no figure" : /^not known/.test(r.verdict) ? "not known" : "misses") : spare ? "meets, spare" : "meets";
    out.push({fleet, ttft: panelFigureHTML(r.ttft, foot), ttftTone: tone(r.ttft, slo.ttftT),
      tpot: r.tpot ? panelFigureHTML(r.tpot, foot) : "no TPOT asked", tpotTone: tone(r.tpot, slo.tpotT),
      max: r.limit && r.limit.value != null ? r.limit.text : r.maxText, maxTitle: r.limit && r.limit.fallback ? r.limit.band + " · " + r.limit.source : "",
      verdict: word + (r.limit && r.limit.fallback && r.max != null ? " (fallback)" : ""),
      verdictTone: !r.meets ? "bad" : spare ? "amber" : "good", title: r.verdict});
  }
  return out;
}

// pvModels is the models line: each latency's model chip, read from what
// the inputs say of them. The selection (models.ttft, models.tpot) is what
// prices: its model, or classic where it names none (an experimental model
// that abstained is fitted but does not price). Without a selection, the
// experimental model fitted, unless it abstained.
function pvModels(inputs) {
  const ctx = panelCtx(pv.bt, inputs);
  const name = kind => {
    const sel = ctx.models ? ctx.models[kind] : null;
    const info = kind === "ttft" ? ctx.ttftModel : ctx.tpotModel;
    const m = sel ? sel.model : info && !info.abstained ? info.model : "";
    return m ? panelModelName(m) + (sel && sel.provisional ? " · provisional" : "") : "classic";
  };
  // A model whose name already names its family ("TPOT v2") is not
  // prefixed again: the card read "TPOT TPOT v2".
  const of = (fam, n) => n.startsWith(fam + " ") ? n : fam + " " + n;
  return of("TTFT", name("ttft")) + " · " + of("TPOT", name("tpot"));
}

// pvWhy is the "why suggested is not provided" card: per role the reason,
// the controller's suggestion where the source carries it, else the
// planner's; then what only the controller knows, and the two side by side
// where both are there.
function pvWhy(live, inputs) {
  const rows = [];
  const roles = inputs.fleet.prefill ? ["prefill", "decode"] : ["decode"];
  const at = pvLivePoint(live);
  if (at) rows.push({k: "Bucket", v: pvPointWords(at, live).replace(/^the bucket /, "")});
  for (const role of roles) rows.push({k: role[0].toUpperCase() + role.slice(1), v: pvRepNote(live, role)});
  rows.push(live.replayed ? {k: "Mode", v: "replayed offline over this " + panelReplayedOver(live) + ", " + panelControllerSetLabel(live.replay)} :
    live.advisory ? {k: "Mode", v: "Planned and Needed are the planner's, sized to your SLO; " + panelCtlReplayLabel(live) + " is its own dashed line, off by default"} :
    {k: "Mode", v: "the controller's: " + PANEL_NOT_ON_SOURCE, tone: "muted"});
  rows.push({k: "Models", v: pvModels(inputs)});
  rows.push(live.controller || live.advisory ? {k: "Planner vs controller", v: pvPlannerVsController(live, roles)} :
    {k: "Planner vs controller", v: "the controller's replicas are " + PANEL_NOT_ON_SOURCE, tone: "muted"});
  return rows;
}

// pvPlannerVsController is each role's controller and planner suggestion,
// side by side, at the live point (pvLivePoint), the bucket the cards
// read; only where no bucket served traffic, at the latest bucket that has
// both for that role. Where a side has no count it says which and why,
// never a bare dash.
function pvPlannerVsController(live, roles) {
  const at = pvLivePoint(live);
  if (at) {
    return roles.map(role => {
      const c = panelCounts(at.controller, role), p = panelCounts(at.planner, role);
      const floor = role === "decode" && p != null ? panelTPOTFloorWords(at) : "";
      const pl = p == null ? null : (at.planner.atLeast ? "≥ " : "") + p + (floor ? " (" + floor + ")" : "");
      if (c != null && p != null) return `${role}: controller ${c}, planner ${pl}`;
      if (c == null && p == null) return `${role}: neither the controller nor the planner sized it at this bucket`;
      if (p == null) return `${role}: controller ${c}; the planner reads no ${role} limit at this SLO, so it sizes no ${role} count`;
      return `${role}: planner ${pl}; the controller has no ${role} count for this bucket`;
    }).join("; ");
  }
  return roles.map(role => {
    let ctl = null, pl = null;
    for (let i = live.traffic.length - 1; i >= 0; i--) {
      const r = live.traffic[i], c = panelCounts(r.controller, role), p = panelCounts(r.planner, role);
      if (ctl == null && c != null) ctl = {n: c, t: r.t};
      const floor = role === "decode" && p != null && panelTPOTFloorWords(r) ? " (" + panelTPOTFloorWords(r) + ")" : "";
      if (pl == null && p != null) pl = {n: p, atLeast: !!r.planner.atLeast, t: r.t, floor};
      if (c != null && p != null) return `${role}: controller ${c}, planner ${(r.planner.atLeast ? "≥ " : "") + p}${floor}`;
    }
    if (ctl == null && pl == null) return `${role}: neither the controller nor the planner sized it in this window`;
    if (pl == null) return `${role}: controller ${ctl.n}; the planner reads no ${role} limit at this SLO in this window, so it sizes no ${role} count`;
    return `${role}: planner ${(pl.atLeast ? "≥ " : "") + pl.n}${pl.floor}; the controller published no ${role} count in this window`;
  }).join("; ");
}

// ---- What if ----

// pvWiStart is the What-if tab's start: the live point's rate at the
// source's own shape (what a plan prices with no shape stated), the fleet
// provided there, the default locks, and the sliders' limits around it.
function pvWiStart(live, inputs) {
  const at = pvLastComplete(live);
  const w = panelWin(inputs);
  const fleet = {prefill: inputs.fleet.prefill ? Math.max(1, inputs.fleet.prefill.replicas) : 0, decode: Math.max(1, inputs.fleet.decode.replicas)};
  if (at && at.provided) {
    if (inputs.fleet.prefill && at.provided.prefill > 0) fleet.prefill = at.provided.prefill;
    if (at.provided.decode > 0) fleet.decode = at.provided.decode;
  }
  // Every quantity from the one bucket, never a bucket's rate beside the
  // window's mean shape: the bucket's own shape where it read one, else
  // the window's.
  const pick = (k, wv) => at && at[k] != null && isFinite(at[k]) && (k === "h" || at[k] > 0) ? at[k] : wv;
  const I = pick("I", w.I), h = pick("h", w.h), O = pick("O", w.O);
  // The rate the Live tab prices this bucket's fleets at (panelPricedRate):
  // the rate the day plan sized it for, so the What-if's start and the Live
  // grid price one point for one fleet (REVIEW-9r M1, M2). Started at the
  // measured mean, 5.90 r/s where the grid priced 6.30, the same 4/8 fleet
  // read 2.56 s beside the grid's 2.65 s, and 3 prefill needed beside 4.
  const priced = panelPricedRate(at);
  const v = {lambda: priced ? priced.rate : 1, I: I > 0 ? I : 1000, h: h != null ? Math.min(h, 0.99) : 0, O: O > 0 ? O : 200};
  const live0 = Object.assign({}, v);
  // The tracks span the window's measured lambda, I and O too, so that
  // the morning's traffic can be asked for from an evening start.
  const dayRange = panelDayRange(live && live.traffic);
  return {v, live: live0, liveFleet: Object.assign({}, fleet), fleet, locks: {lambda: false, I: false, h: false, O: true}, touched: {},
    start: at && at.start ? at.start : null, step: live && live.step > 0 ? live.step : 0, hitRange: pvHitRange(live), dayRange, entryErr: {},
    last: null, anchor: null, anchorKey: null, limits: panelTieLimits(v, dayRange), ttftAxis: "U", tpotAxis: "G", from: pvPointWords(at, live),
    note: h == null ? "h: the source states no prefix hit; 0 is assumed until moved" : "", moved: false};
}

// pvHitRange is the lowest and highest prefix-cache hit the window's
// buckets measured, [lo, hi], or null with none: the TTFT trend was read at
// those hits only, so a hit outside them is refused or extrapolated, and
// the hit slider marks the range.
function pvHitRange(live) {
  const hs = ((live && live.traffic) || []).filter(r => r.lambda > 0 && r.h != null && isFinite(r.h)).map(r => r.h);
  return hs.length ? [Math.min(...hs), Math.max(...hs)] : null;
}

// pvLastComplete is the live point the What-if tab starts from: the same
// one as every other "now" figure (panelLastComplete).
function pvLastComplete(live) {
  return panelLastComplete(live);
}

// pvPointWords names the bucket the What-if tab starts from: its five
// minutes, and whether it is the window's last.
function pvPointWords(at, live) {
  if (!at) return "no bucket of the window served traffic";
  const last = live.traffic.filter(r => r.lambda > 0 && r.provided).pop();
  const which = last && last !== at ? "the last complete one (the newest is partial)" : "the window's last";
  if (!isFinite(at.t) || !(live.step > 0)) return "the bucket that is " + which;
  const hhmm = t => new Date(t * 1000).toISOString().slice(11, 16);
  return "the bucket " + hhmm(at.t) + "–" + hhmm(at.t + live.step) + " UTC, " + which + pvRateWords(at);
}

// pvRateWords says which rate the What-if starts at where it is not the
// bucket's measured mean: the rate the day plan sized it for, the one the
// Live tab prices the bucket's fleets at (PAGE-AUDIT-9q dev 5). "" where
// they are one.
function pvRateWords(at) {
  if (!(at && at.lambda > 0 && at.sizedRate > 0) || Math.abs(at.sizedRate - at.lambda) < 0.005) return "";
  return "; at the rate the day plan sized it for" + (at.sizedFor ? ", its " + at.sizedFor : "") + ", " + panelNum(at.sizedRate, "r/s") +
    " r/s, as the Live tab prices it (its measured mean is " + panelNum(at.lambda, "r/s") + " r/s)";
}

// pvWiMix is the plan's mix from the sliders. With a start bucket, the
// bucket itself (panelBucketMix, at the day plan's step), which the plan
// prices as the day plan priced it: its prompt, hit and output, and what
// it measured (the TTFT anchor, decode's TPOT scale and R_q, the rate
// decode served). A length or the hit moved off the bucket's is stated
// beside it and replaces the bucket's own; what the bucket measured still
// holds. Dropping the bucket on a slider move priced the window's model
// with none of it, so the first move jumped the figures. With no start
// bucket: the output length where it moved off the source's own, the
// prompt and the hit where they were moved (panelTieMix).
function pvWiMix(wi, inputs) {
  const bucket = wi.start ? panelBucketMix({start: wi.start}, wi.step) : null;
  if (bucket) {
    if (Math.abs(wi.v.O - wi.live.O) >= 0.5) bucket.outputTokens = Math.max(1, Math.round(wi.v.O));
    return panelTieMix(bucket, wi);
  }
  const mix = {};
  const o = inputs.observed && inputs.observed.outputTokens ? inputs.observed.outputTokens.value : null;
  if (o == null || Math.abs(wi.v.O - o) >= 0.5) mix.outputTokens = Math.max(1, Math.round(wi.v.O));
  return panelTieMix(mix, wi);
}

// pvWiRequest is the plan the What-if tab asks: the base at the set fleet,
// the slider rate and the mix.
function pvWiRequest(base, wi, inputs) {
  const req = Object.assign({}, base);
  req.fleet = inputs.fleet.prefill ? {prefill: wi.fleet.prefill, decode: wi.fleet.decode} : {decode: wi.fleet.decode};
  req.traffic = {classes: {critical: {rate: Math.round(wi.v.lambda * 1e4) / 1e4}}};
  const mix = pvWiMix(wi, inputs);
  if (Object.keys(mix).length) req.traffic.mix = mix;
  return req;
}

// pvWiSizeRequest is the size of the same scenario: the fleet is the answer.
function pvWiSizeRequest(base, wi, inputs) {
  const req = pvWiRequest(base, wi, inputs);
  delete req.fleet;
  return req;
}

// pvPerReq is what one request adds to an axis: tokens per request, or 1
// for the request rate. The curves hold I, h and O, so an axis value is the
// rate times this.
function pvPerReq(key, v) {
  return {U: v.I * (1 - v.h), C: v.I * v.h, S: v.I, G: v.O, lambda: 1}[key];
}

// PV_AXES are the x axes each latency chart offers in Tokens mode: key,
// button, axis name.
const PV_AXES = {
  ttft: [["U", "uncached", "uncached input"], ["C", "cached", "cached input"], ["S", "total", "total input"]],
  tpot: [["G", "output tok/s", "output"], ["lambda", "request rate", "request rate"]],
};

// pvCurve is a plan's latency curve: [rate, value] per point, null where
// the planner gave no figure (overloaded), from the TTFT mix line or the
// TPOT view.
function pvCurve(plan, kind) {
  if (!plan) return [];
  const pts = kind === "ttft" ? (plan.ttft && plan.ttft.line ? plan.ttft.line.curve : []) : (plan.tpot ? plan.tpot.curve : []);
  return (pts || []).map(p => [p.rate, pvFigValue(p.figure)]).sort((a, b) => a[0] - b[0]);
}

// pvAtRate is a plan's figure of a kind at its rate (point A).
function pvAtRate(plan, kind) {
  if (!plan) return null;
  return kind === "ttft" ? (plan.ttft && plan.ttft.line ? plan.ttft.line.atRate.figure : null) : (plan.tpot ? plan.tpot.atRate.figure : null);
}

// pvMaxAt is the rate at which a plan's latency of a kind reaches its
// target (point B), or null.
function pvMaxAt(plan, kind) {
  if (!plan) return null;
  const b = kind === "ttft" ? (plan.ttft && plan.ttft.line ? plan.ttft.line.atTarget : null) : (plan.tpot ? plan.tpot.atTarget : null);
  return b && b.rate && b.rate.value != null ? b.rate.value : null;
}

// PV_WI is the What-if latency chart's frame.
const PV_WI = {vb: "-68 0 588 224", vbX: -68, vbW: 588, vbH: 224, x0: 48, x1: 508, py0: 14, py1: 186, track: -38};

// pvWiChart is one What-if latency chart, against the request rate or, in
// Tokens mode, a token rate (the request rate times the axis's tokens per
// request at the sliders' shape): the planner's curve at the set fleet,
// the curve at the fleet sized for the load (faint), the target and its
// slider, this load (the plan's point A), the live point (the provided
// fleet's plan at the live rate, at the live shape), and the most it
// serves under this target (point B). The x range is 0.3x to 1.6x the
// slider rate, the curve's own points within it.
function pvWiChart(o) {
  const {kind, wi, slo, plan, sugPlan, livePlan, mode, sizeFleet, yFrozen} = o;
  const isT = kind === "ttft", T = isT ? slo.ttftT : slo.tpotT, stat = isT ? slo.ttftStat : slo.tpotStat;
  const v = wi.v, lam = v.lambda;
  const picked = mode === "tokens" ? (isT ? wi.ttftAxis : wi.tpotAxis) : "lambda";
  const fallback = picked !== "lambda" && !(pvPerReq(picked, v) > 1e-9);
  const ax = fallback ? "U" : picked, isReq = ax === "lambda";
  const k = pvPerReq(ax, v), kLive = pvPerReq(ax, wi.live);
  const axName = PV_AXES.ttft.concat(PV_AXES.tpot).find(a => a[0] === ax)[2];
  const x0 = 0.3 * lam, x1 = 1.6 * lam, X0 = x0 * k, X1 = x1 * k;
  const curve = pvCurve(plan, kind).filter(p => p[0] >= x0 && p[0] <= x1);
  const sug = pvCurve(sugPlan, kind).filter(p => p[0] >= x0 && p[0] <= x1);
  const yNow = pvFigValue(pvAtRate(plan, kind));
  const liveFig = pvAtRate(livePlan, kind), yLive = pvFigValue(liveFig);
  const liveA = wi.live.lambda * kLive, nowA = lam * k;
  const liveIn = yLive != null && liveA >= X0 && liveA <= X1;
  const mx = pvMaxAt(plan, kind), mxIn = mx != null && mx > x0 && mx < x1;
  const ys = curve.concat(sug).map(p => p[1]).concat([yNow, liveIn ? yLive : null]).filter(y => y != null && isFinite(y));
  const top = ys.length ? Math.max(...ys) : 0;
  // The Live chart's cap (pvLatYMax, with no measured line): the target
  // with room above it, the curves, but no higher than 3x the target; what
  // is over it is marked off this scale with its value.
  const yMax = yFrozen && T <= yFrozen ? yFrozen : pvNiceUp(Math.max(T * 1.25, Math.min(top * 1.1, T * 3)));
  const F = PV_WI;
  const pxA = a => F.x0 + (a - X0) / Math.max(X1 - X0, 1e-12) * (F.x1 - F.x0);
  const px = x => pxA(x * k);
  const py = y => F.py1 - Math.min(y, yMax) / yMax * (F.py1 - F.py0);
  const fy = y => y == null ? "no figure" : panelSec(y);
  const fx = x => x >= 20 ? x.toFixed(0) : x.toFixed(1);
  const fTok = a => a >= 100 ? panelFixed(a, 0) : a.toFixed(1);
  const fA = isReq ? a => fx(a) + " r/s" : a => fTok(a) + " tok/s";
  const fAt = isReq ? fx : a => a >= 10000 ? (a / 1000).toFixed(0) + "k" : a >= 1000 ? (a / 1000).toFixed(1) + "k" : fx(a);
  let g = "";
  for (const f of [0.5, 1]) {
    const y = F.py1 - f * (F.py1 - F.py0);
    g += `<line class="gl" x1="${F.x0}" y1="${y.toFixed(1)}" x2="${F.x1}" y2="${y.toFixed(1)}"/><text class="ax" x="${F.x0 - 6}" y="${(y + 3).toFixed(1)}" text-anchor="end">${esc(panelSec(yMax * f))}</text>`;
  }
  g += `<line class="gl0" x1="${F.x0}" y1="${F.py1}" x2="${F.x1}" y2="${F.py1}"/><text class="ax" x="${F.x0 - 6}" y="${F.py1 + 3}" text-anchor="end">0</text>`;
  for (let i = 0; i <= 4; i++) {
    const a = X0 + (X1 - X0) * i / 4;
    g += `<text class="ax" x="${pxA(a).toFixed(1)}" y="201" text-anchor="middle">${esc(fAt(a))}</text>`;
  }
  const xLabel = isReq ? "request rate (req/s)" : axName + " (tok/s)" + (fallback ? ": no cached tokens at hit 0%" : "");
  g += `<text class="ax" x="278" y="219" text-anchor="middle">${esc(xLabel)}</text>`;
  g += pvThumb(kind, stat, T, yMax, F.py0, F.py1, F.x0, F.x1, F.track);
  const ty = py(T);
  g += `<text class="tgtl" x="${F.x0 + 4}" y="${(ty - 5).toFixed(1)}">${esc("target " + panelSec(T))}</text>`;
  // A point over the scale breaks its curve; the curve's first point past
  // the scale is marked at the top edge, with its value.
  const off = [];
  const onScale = y => y != null && isFinite(y) && y <= yMax;
  const line = (pts, key) => {
    let was = true;
    return pvPath(pvRuns(pts.map(p => {
      const ok = onScale(p[1]);
      if (!ok && was && p[1] != null && isFinite(p[1])) off.push({x: px(p[0]), v: p[1], what: key});
      was = ok;
      return [px(p[0]), ok ? py(p[1]) : null];
    })));
  };
  if (sug.length) g += `<path class="sug" data-series="${kind}-suggested" d="${line(sug, "sized")}"/>`;
  if (curve.length) g += `<path class="cur" data-series="${kind}-set" d="${line(curve, "set")}"/>`;
  const maxX = pxA(Math.min(X1, Math.max(X0, mx != null ? mx * k : X0)));
  const both = mx == null ? "" : isReq ? mx.toFixed(1) + " r/s" : fTok(mx * k) + " tok/s (" + mx.toFixed(1) + " r/s)";
  if (mxIn) {
    const end = maxX > F.x1 - (isReq ? 90 : 170);
    g += `<line class="maxl" x1="${maxX.toFixed(2)}" y1="${ty.toFixed(2)}" x2="${maxX.toFixed(2)}" y2="${F.py1}"/>` +
      `<circle class="maxd" cx="${maxX.toFixed(2)}" cy="${ty.toFixed(2)}" r="5"/>` +
      `<text class="maxt" x="${(end ? maxX - 5 : maxX + 5).toFixed(1)}" y="181" text-anchor="${end ? "end" : "start"}">${esc("max " + both)}</text>`;
  }
  if (liveIn && onScale(yLive)) {
    const lx = pxA(liveA), ly = py(yLive);
    g += `<polygon class="live" points="${[[lx, ly - 6], [lx + 6, ly], [lx, ly + 6], [lx - 6, ly]].map(p => p[0].toFixed(1) + "," + p[1].toFixed(1)).join(" ")}"/>`;
  } else if (liveIn) {
    off.push({x: pxA(liveA), v: yLive, what: "live"});
  }
  if (yNow != null && onScale(yNow)) g += `<circle class="now" cx="${px(lam).toFixed(2)}" cy="${py(yNow).toFixed(2)}" r="5"/>`;
  else if (yNow != null && isFinite(yNow)) off.push({x: px(lam), v: yNow, what: "this load"});
  for (const o of off) {
    g += `<path class="offscale" data-offscale="${kind}-${esc(o.what)}" d="M${(o.x - 5).toFixed(1)},${F.py0 + 7}L${o.x.toFixed(1)},${F.py0 - 1}L${(o.x + 5).toFixed(1)},${F.py0 + 7}Z">` +
      `<title>${esc(o.what + ": " + panelSec(o.v) + ", off this scale")}</title></path>`;
  }
  const maxText = mx == null ? "the target is met at no rate the planner priced" : mxIn ? "max at SLO " + both :
    mx >= x1 ? "max at SLO " + both + ", right of this range" : "max at SLO " + both + ", left of this range";
  const role = isT ? "prefill" : "decode", setN = isT ? wi.fleet.prefill : wi.fleet.decode;
  const sugN = sizeFleet ? sizeFleet[role] : null;
  const name = kind.toUpperCase();
  const aria = name + " " + stat + " against " + (isReq ? "request rate" : axName + " tok/s") + "; target " + panelSec(T) + "; " + maxText;
  const axes = mode === "tokens" ? PV_AXES[kind].map(a => `<button type="button" data-axis="${kind}" data-key="${a[0]}" aria-pressed="${picked === a[0]}">${esc(a[1])}</button>`).join("") : "";
  return {
    title: name + " " + stat + " against " + (isReq ? "request rate" : axName + " tok/s"),
    sub: isT ? wi.fleet.prefill + " prefill · input " + panelFixed(v.I, 0) + " tok · hit " + (v.h * 100).toFixed(1) + "%" :
      wi.fleet.decode + " decode · output " + panelTokens(v.O) + " tok/req",
    markup: `<svg class="chart" viewBox="${F.vb}" data-chart="wi" data-kind="${kind}" data-ymax="${yMax}" role="img" aria-label="${esc(aria)}"><title>${esc(aria)}</title>${g}</svg>`,
    axes,
    setText: "set: " + setN + " " + role + (curve.length ? "" : " (no curve in this range)"),
    sugText: sugN != null ? "sized: " + sugN + " " + role + (sugN === setN ? " (same curve)" : "") : "sized: " + pvSizeLegend(o.sizeNote),
    nowText: "this load " + fA(nowA) + " · " + fy(yNow) + (yNow != null && isFinite(yNow) && !onScale(yNow) ? ", off this scale" : ""),
    liveText: livePlan ? "live " + fA(liveA) + " · " + fy(yLive) + (!liveIn ? ", off this range" : onScale(yLive) ? "" : ", off this scale") : "live: the provided fleet is not priced yet",
    maxText, yMax, offScale: off.length, num: {x0, x1, X0, X1, k, mx, yNow, yLive, liveIn, mxIn, axis: ax, points: curve.length},
  };
}

// pvWiKpis are the What-if tab's cards: each latency at the slider load
// with its chip and band, the most the set fleet serves at the SLO and what
// binds it, and the headroom over the slider rate. ctx is what the inputs
// say of the models (panelCtx), as the candidate grid reads them.
function pvWiKpis(plan, slo, wi, size, ctx) {
  if (!plan) return [];
  const ttft = panelProvenance(pvAtRate(plan, "ttft"), "ttft", ctx, plan.ttft && plan.ttft.statistic);
  const tpot = plan.tpot ? panelProvenance(pvAtRate(plan, "tpot"), "tpot", ctx, plan.tpot.statistic) : null;
  const lim = plan.limits.fleet;
  const cards = [];
  // The value is the card's; the note carries the band, the chip (why that
  // model as its hover) and, where the model refused or gave a bound, why.
  // Saturated at the slider rate, no latency holds there: the card says so,
  // never a number in green (past saturation the TTFT read lower than at the
  // live rate). A figure that is only a lower bound under the target cannot
  // be said to meet it, so it is not green either.
  const saturated = panelSaturatedAt(plan, wi.v.lambda);
  // Past the measured range is not saturation: the line still carries the
  // rate, read past its data, so the figure is given with its band and
  // said to be past what was measured (panelPastMeasuredAt).
  const pastMeasured = panelPastMeasuredAt(plan, wi.v.lambda);
  const lat = (label, p, T) => {
    if (!p) return {label, value: "-", note: "no objective asked"};
    const t = panelFigureText(p);
    if (saturated) {
      return {label, value: "saturated", unit: "", tone: "bad",
        note: "saturated at " + panelNum(wi.v.lambda, "r/s") + " r/s: decode cannot keep up at this count, so no latency holds there (target " + panelSec(T) + ")"};
    }
    if (pastMeasured && p.value != null && isFinite(p.value)) {
      return {label, value: t.value, tone: p.value <= T ? "" : "bad",
        noteHTML: `target ${esc(panelSec(T))}` + (t.band ? ` · <span class="pband">${esc(t.band)}</span>` : "") +
          ` <span class="psrc"${t.why ? ` title="${esc(t.why)}"` : ""}>${esc(t.chip)}</span>` +
          `<span class="pwhy">${esc("at " + panelNum(wi.v.lambda, "r/s") + " r/s, " + PANEL_PAST_MEASURED_WORDS)}</span>`};
    }
    const ok = p.value != null && isFinite(p.value) && p.value <= T;
    const atLeast = p.bound === "atLeast" || p.bound === "≥";
    return {label, value: t.value, tone: p.value == null ? "" : ok && atLeast ? "" : ok ? "good" : "bad",
      noteHTML: `target ${esc(panelSec(T))}` + (ok && atLeast ? " · at least this: cannot say it meets the target" : "") + (t.band ? ` · <span class="pband">${esc(t.band)}</span>` : "") +
        ` <span class="psrc"${t.why ? ` title="${esc(t.why)}"` : ""}>${esc(t.chip)}</span>` + (t.note ? `<span class="pwhy">${esc(t.note)}</span>` : "")};
  };
  cards.push(lat("Predicted TTFT " + slo.ttftStat, ttft, slo.ttftT));
  cards.push(lat("Predicted TPOT " + slo.tpotStat, tpot, slo.tpotT));
  const L = panelLimit(lim, plan.limits);
  const bound = panelLimitBinding(lim, L);
  const maxNote = pvMaxNote(L, bound);
  cards.push({label: "Max requests at SLO", value: L.value != null ? L.text + " r/s" : L.text,
    noteHTML: L.fallback || L.value == null ? `<span title="${esc(L.note)}">${esc(maxNote)}</span>` : esc(maxNote)});
  const none = pvNoHeadroom(plan, L);
  if (panelSaturatedAt(plan, wi.v.lambda)) {
    cards.push({label: "Headroom", value: "saturated", tone: "bad",
      note: "saturated at " + panelNum(wi.v.lambda, "r/s") + " r/s: decode cannot keep up at this count, so no TPOT holds there"});
  } else if (pastMeasured) {
    cards.push({label: "Headroom", value: "past the measured range", tone: "bad",
      note: "at " + panelNum(wi.v.lambda, "r/s") + " r/s, " + PANEL_PAST_MEASURED_WORDS});
  } else if (none) {
    cards.push({label: "Headroom", value: "no figure", note: none});
  } else if (L.value != null) {
    const head = (L.value / wi.v.lambda - 1) * 100;
    const fl = size && size.answer ? size.answer.fleet : null;
    const over = fl && ((wi.fleet.prefill > fl.prefill && fl.prefill > 0) || wi.fleet.decode > fl.decode);
    cards.push({label: "Headroom", value: (L.rel ? L.rel + " " : "") + (head >= 0 ? "+" : "") + head.toFixed(0) + " %", tone: head >= 0 ? "good" : "bad",
      note: (head < 0 ? "under-provisioned: SLO at risk" : over ? "over-provisioned: replicas to spare" : fl ? "matches" : "sizing the load") +
        (L.fallback ? " · on the fallback figure, " + L.band : "")});
  } else {
    cards.push({label: "Headroom", value: "no figure", note: L.note});
  }
  return cards;
}

// pvNeed is the "replicas needed at this load" card: the fleet the planner
// sizes for the slider load (POST /v1/size) against the set one, each role's
// limit at the SLO over its replicas, and the uncached tokens a request.
function pvNeed(plan, size, wi, hasPrefill, sizeNote) {
  const rows = [];
  const fl = size && size.answer ? size.answer.fleet : null;
  const spare = (set, need) => set > need ? (set - need) + " spare" : set < need ? (need - set) + " short" : "exact";
  for (const role of hasPrefill ? ["prefill", "decode"] : ["decode"]) {
    const set = wi.fleet[role];
    rows.push({k: role[0].toUpperCase() + role.slice(1), v: fl ? `${fl[role]} needed · ${set} set · ${spare(set, fl[role])}` :
      `${sizeNote && sizeNote !== "sizing" ? sizeNote : pvSizingWords(pv.sizeStarted, Date.now())} · ${set} set`});
  }
  for (const role of hasPrefill ? ["prefill", "decode"] : ["decode"]) {
    const lim = plan ? plan.limits[role] : null, n = wi.fleet[role], L = panelLimit(lim);
    const label = role === "prefill" ? "Prefill per replica, at TTFT target" : "Decode per replica, at TPOT target";
    rows.push({k: label, v: !lim ? "pricing the set fleet" : L.value != null && n > 0 ?
      (L.rel ? L.rel + " " : "") + panelNum(L.value / n, "r/s") + " r/s" + (L.fallback ? " (" + L.band + ", " + L.source + ")" : "") : L.text + " (" + L.note + ")"});
  }
  rows.push({k: "Uncached tokens / request", v: panelTokens(wi.v.I * (1 - wi.v.h)) + " tokens"});
  return rows;
}

// pvAssume is the assumptions and what was sent, in words.
function pvAssume(wi, req) {
  // Lengths sent from the start bucket, no slider moved, are not stated by
  // the viewer: they are the start bucket's (pvWiStart).
  const moved = !!(wi.touched.I || wi.touched.h || wi.touched.O);
  const mix = req.traffic.mix || {};
  const sentLen = mix.promptTokens != null || mix.outputTokens != null;
  const lens = "(input " + (mix.promptTokens != null ? panelFixed(mix.promptTokens, 0) : "as measured") +
    ", output " + (mix.outputTokens != null ? panelFixed(mix.outputTokens, 0) : "as measured") + " tok/req)";
  const a = (mix.bucket ? "what was measured in the start bucket (" + mix.bucket + "), as the day plan prices it; " +
    (sentLen || mix.prefixHitRate != null ? "lengths stated " + lens + ", the rest the bucket's" : "lengths and hit the bucket's") :
    moved ? "lengths stated " + lens : sentLen ? "lengths from the start bucket " + lens : "lengths as measured") +
    "; spreads as measured (prompt length distribution, per-request hit, output length): only the means move" +
    (wi.touched.h ? "; hit " + mix.prefixHitRate + " stated (traffic.mix.prefixHitRate), sent with the prompt it nets" : "") + ".";
  const sent = "rate " + req.traffic.classes.critical.rate + " r/s, fleet " + JSON.stringify(req.fleet) + ", mix " +
    (Object.keys(mix).length ? JSON.stringify(mix) : "\"observed\"") + ", SLO " + req.slo.ttft.statistic + " " + panelSec(req.slo.ttft.target) +
    " / " + req.slo.tpot.statistic + " " + panelSec(req.slo.tpot.target);
  return {assume: a, sent};
}

// pvSliderView is one tied slider's view: its value, the live value, the
// limits, whether it was moved, moved by link or stopped at its limit, its
// note, and its lock where it is a request quantity.
function pvSliderView(wi, k) {
  const d = PANEL_TIE_DEFS[k], t = panelTied(wi.v), L = wi.last && wi.last.key ? wi.last : null;
  const lim = wi.limits[k];
  const locked = !!wi.locks[k], lockable = PANEL_TIE_REQUEST.includes(k);
  const isMoved = L && L.key === k && !L.blocked, isLinked = L && !L.blocked && L.linked.includes(k);
  const isHeld = L && !L.blocked && L.held.includes(k), isClamp = L && L.clamp === k && L.key !== k;
  const blocks = L && L.blocked && L.blocked.includes(k);
  const note = isClamp ? "at its limit: the slider you moved stopped here" : isLinked ? "moved by link · " + panelTieWhy(k, L.fixed) :
    isMoved ? (L.clamp === k ? "you moved this: it stopped at its limit" : "you moved this") : isHeld ? "held" + (locked ? " (locked)" : "") : blocks ? "locked: blocks the move" : "";
  const tone = isClamp || (isMoved && L.clamp === k) ? "clamp" : isLinked ? "linked" : "";
  const span = lim[1] - lim[0];
  const step = k === "h" ? 0.001 : k === "lambda" ? Math.max(0.01, +(span / 1000).toPrecision(1)) : Math.max(1, +(span / 1000).toPrecision(1));
  // A range input snaps its value to min + n*step: the grid starts at the
  // live value, so the thumb sits on it and a first touch does not move the
  // load (U sat 7.7 % off its live value; PAGE-AUDIT-9q, slider grid).
  const live = panelTied(wi.live)[k];
  const min = live != null && isFinite(live) && live >= lim[0] ? live - Math.floor((live - lim[0]) / step + 1e-9) * step : lim[0];
  // The hit slider marks the hits the window measured; outside them the
  // TTFT is refused or extrapolated, and the note says so.
  const hr = k === "h" ? wi.hitRange : null;
  const off = hr && (t.h < hr[0] - 0.0005 || t.h > hr[1] + 0.0005);
  const hitNote = hr ? (off ? "outside the hits measured (" + d.fmt(hr[0]) + "–" + d.fmt(hr[1]) + " %): the TTFT here is refused or extrapolated" :
    "measured " + d.fmt(hr[0]) + "–" + d.fmt(hr[1]) + " %") : "";
  const band = hr && span > 0 ? {lo: (hr[0] - min) / (lim[1] - min), hi: (hr[1] - min) / (lim[1] - min)} : null;
  // lambda, I and O take a typed value too, past the track (pvEntry); what
  // was typed and refused says why under it (entryErr).
  const typed = PANEL_TIE_TYPED.includes(k);
  const entryErr = typed && wi.entryErr ? wi.entryErr[k] || "" : "";
  return {k, id: "pvs-" + k, label: d.label, unit: d.unit, text: d.fmt(t[k]), liveText: d.fmt(live), value: t[k],
    min, max: lim[1], step, lockable, locked, note: note || hitNote, tone: tone || (off ? "clamp" : ""), flash: !!(isLinked || isClamp), band, off: !!off,
    entry: typed ? pvEntryText(k, t[k]) : null, entryErr};
}

// pvEntryText is a request quantity as its typed box holds it: a plain
// number, the rate to two decimals and a token count whole.
function pvEntryText(k, x) {
  if (x == null || !isFinite(x)) return "";
  return String(k === "lambda" ? Math.round(x * 100) / 100 : Math.round(x));
}

// pvCtxLen is the engines' context window in tokens (inputs term
// maxModelLen), or null where the inputs do not know it.
function pvCtxLen(inputs) {
  const t = inputs && (inputs.terms || []).find(x => x && x.name === "maxModelLen");
  return t && !t.refused && typeof t.value === "number" && t.value > 0 ? t.value : null;
}

// pvLockIcon is a lock's icon, shut or open.
function pvLockIcon(locked) {
  return `<svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><rect x="3" y="7" width="10" height="7" rx="1.5"></rect>` +
    `<path d="${locked ? "M5.5 7V5a2.5 2.5 0 0 1 5 0v2" : "M5.5 7V5a2.5 2.5 0 0 1 4.9-.7"}"></path></svg>`;
}

// pvHitBand marks the hits measured on the hit slider's track: its
// --blo and --bhi set through the element's style object, which the page's
// Content-Security-Policy allows where an inline style attribute is
// refused (TestPageLoadsNothingExternal). Set on every render, so the band
// follows the window as it lands. No band, no mark.
function pvHitBand(input, band) {
  if (!input) return;
  input.classList.toggle("hitband", !!band);
  if (!band || !input.style || !input.style.setProperty) return;
  input.style.setProperty("--blo", (100 * band.lo).toFixed(1) + "%");
  input.style.setProperty("--bhi", (100 * band.hi).toFixed(1) + "%");
}

// pvSliderHTML is a tied slider's markup.
function pvSliderHTML(s) {
  const D = PANEL_TIE_DEFS[s.k];
  const lock = s.lockable ? `<button type="button" class="lock" data-lock="${s.k}" aria-pressed="${s.locked}" ` +
    `aria-label="${esc((s.locked ? "Unlock " : "Lock ") + D.sym + (s.locked ? "" : ": hold it when a token slider moves"))}" ` +
    `title="${esc((s.locked ? "Unlock " : "Lock ") + D.sym)}">${pvLockIcon(s.locked)}</button>` : "";
  return `<div class="srow${s.flash ? " flash" : ""}" data-row="${s.k}"><div class="srowhead"><label for="${s.id}">${esc(s.label)} <span class="muted">live ${esc(s.liveText)}</span></label>` +
    `<div class="srowval"><span class="sval${s.tone ? " " + s.tone : ""}">${esc(s.text)}</span><span class="muted tiny">${esc(s.unit)}</span>${lock}</div></div>` +
    `<input id="${s.id}" data-tie="${s.k}" type="range" min="${s.min}" max="${s.max}" step="${s.step}" value="${s.value}"` +
    (s.band ? ` class="hitband"` : "") + `>` +
    (s.entry != null ? `<div class="sentryrow"><label class="muted tiny" for="${s.id}-n">or type</label>` +
      `<input id="${s.id}-n" class="sentry" data-entry="${s.k}" type="text" inputmode="decimal" autocomplete="off" value="${esc(s.entry)}" ` +
      `aria-invalid="${s.entryErr ? "true" : "false"}" aria-describedby="${s.id}-err" title="${esc("Type a value, past the slider if you like, and press Enter")}">` +
      `<span class="muted tiny">${esc(s.unit)}</span></div>` +
      `<div class="serr" id="${s.id}-err" role="alert">${esc(s.entryErr || "")}</div>` : "") +
    `<div class="snote${s.tone ? " " + s.tone : ""}">${esc(s.note || " ")}</div></div>`;
}

// pvCheckText says, in words, whether the seven sliders agree (C + U = λ·I
// and G = λ·O); pvCheckDetail is how closely, relative, for the hover.
function pvCheckText(v) {
  return pvCheckErr(v) < 1e-9 ? "The seven sliders agree: C + U = λ·I and G = λ·O." : "The sliders disagree: C + U or G is off λ·I or λ·O.";
}
function pvCheckDetail(v) {
  const err = pvCheckErr(v);
  return "identities hold to " + (err < 1e-15 ? "1e-15" : err.toExponential(1)) + " (relative)";
}
// pvCheckErr is the larger relative miss of C + U = λ·I and G = λ·O at v.
function pvCheckErr(v) {
  const t = panelTied(v);
  return Math.max(Math.abs(t.C + t.U - t.lambda * t.I) / Math.max(1, t.lI), Math.abs(t.G - t.lambda * t.O) / Math.max(1, t.G));
}

// ---- The DOM ----

const el = id => document.getElementById(id);

// pv is the page's state: the sources and the inputs loaded, the SLO, the
// traffic mode and tab, the Live answers (day plan, check, grid) and the
// crosshair, and the What-if sliders with their last answers.
const pv = {sources: null, inputs: null, slo: pvSLO(null), sloSet: false, mode: "requests", tab: "live", seq: 0, liveSeq: 0,
  day: null, bt: null, grid: null, btErr: null, live: null, hover: null, running: false, drag: null,
  wi: null, plan: null, planKey: "", planErr: "", planAsking: "", priceSeq: 0, priceAbort: null, wiHold: null, size: null, sizeKey: "", sizeNote: "", planMs: 0, planHeader: "",
  timer: 0, sizeTimer: 0, sizeAbort: null,
  choice: panelLoadChoice(pvStore), at: {}, atSeq: 0, atKey: "",
  ctlSet: panelLoadControllerSet(pvStore), ctlOwn: {}, liveAbort: null};

// pvLiveSignal aborts the Live window's reading in flight, if any, and
// returns the signal of the one that replaces it: an SLO change or new
// inputs stop the day plan the server is still pricing (the server stops
// on the cancel) rather than wait for an answer nothing will draw.
function pvLiveSignal() {
  if (pv.liveAbort) pv.liveAbort.abort();
  pv.liveAbort = typeof AbortController === "function" ? new AbortController() : null;
  return pv.liveAbort ? pv.liveAbort.signal : undefined;
}

// pvCtlSet is the switch set the day plan asks the replayed controller for
// on inputs: none where the source carries the controller's own figures.
function pvCtlSet(inputs) {
  return panelWantsReplay(inputs, pv.ctlOwn[panelSourceKey(inputs)], pvServerPolicy(), panelLineState(pv.choice).ctlReplay === "on") ? pv.ctlSet : "";
}

// pvServerPolicy is the policy the server replays the controller at
// (GET /v1/sources, controllerPolicy), null before the sources are read.
function pvServerPolicy() {
  return (pv.sources && pv.sources.controllerPolicy) || null;
}

// pvStore is the browser storage the choice of lines is remembered in: it
// may be missing or throw (a private window), and the panel draws the same
// without it (panelLoadChoice, panelSaveChoice).
function pvStore() { return typeof localStorage === "undefined" ? null : localStorage; }

// pvStatus writes the status line.
function pvStatus(text, error) {
  el("pvstatus").textContent = text;
  el("pvstatus").classList.toggle("error", !!error);
}

// pvErrWords is an error in the few words a reader acts on, and its full
// text for a click: a Grafana session the server's Grafana refused (401)
// is said once as what to do, never as the query and the address it
// failed on; any other error is its first line, cut at 160 characters.
function pvErrWords(e) {
  const msg = String((e && e.message) || e || "");
  if (/Grafana session ended/.test(msg) || (/\b401\b/.test(msg) && /grafana/i.test(msg))) {
    return {head: "Grafana session ended: paste a fresh cookie into the cookie file, then Retry (no restart needed)", detail: msg, grafana: true};
  }
  const first = msg.split("\n")[0];
  return first.length > 160 ? {head: first.slice(0, 157) + "...", detail: msg} : {head: first, detail: first === msg ? "" : msg};
}

// pvStatusFailed says what could not be read, in pvErrWords' few words,
// with a Retry button and the error in full behind a click.
function pvStatusFailed(what, e) {
  const w = pvErrWords(e);
  el("pvstatus").innerHTML = `${esc("Could not read " + what + ": " + w.head)} <button type="button" class="btn" data-retry="1">Retry</button>` +
    (w.detail ? `<details class="errdetail"><summary>details</summary>${esc(w.detail)}</details>` : "");
  el("pvstatus").classList.add("error");
}

// PV_FAILED is what a card or chart says once the window could not be
// read: nothing to draw until the Retry asks again.
const PV_FAILED = "could not read the window: see the status above, and Retry";

// pvRenderFailed draws the Live tab's frame after a failed read: every card
// and chart that waited for the window says it could not be read, the chip
// too, and the What-if tab holds no sliders without values.
function pvRenderFailed() {
  pv.failed = true;
  clearInterval(pv.waitTimer);
  el("pvkpis").innerHTML = pvWaitingCards(pv.slo).map(c => Object.assign(c, {value: "-", note: PV_FAILED})).map(pvKpiHTML).join("");
  el("pvreadout").innerHTML = "";
  if (!pv.inputs) el("pvmodel").innerHTML = `<option>-</option>`;
  el("pvtraffic").innerHTML = PV_TRAFFIC[pv.mode].map(s => { const d = pvDef(s.key);
    return `<div class="tcell"><div class="thead"><div><div class="tlabel">${esc(d.label)} <span class="muted">${esc(d.unit)}</span></div>` +
      pvSrcHTML(s) + `</div></div><div class="tbox"><div class="tna">${esc(PV_FAILED)}</div></div></div>`; }).join("");
  for (const [id, title] of [["pvlat-ttft", "TTFT: measured vs predicted"], ["pvlat-tpot", "TPOT: measured vs predicted"],
    ["pvrep-prefill", "Prefill replicas: running vs planned"], ["pvrep-decode", "Decode replicas: running vs planned"]]) {
    el(id).innerHTML = `<div class="lathead"><h2>${esc(title)}</h2></div><div class="waiting failed" data-failed="1">${esc(PV_FAILED)}</div>`;
  }
  for (const id of ["pvcap", "pvgrid", "pvwhy"]) el(id).innerHTML = `<div class="waiting failed" data-failed="1">${esc(PV_FAILED)}</div>`;
  el("pvchip").textContent = "could not read the source";
  pvRenderWhatIf();
}

// pvRetry asks again what failed: the inputs where none were read, then the
// Live window.
async function pvRetry() {
  pv.failed = false;
  if (!pv.inputs) {
    const asked = pvAsked();
    if (asked) await pvLoad(asked);
    if (!pv.inputs) return;
  }
  await pvReadLive();
}

// pvTheme follows ?theme=dark or light where the address asks for one, else
// the system's.
function pvTheme() {
  const m = /[?&#]theme=(dark|light)\b/.exec(location.search + location.hash);
  if (!m) return;
  el("pm").dataset.theme = m[1];
  document.body.classList.add(m[1]);
}

// pvStart lists the sources, follows replay mode where the server plays one
// back, else loads the first source it reads.
async function pvStart() {
  pvTheme();
  pvWire();
  pvRenderSLO();
  showBuildVersion(document);
  try {
    pv.sources = await api("GET", "v1/sources");
  } catch (e) {
    pvStatus("Could not list the sources: " + e.message, true);
    return;
  }
  const s = pv.sources;
  el("pvns").innerHTML = s.namespaces.map(n => `<option${n === s.namespace ? " selected" : ""}>${esc(n)}</option>`).join("");
  if (await replayStart(pvReplayPage(), s)) return;
  const asked = pvAsked();
  if (!asked) {
    pvStatus("This server reads no source: start it with --prometheus or --recordings.", true);
    return;
  }
  await pvLoad(asked);
  await pvReadLive();
}

// pvAsked is the source the panel opens on: the namespace picked on
// Prometheus, the last hour; else the first recording.
function pvAsked() {
  const s = pv.sources;
  if (s.prometheus) return {source: {kind: "prometheus", namespace: el("pvns").value || s.namespace}};
  if (s.recordings.length) return {source: {kind: "recording", name: s.recordings[0], cycle: 0}};
  return null;
}

// pvReplayPage is the panel's part of replay mode (replay.js, REPLAY_PAGE).
function pvReplayPage() {
  return {
    take() { el("pvns").disabled = true; },
    load: pvLoad,
    live: pvReadLive,
    redraw() { if (pv.day && !pv.drag) pvRenderLive(); },
  };
}

// pvLoad resolves a source (POST v1/inputs) and returns the cycle it
// loaded, or null where a later load overtook it. While it reads, the
// cards and charts say they wait for the window and the status ticks the
// time spent: a first read of a Prometheus window takes minutes.
async function pvLoad(asked) {
  const seq = ++pv.seq, kind = asked.source.kind, t0 = Date.now();
  const tick = () => {
    if (seq !== pv.seq) return;
    const secs = (Date.now() - t0) / 1000;
    pvStatus(pvLoadingText(kind, secs));
    pvTickWaiting(pvLoadingShort(kind === "prometheus" ? "Reading the Prometheus window" : "Reading the recording", secs));
  };
  if (!pv.inputs) {
    pv.failed = false;
    pvRenderWaiting();
    el("pvmodel").innerHTML = `<option>${esc(PV_READING)}</option>`;
  }
  tick();
  clearInterval(pv.loadTimer);
  pv.loadTimer = setInterval(tick, 1000);
  let inputs;
  try {
    inputs = await api("POST", "v1/inputs", asked);
  } catch (e) {
    if (seq === pv.seq) {
      clearInterval(pv.loadTimer);
      pvStatusFailed("the inputs", e);
      if (!pv.inputs) pvRenderFailed();
    }
    return null;
  }
  if (seq !== pv.seq) return null;
  clearInterval(pv.loadTimer);
  pv.failed = false;
  pvSetInputs(inputs);
  return inputs.source ? inputs.source.cycle : null;
}

// pvLoadingText is the status while a source's inputs are read: what is
// read, that a Prometheus window's first read (direct or through Grafana)
// can take a few minutes, and the time spent so far, m:ss.
function pvLoadingText(kind, secs) {
  return (kind === "prometheus" ?
    "Reading the Prometheus window (directly or through Grafana): the first read of a window can take a few minutes" :
    "Reading the recording") + " · " + pvClockOf(secs) + " elapsed";
}

// pvClockOf is a time spent as m:ss.
function pvClockOf(secs) {
  const s = Math.max(0, Math.floor(secs || 0));
  return Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0");
}

// pvLoadingShort is the cards' line while the window is read: what is
// read now, and the time spent on it, m:ss.
function pvLoadingShort(what, secs) {
  return what + " · " + pvClockOf(secs);
}

// PV_READING is what the Model list says until the source names a model.
const PV_READING = "reading…";

// pvBarHTML is the readout's indeterminate progress bar while the window
// is read, with line (what is read, the time spent) beside it.
function pvBarHTML(line) {
  return `<div class="pvbar" role="progressbar" aria-label="${esc(line || "reading the window")}" data-loading="1"><span></span></div>` +
    (line ? `<span class="pvbarline">${esc(line)}</span>` : "");
}

// pvTickWaiting writes line on each Live card still waiting for the
// window and beside the readout's bar; nothing once a day plan is drawn.
function pvTickWaiting(line) {
  if (pv.day || pv.failed) return;
  el("pvkpis").innerHTML = pvWaitingCards(pv.slo).map(c => Object.assign(c, {note: line})).map(pvKpiHTML).join("");
  el("pvreadout").innerHTML = pvBarHTML(line);
}

// PV_WAITING is what a card or chart says before the window is read.
const PV_WAITING = "waiting for the window";

// pvWaitingCards are the Live tab's cards before the window is read: each
// card's label, at the SLO on screen, and that it waits for the window.
function pvWaitingCards(slo) {
  return [{label: "Request rate"}, {label: "TTFT " + slo.ttftStat}, {label: "TPOT " + slo.tpotStat}, {label: "Replicas"}, {label: "Headroom"}]
    .map(c => Object.assign(c, {value: "…", unit: "", note: PV_WAITING, waiting: true}));
}

// pvWaitingHTML is a chart card's markup before the window is read.
function pvWaitingHTML(title) {
  return `<div class="lathead"><h2>${esc(title)}</h2></div><div class="waiting" data-waiting="1">${esc(PV_WAITING)}</div>`;
}

// pvRenderWaiting draws the Live tab's frame while the first inputs are
// read: the cards, the traffic charts and the latency and replica charts
// each saying they wait for the window, never a blank page.
function pvRenderWaiting() {
  el("pvkpis").innerHTML = pvWaitingCards(pv.slo).map(pvKpiHTML).join("");
  el("pvreadout").innerHTML = pvBarHTML("");
  el("pvtraffic").innerHTML = PV_TRAFFIC[pv.mode].map(s => { const d = pvDef(s.key);
    return `<div class="tcell"><div class="thead"><div><div class="tlabel">${esc(d.label)} <span class="muted">${esc(d.unit)}</span></div>` +
      pvSrcHTML(s) + `</div></div><div class="tbox"><div class="tna">${esc(PV_WAITING)}</div></div></div>`; }).join("");
  for (const [id, title] of [["pvlat-ttft", "TTFT: measured vs predicted"], ["pvlat-tpot", "TPOT: measured vs predicted"],
    ["pvrep-prefill", "Prefill replicas: running vs planned"], ["pvrep-decode", "Decode replicas: running vs planned"]]) el(id).innerHTML = pvWaitingHTML(title);
  for (const id of ["pvcap", "pvgrid", "pvwhy"]) el(id).innerHTML = `<div class="waiting">${esc(PV_WAITING)}</div>`;
}

// pvSetInputs takes new inputs: the header, the SLO where none was set
// here, and the answers of the inputs before dropped.
function pvSetInputs(inputs) {
  pv.inputs = inputs;
  pv.slo = pvNextSLO(inputs, pv.slo, pv.sloSet);
  pv.day = pv.bt = pv.grid = pv.live = pv.btErr = null;
  pv.at = {};
  pv.atKey = pv.atAsking = "";
  pvAtCache("");
  pv.atSeq++;
  pv.plan = pv.size = null;
  el("pvtitle").textContent = "Capacity · " + (inputs.model || "-");
  el("pvmodel").innerHTML = `<option>${esc(inputs.model || "-")}</option>`;
  const f = inputs.fleet;
  el("pvvar").innerHTML = `<option>all variants (model)</option>` + (f.prefill && f.prefill.variant ? `<option disabled>prefill · ${esc(f.prefill.variant)}</option>` : "") +
    (f.decode && f.decode.variant ? `<option disabled>decode · ${esc(f.decode.variant)}</option>` : "");
  if (inputs.namespace && ![...el("pvns").options].some(o => o.value === inputs.namespace)) {
    el("pvns").insertAdjacentHTML("afterbegin", `<option>${esc(inputs.namespace)}</option>`);
  }
  if (inputs.namespace) el("pvns").value = inputs.namespace;
  pvRenderSLO();
  pvRenderHead();
  pvRenderRead();
}

// pvRenderHead writes the chip under the title and the window's length.
function pvRenderHead() {
  const i = pv.inputs;
  if (!i) return;
  const src = i.source || {};
  const replayed = typeof replayActive === "function" && replayActive();
  const what = replayed ? "replay of " + src.name + (replay.st && replay.st.figuresAt ? ", the planner as of " + replayClock(replay.st.figuresAt) + " UTC" : "") :
    src.kind === "prometheus" ? "Prometheus" + (pvWindowSpan(pv.live) ? ", the last " + pvWindowSpan(pv.live) : "") : "recording " + (src.name || "");
  el("pvchip").textContent = (pv.tab === "live" ? "namespace " + (i.namespace || "-") + " · " + (i.fleet.prefill ? "P/D" : "decode only") + " · " : "starts from the live point · ") + what;
  el("pvbadge").textContent = replayed ? "REPLAY" : "MEASURED";
  const span = pvWindowSpan(pv.live);
  el("pvwindow").textContent = span ? (src.kind === "prometheus" && !replayed ? "Last " : "") + span : "";
}

// pvWindowSpan is the window the panel draws, as "1.1 h": the chip and the
// header both say it, from the buckets actually read; "" before the first.
function pvWindowSpan(live) {
  if (!live || !live.traffic || !live.traffic.length) return "";
  const win = (live.t1 - live.t0) / 3600;
  return (Number.isInteger(+win.toFixed(1)) ? win.toFixed(0) : win.toFixed(1)) + " h";
}

// pvRenderSLO writes the SLO bar from pv.slo.
function pvRenderSLO() {
  const s = pv.slo;
  for (const [id, cur] of [["pvttftstat", s && s.ttftStat], ["pvtpotstat", s && s.tpotStat]]) {
    const opts = PV_STAT_OPTIONS.includes(cur) || !cur ? PV_STAT_OPTIONS : PV_STAT_OPTIONS.concat([cur]);
    el(id).innerHTML = opts.map(o => `<option value="${esc(o)}"${o === cur ? " selected" : ""}>${esc(o)}</option>`).join("");
  }
  if (!s) return;
  if (document.activeElement !== el("pvttft")) el("pvttft").value = String(Math.round(s.ttftT * 1000));
  if (document.activeElement !== el("pvtpot")) el("pvtpot").value = String(Math.round(s.tpotT * 10000) / 10);
  el("pvslonote").textContent = "same on Live and What if · also set on each latency chart · " + (pv.sloSet ? PV_SLO_FROM.edited : s.from);
  el("pvslonote").title = pv.sloSet ? "" : (s.notes || []).join("; ");
  pvRenderBanner();
}

// pvBanner is what the banner over the tabs says: each refusal the day
// plan gives (dayplan refused[]: the role not sized, why, the hint and the
// effect, the detail on hover), then where each target on screen came
// from where it is not the policy's, the server's or the viewer's: the
// page's default (said plainly as not the policy's) or the measured
// window's. Empty where there is nothing to say.
function pvBanner(day, slo, plan) {
  const items = [];
  // The floor the banner names is the live point's, as Headroom reads it
  // (pvFloorOf), not the one bucket's the day plan's refusal quotes.
  const floor = pvFloorOf(plan);
  for (const r of (day && day.refused) || []) {
    const who = r.role ? r.role[0].toUpperCase() + r.role.slice(1) : "The plan";
    let detail = r.detail || "";
    if (r.reason === "TargetBelowFloor" && floor != null && /floor [0-9.]+ s/.test(detail)) {
      detail = detail.replace(/floor [0-9.]+ s/g, "floor " + panelSec(floor)) + " (the floor at the latest bucket, as Headroom reads it)";
    }
    items.push({tone: "bad", kind: "refused", reason: r.reason || "",
      head: who + " not sized" + (r.buckets ? " in " + r.buckets + " bucket" + (r.buckets === 1 ? "" : "s") : "") + " (" + panelPlain(r.reason || "refused") + ")",
      hint: r.hint || "", effect: r.effect || "", detail});
  }
  // Every bucket no count meets at the TPOT target is named, by time, with
  // why (PAGE-AUDIT-9q dev 17): the day plan's summary lists them.
  const s = (day && day.summary) || {};
  const at = ts => ts.map(t => String(t).slice(11, 16)).join(", ") + " UTC";
  if ((s.unreachable || []).length) {
    items.push({tone: "bad", kind: "floor", reason: "TargetBelowFloor", head: "Decode: no replica count meets the TPOT target at " + at(s.unreachable),
      hint: "the target is under the lowest TPOT measured, and more decode does not lower it", effect: "", detail: DAY_FLOOR_UNREACHABLE});
  }
  if ((s.unresolved || []).length) {
    // The reason is said on the banner, not only in its hover: the page
    // audit read these slots as left blank.
    items.push({tone: "bad", kind: "floor", reason: "TPOTPercentileUnresolved", head: "Decode: the TPOT target cannot be told met or missed at " + at(s.unresolved),
      hint: "the target lies within the TPOT histogram's bucket, or the line's own error, at the lowest TPOT measured: the data cannot resolve it, so no count is sized there",
      effect: "", detail: "the data cannot resolve the TPOT this close to the lowest measured (each bucket's tip says why)"});
  }
  if (slo && slo.src) {
    const notes = slo.notes || [];
    for (const k of ["ttft", "tpot"]) {
      const n = notes.find(x => x.startsWith(k.toUpperCase() + " "));
      if (!n) continue;
      if (slo.src[k] === "page") items.push({tone: "warn", kind: "slo", head: n});
      else if (slo.src[k] === "measured") items.push({tone: "info", kind: "slo", head: n});
    }
  }
  return items;
}

// pvLayoutText is an engine's layout (EngineInfo.layout) in one line:
// speculative decoding with its source, the parallel sizes and the GPUs
// they give a replica, the KV cache's dtype, the batch cap with its source,
// and the flags the planner read and maps to nothing. "" with none.
function pvLayoutText(l) {
  if (!l) return "";
  const spec = l.speculativeTokens > 0 ? `speculative k ${l.speculativeTokens} (${l.speculativeSource})` : "no speculative decoding (" + l.speculativeSource + ")";
  let par = `TP ${l.tensorParallel} × DP ${l.dataParallel}`;
  if (l.pipelineParallel > 1) par += ` × PP ${l.pipelineParallel}`;
  if (l.prefillContextParallel > 1) par += ` × PCP ${l.prefillContextParallel}`;
  par += ` = ${l.gpus} GPUs`;
  if (l.decodeContextParallel > 1) par += `, DCP ${l.decodeContextParallel}` + (l.dcpCommBackend ? ` (${l.dcpCommBackend})` : "") + " over those ranks";
  const parts = [spec, par, "KV " + l.kvCacheDtype, `max-num-seqs ${l.maxNumSeqs} (${l.maxNumSeqsSource})`];
  if (l.ignored && l.ignored.length) parts.push("flags not read: " + l.ignored.map(k => "--" + k.replace(/_/g, "-")).join(" "));
  return parts.join(", ");
}

// pvCaveats are what the figures on the page rest on that the source did
// not give, for the strip under the title: the day plan's banner (an
// unvalidated model), the self-check's status and line, each engine whose
// vLLM release is unknown or whose parameters are the release's defaults,
// each engine's layout (pvLayoutText), the replayed controller running with no ScaledObject floor or ceiling,
// and every input the inputs assumed (inputs.assumed). warn says it is
// one to read before acting.
function pvCaveats(inputs, day, bt) {
  const out = [];
  // The banner's fixed factors come from other recordings, at an assumed
  // prompt cv: with this window's own TTFT check read, the strip says that
  // check and the cv this window priced at instead (PAGE-AUDIT-9q dev 3/4).
  const chk = panelTTFTCheckFor(panelTTFTCheck(bt), null);
  if (day && day.banner) out.push({kind: "model", warn: true, text: chk ? pvTTFTCheckWords(chk, inputs) : day.banner});
  const sc = (day && day.selfCheck) || (inputs && inputs.selfCheck);
  // The status in words (PV_SC_WORDS), never its enum; the source's line
  // opens with its own "Self-check:" or "Self-check not run:", said once
  // here.
  const scLine = sc && sc.line ? String(sc.line).replace(/^\s*Self-check( not run)?:?\s*/i, "") : "";
  if (sc && sc.status) out.push({kind: "selfcheck", warn: sc.status !== "ok", text: "Self-check: " + (PV_SC_WORDS[sc.status] || sc.status) + (scLine ? ": " + scLine : "") + (sc.trust ? " " + sc.trust : "")});
  const fleet = (inputs && inputs.fleet) || {};
  for (const role of ["prefill", "decode"]) {
    const e = fleet[role] && fleet[role].engine;
    if (!e) continue;
    if (/release (unknown|not recorded)/.test(e.summary || "")) out.push({kind: "engine", warn: false, text: role + " engine: " + e.summary});
    const dflt = [["step budget", e.stepBudgetSource], ["memory share", e.gpuMemoryUtilizationSource], ["block size", e.blockSizeSource]].filter(x => x[1] === "default").map(x => x[0]);
    if (dflt.length) out.push({kind: "engine", warn: false, text: role + " engine: " + dflt.join(", ") + " defaulted (the release's defaults, not read from the engine's flags)"});
    const lay = pvLayoutText(e.layout);
    if (lay) out.push({kind: "layout", warn: false, text: role + " engine: " + lay});
  }
  const rep = day && day.controllerReplay;
  if (rep && rep.detail && /no ScaledObject floor or ceiling/.test(rep.detail)) out.push({kind: "keda", warn: false, text: "Controller replay: " + rep.detail});
  if (rep && rep.policy && rep.policy.words) out.push({kind: "policy", warn: rep.policy.source !== "file", text: "Controller replay: " + rep.policy.words});
  // The router's gate flow control is priced on: each parameter with its
  // source. Nothing given or recorded is one line, the defaults assumed; a
  // default beside read values, or a read the API refused, is one to read
  // first; the values your files or the cluster give are one line. An
  // assumed line naming the router says the same again: it is left to the
  // router lines whenever there are any.
  const router = (inputs && inputs.router) || [];
  for (const a of (inputs && inputs.assumed) || []) {
    if (router.length && /^router\b/i.test(a)) continue;
    out.push({kind: "assumed", warn: false, text: "Assumed: " + panelPlain(a)});
  }
  if (router.length && router.every(r => r.source === "default")) {
    out.push({kind: "router", warn: true, text: "Router gate: the router's defaults, assumed (queue 5, KV 0.8, TTL 60 s). " +
      "Give the panel your router configuration: --router-config"});
  } else {
    const plain = r => r.source !== "default" && !/read forbidden|^default/.test(r.sourceWords || "");
    const given = router.filter(plain);
    if (given.length) {
      out.push({kind: "router", warn: false, text: `Router configuration: ${given.length} parameter${given.length === 1 ? "" : "s"} read from your files or the cluster: ` +
        given.map(r => pvRouterLine(r).replace(/^Router /, "")).join("; ")});
    }
    for (const r of router.filter(r => !plain(r))) out.push({kind: "router", warn: r.source === "default" || /read forbidden/.test(r.sourceWords || ""), text: pvRouterLine(r)});
  }
  return out;
}

// pvTTFTCheckWords is this window's own TTFT check in words: how far the
// predicted TTFT reads from what the router measured, over how many steps,
// at the prompt cv this window priced, and that a low reading widens the
// TTFT band by it.
function pvTTFTCheckWords(c, inputs) {
  const o = (inputs && inputs.observed) || {};
  const cv = o.promptCV && o.promptCV.value != null ? o.promptCV.value : null;
  const way = c.bias < 1 ? panelPct(1 - c.bias) + " under" : c.bias > 1 ? panelPct(c.bias - 1) + " over" : "on";
  return `TTFT model UNVALIDATED. On this window's own check the ${c.stat} TTFT reads ${way} what the router measured ` +
    `(median over ${c.steps} step${c.steps === 1 ? "" : "s"}` + (c.steps < 3 ? ", indicative only" : "") + (c.p90Error != null ? `; 90th percentile error ${panelPct(c.p90Error)}` : "") + ")" +
    (cv != null ? `, at prompt cv ${panelShort(cv)}` : "") + "." +
    (c.bias < 1 ? " The TTFT bands are widened by it, toward safety." : "");
}

// PV_SC_WORDS is the self-check's status in words.
const PV_SC_WORDS = {ok: "held on this window's own steps", weak: "weak on this window", inconsistent: "inconsistent with this window", notRun: "not run on this window"};

// pvRouterLine is one router gate parameter in words: where it is (the EPP
// role, the stage, the detector), its value and its source (metric,
// cluster, provided, or default with its band and any read that failed).
function pvRouterLine(r) {
  const where = [r.role === "coordinator" ? "coordinator" : r.role ? r.role + " EPP" : "", r.stage ? "stage " + r.stage : "",
    r.detector ? "detector " + r.detector : ""].filter(Boolean).join(", ");
  return "Router" + (where ? " " + where : "") + ": " + r.param + " " + r.value + " (" + pvFlatSource(r.sourceWords || r.source || "unknown") + ")";
}

// pvFlatSource is a parameter's source words with no parentheses inside
// the line's own: "default (band; not read)" reads "default: band; not
// read" (REVIEW-9r m3: "(default (band; ...))").
function pvFlatSource(w) {
  return String(w).replace(/\s*\(/g, ": ").replace(/\)/g, "");
}

// pvCaveatsSummary is the strip's one line: how many caveats, how many to
// read first.
function pvCaveatsSummary(list) {
  const w = list.filter(c => c.warn).length;
  return list.length + " caveat" + (list.length === 1 ? "" : "s") + " on these figures" + (w ? " · " + w + " to read first" : "") + " (show)";
}

// pvRenderCaveats draws the strip under the title, collapsed.
function pvRenderCaveats() {
  const list = pvCaveats(pv.inputs, pv.day, pv.bt);
  el("pvcaveats").hidden = !list.length;
  el("pvcavsum").textContent = pvCaveatsSummary(list);
  el("pvcavlist").innerHTML = list.map(c => `<li class="${c.warn ? "warn" : ""}" data-caveat="${esc(c.kind)}">${esc(c.text)}</li>`).join("");
}

// pvBannerHTML is the banner's markup, escaped.
function pvBannerHTML(items) {
  return items.map(i => `<div class="bitem ${i.tone}" data-banner="${esc(i.kind)}"${i.detail ? ` title="${esc(i.detail)}"` : ""}><b>${esc(i.head)}</b>` +
    (i.hint ? ` <span>${esc(i.hint)}</span>` : "") + (i.effect ? ` <span class="beff">${esc(i.effect)}</span>` : "") +
    (i.detail ? `<details><summary>detail</summary>${esc(i.detail)}</details>` : "") + `</div>`).join("");
}

// pvRenderBanner draws the banner from the day plan and the SLO held.
function pvRenderBanner() {
  const items = pvBanner(pv.day, pv.slo, pvProvidedPlan(pv.grid));
  el("pvbanner").innerHTML = pvBannerHTML(items);
  el("pvbanner").hidden = !items.length;
  pvRenderCaveats();
}

// pvNextSLO is the SLO once inputs land: an SLO edited on the page (cur,
// edited) is kept, whatever the inputs or a later day plan say; else the
// inputs' (pvSLO). A day plan or a replay update never sets the SLO.
function pvNextSLO(inputs, cur, edited) {
  return edited && cur ? cur : pvSLO(inputs);
}

// pvSetSLO is the only writer of the SLO: the bar, the charts' statistic
// buttons and their target sliders. The charts follow at once; the answers
// priced at the SLO are asked again (pvSLOChanged).
function pvSetSLO(patch, settle) {
  if (!pv.slo) return;
  Object.assign(pv.slo, patch, {src: {ttft: "edited", tpot: "edited"}, from: PV_SLO_FROM.edited, notes: []});
  pv.sloSet = true;
  pvRenderSLO();
  pvRender();
  if (settle !== false) pvSLOChanged();
}

// pvSLOKey names an SLO: the statistics and targets that price a figure.
function pvSLOKey(s) {
  return s ? [s.ttftStat, s.ttftT, s.tpotStat, s.tpotT].join("|") : "";
}

// pvSLOChanged asks again what the SLO prices: the Live window (its
// suggested replicas and its grid) after a pause, and the What-if plan now.
let pvSLOTimer = 0;
function pvSLOChanged() {
  clearTimeout(pvSLOTimer);
  pv.sloMoved = true;
  for (const id of ["pvrep-prefill", "pvrep-decode"]) { const b = document.getElementById(id); if (b) b.classList.add("repricing"); }
  pvSLOTimer = setTimeout(() => { if (pv.inputs) pvReadLive(true); }, 250);
  pvSchedule(0);
}

// pvReadLive reads the Live window (panelReadLive), drawing each answer as
// it lands, then starts the What-if tab from its live point.
async function pvReadLive(sloOnly) {
  if (!pv.inputs) return;
  const inputs = pv.inputs, seq = ++pv.liveSeq, t0 = performance.now();
  const replayed = typeof replayActive === "function" && replayActive();
  // An SLO change re-prices only what the SLO prices (the suggested
  // replicas and the candidate fleets) in place: the measured series and the
  // check of the planner stay drawn and are not dimmed.
  const keep = sloOnly && (pv.bt || pv.btErr) ? {bt: pv.bt, err: pv.btErr} : null;
  const sloKey = pvSLOKey(pv.slo);
  const signal = pvLiveSignal(), ask = (m, p, b) => api(m, p, b, signal);
  pv.running = true;
  if (!keep) el("pvlive").classList.add("stale");
  // Until the first day plan lands the cards say what is read and for how
  // long, and the readout's bar keeps moving.
  clearInterval(pv.waitTimer);
  if (!pv.day) {
    const w0 = performance.now(), wtick = () => { if (seq === pv.liveSeq) pvTickWaiting(pvLoadingShort("Reading the day plan of the window", (performance.now() - w0) / 1000)); };
    wtick();
    pv.waitTimer = setInterval(wtick, 1000);
  }
  pvStatus(sloOnly === "controller" ? "Reading the day plan with the " + panelControllerSetLabel({set: pv.ctlSet}) + "..." :
    keep ? "Re-pricing the planner's figures, the latency at Planned and at Needed, and the candidate fleets at the new SLO..."
      : "Reading the live window: the day plan, then the check of the planner, then the candidate fleets...");
  try {
    const read = await panelReadLive({
      keepBt: keep,
      ask, dayReq: pvDayRequest(inputs, pv.slo, pvCtlSet(inputs)), btReq: pvBacktestRequest(inputs.inputsId, replayed), planBase: pvBase(inputs, pv.slo),
      hasPrefill: !!inputs.fleet.prefill, win: panelWin(inputs), ctx: panelCtx(pv.bt, inputs),
      clip: replayed ? live => replayClip(live, replayWindow(replay.st)) : null,
      current: () => pv.inputs === inputs && seq === pv.liveSeq,
      // With no day plan held, the latest complete bucket is drawn first:
      // the Live cards and the figures of now, while the whole window's
      // plan is priced. An SLO change keeps the window drawn instead.
      latest: pv.day ? null : d => {
        pv.day = d;
        pvRenderLive();
        pvRenderBanner();
        pvWiEnsure(inputs);
        pvStatus(`Read the latest bucket in ${((performance.now() - t0) / 1000).toFixed(1)} s; reading the rest of the window...`);
      },
      day: d => { pvTakeDay(d, inputs); pvWiEnsure(inputs); },
      dayNow: () => pv.day,
      hold: pvWiHold,
      bt: (b, err) => { pv.bt = b; pv.btErr = err; pvRenderLive(); pvRenderCaveats(); },
      grid: g => { g.sloKey = sloKey; pv.grid = g; pvRenderLive(); pvRenderBanner(); if (pv.tab !== "live") pvRender(); if (g.done) pvRegrid(inputs); },
    });
    if (!read) return;
    pvStatus(`Read the live window in ${((performance.now() - t0) / 1000).toFixed(1)} s.` + (pv.btErr ? " The check of the planner could not run: " + pvErrWords(pv.btErr).head : ""));
    pvWiEnsure(inputs);
  } catch (e) {
    if (seq === pv.liveSeq && !(e && e.name === "AbortError")) {
      pvStatusFailed("the live window", e);
      if (!pv.day) pvRenderFailed();
    }
  } finally {
    if (seq === pv.liveSeq) {
      clearInterval(pv.waitTimer);
      pv.running = false;
      el("pvlive").classList.remove("stale");
    }
  }
}

// pvWiEnsure starts the What-if tab from the live point as soon as a day
// plan of inputs is drawn (the latest bucket's comes first), without
// waiting for the whole window, the check or the candidate grid. A What-if
// the viewer moved is kept; one not moved is started again only where the
// live point moved, so a later day plan does not re-price the same start.
function pvWiEnsure(inputs) {
  if (pv.inputs !== inputs || !pv.live) return;
  // The hit range is the window's, not the user's: it is read again as the
  // window lands, moved sliders or not. Read off the first, latest-bucket
  // day plan alone it said "measured 95.7-95.7 %" (REVIEW-9r M3).
  if (pv.wi) pv.wi.hitRange = pvHitRange(pv.live);
  // So is the measured range of lambda, I and O, and the tracks follow it,
  // still holding the sliders where they stand.
  if (pv.wi) {
    pv.wi.dayRange = panelDayRange(pv.live.traffic);
    pv.wi.limits = panelTieLimits(pv.wi.live, pv.wi.dayRange, pv.wi.v);
  }
  if (pv.wi && pv.wi.moved) { pvRenderWhatIf(); return; }
  const next = pvWiStart(pv.live, inputs);
  if (!next) return;
  const same = pv.wi && JSON.stringify([pv.wi.live, pv.wi.liveFleet]) === JSON.stringify([next.live, next.liveFleet]);
  if (!same) pv.wi = next;
  pvRenderWhatIf();
  pvSchedule(0);
}

// pvTakeDay takes a day plan of inputs: draws it, prices the latency at
// its counts, and while the controller is replayed toward the cursor at the
// plan's SLO keeps the replica charts marked re-pricing and asks again
// (pvPollReplay).
function pvTakeDay(d, inputs) {
  pv.day = d;
  if (panelDayOwnController(d) && inputs.source) pv.ctlOwn[panelSourceKey(inputs)] = true;
  const pending = panelLive(d, null, {}).pending;
  const cls = pvPendingClass(pending, pv.sloMoved);
  for (const id of ["pvrep-prefill", "pvrep-decode"]) {
    const b = document.getElementById(id);
    if (!b) continue;
    b.classList.toggle("repricing", cls === "repricing");
    b.classList.toggle("replaying", cls === "replaying");
  }
  if (!pending) pv.sloMoved = false;
  pvRenderLive();
  pvRenderBanner();
  pvReadAtCounts();
  if (pending) pvPollReplay(inputs);
  else pvRegrid(inputs);
}

// pvPendingClass is how the replica charts are marked while the replayed
// controller has not reached the cursor: "replaying" on the first replay
// over the window, "repricing" once the SLO moved (moved), "" when it is
// caught up.
function pvPendingClass(pending, moved) {
  return !pending ? "" : moved ? "repricing" : "replaying";
}

// pvGridStale says the candidate fleets held were priced for other fleets
// than the latest bucket of live now names: a grid fully priced (done)
// while the replayed controller had not reached that bucket, so its
// suggested row was the provided fleet's, or a new bucket since. Never
// while the replay still runs (pending): it is asked again once done.
function pvGridStale(grid, live, hasPrefill, pending) {
  return !!(grid && grid.done && live && !pending && grid.key !== panelGridKey(live, hasPrefill));
}

// pvRegrid prices the candidate fleets again where the grid held is stale
// (pvGridStale), keeping it drawn until every new row is priced.
function pvRegrid(inputs) {
  const live = pvLiveNow(), hasPrefill = !!inputs.fleet.prefill;
  // A grid of another SLO is being priced again by the reading the SLO
  // change started (pvReadLive), not here.
  if (!pvGridStale(pv.grid, live, hasPrefill, live && live.pending) || pv.grid.sloKey !== pvSLOKey(pv.slo)) return;
  const key = panelGridKey(live, hasPrefill);
  if (pv.regridKey === key) return;
  pv.regridKey = key;
  const seq = pv.liveSeq, sloKey = pvSLOKey(pv.slo);
  const when = pvAtWords(pvLivePoint(live), live);
  pvStatus("Updating the candidate fleets for the planned fleet" + (when ? " at " + when : "") + "...");
  panelReadGrid({ask: api, planBase: pvBase(inputs, pv.slo), hasPrefill, ctx: panelCtx(pv.bt, inputs),
    current: () => pv.inputs === inputs && seq === pv.liveSeq && pv.regridKey === key,
    grid: g => {
      if (!g.done) return;
      g.sloKey = sloKey;
      pv.grid = g;
      pvRenderBanner();
      pv.regridKey = "";
      pvStatus("Updated the candidate fleets for the planned fleet" + (when ? " at " + when : "") + ".");
      pvRenderLive();
      if (pv.tab !== "live") pvRender();
    }}, live).catch(e => { pv.regridKey = ""; pvStatus("Could not re-price the candidate fleets: " + e.message, true); });
}

// PV_REPLAY_POLL_MS is how often the day plan is asked again while the
// controller is replayed at its SLO: the plan is cached on the server, so
// each ask reads only how far the replay has got.
const PV_REPLAY_POLL_MS = 1000;

// pvPollReplay asks the day plan of inputs again after PV_REPLAY_POLL_MS,
// unless a newer reading (an SLO change, a new snapshot) overtook it.
let pvReplayTimer = 0;
function pvPollReplay(inputs) {
  clearTimeout(pvReplayTimer);
  const seq = pv.liveSeq, signal = pv.liveAbort ? pv.liveAbort.signal : undefined;
  pvReplayTimer = setTimeout(async () => {
    if (pv.inputs !== inputs || seq !== pv.liveSeq) return;
    let d;
    try {
      d = await api("POST", "v1/dayplan", pvDayRequest(inputs, pv.slo, pvCtlSet(inputs)), signal);
    } catch (e) {
      if (seq === pv.liveSeq && !(e && e.name === "AbortError")) pvStatus("Could not read the controller's replay: " + e.message, true);
      return;
    }
    if (pv.inputs === inputs && seq === pv.liveSeq) pvTakeDay(d, inputs);
  }, PV_REPLAY_POLL_MS);
}

// pvLiveNow is the Live window from the answers held, cut at the replay
// cursor in replay mode.
function pvLiveNow() {
  let live = panelLive(pv.day, pv.bt, panelWin(pv.inputs));
  if (typeof replayActive === "function" && replayActive()) live = replayClip(live, replayWindow(replay.st));
  // The viewer's SLO, not the controller's configured one: the planner's
  // figure on auto is drawn beside the controller's (PANEL_PRESETS).
  if (live) live.sloSet = panelSLONotConfigured(pv.inputs && pv.inputs.policy, pv.sloSet);
  // The policy's own SLO, which the replayed controller's note says the
  // page's replaced (panelReplaySLONote).
  if (live) live.policy = (pv.inputs && pv.inputs.policy) || null;
  // What the controller was replayed over, which its note names.
  if (live) live.sourceKind = pvSourceKind();
  // The replayed controller's line, offered before its replay is read: it
  // is asked when the viewer turns it on (pvCtlSet).
  if (live && pv.inputs) live.replayOffered = panelReplayLineOffered(pv.inputs, pv.ctlOwn[panelSourceKey(pv.inputs)], pvServerPolicy());
  // Which check of the planner priced the latency at Serving.
  if (live) live.checkWords = typeof replayActive === "function" && replayActive() ? PV_CHECK_WORDS.replay : PV_CHECK_WORDS.split;
  // A replay still running is the first one over the window until the SLO
  // is moved: it is not re-pricing anything (panelRepricingNote).
  if (live) live.firstReplay = !pv.sloMoved;
  // The check of the planner failed: the cards say so, and read the day
  // plan's measured TTFT instead.
  if (live) live.checkFailed = !!pv.btErr;
  return live;
}

// pvRender draws the tab on screen.
function pvRender() {
  if (pv.tab === "live") pvRenderLive();
  else pvRenderWhatIf();
}

// pvSourceKind is the kind of source on screen: "prometheus" (live) or
// "recording".
function pvSourceKind() { return pv.inputs && pv.inputs.source && pv.inputs.source.kind === "prometheus" ? "prometheus" : "recording"; }

// pvPredRateWords names the rate the figure now at Serving (pred,
// panelPredictedNow) was priced at, as " at the measured 6.84 r/s", or ""
// where its plan carries none.
function pvPredRateWords(pred) {
  if (!pred || !(pred.rate > 0)) return "";
  return " at the " + (pred.rateFrom === "mean" ? "measured " : "sized ") + panelNum(pred.rate, "r/s") + " r/s";
}

// pvReadAtCounts prices the latency at Running, and at Planned and at
// Needed where they are not Running's (panelAtCountJobs), on POST /v1/plan
// at the SLO, one fit for all three, and draws
// the lines as the plans land. A newer reading (an SLO change, a new day
// plan) stops an older one; the lines held stay drawn until the new ones
// land, so an SLO change re-prices them in place.
async function pvReadAtCounts() {
  if (!pv.inputs || !pv.day) return;
  const live = pvLiveNow(), inputs = pv.inputs;
  const jobs = panelAtCountJobs(live, !!inputs.fleet.prefill);
  const key = pvSLOKey(pv.slo) + "#" + jobs.map(j => j.key).join(";");
  if (key === pv.atKey || key === pv.atAsking) return;
  const seq = ++pv.atSeq;
  // The plans of this SLO and inputs, priced or on the wire, are shared
  // with the reading this one supersedes: a newer day plan posts only the
  // fleets it adds. A new SLO or new inputs drop them and cut off on the
  // wire those no reading will use (pvAtCache).
  pvAtCache(pvSLOKey(pv.slo) + "#" + inputs.inputsId);
  pv.atAsking = key;
  const base = pvBase(inputs, pv.slo);
  const fresh = {};
  const at = await panelAtCountRead({ask: api, base, jobs, width: 4, signal: pv.atCache.signal, cache: pv.atCache.plans, hold: pvWiHold,
    current: () => seq === pv.atSeq && pv.inputs === inputs,
    progress: got => { Object.assign(fresh, got); pv.at = Object.assign({}, pv.at, fresh); pvRenderLive(); }});
  if (seq === pv.atSeq) pv.atAsking = "";
  if (at == null) return;
  pv.at = at;
  pv.atKey = key;
  pvRenderLive();
}

// pvAtCache is the at-count plans of key (an SLO and inputs): the ones
// held where the key is theirs, else a new set, the old one's plans still
// on the wire aborted.
function pvAtCache(key) {
  if (pv.atCache && pv.atCache.key === key) return pv.atCache;
  if (pv.atCache && pv.atCache.abort) pv.atCache.abort.abort();
  const abort = typeof AbortController === "function" ? new AbortController() : null;
  pv.atCache = {key, plans: new Map(), abort, signal: abort ? abort.signal : undefined};
  return pv.atCache;
}

// pvRenderLive draws the Live tab from the answers held.
function pvRenderLive() {
  if (!pv.day || !pv.inputs) return;
  const live = pv.live = pvLiveNow();
  pvRenderHead();
  if (pv.tab !== "live") return;
  const inputs = pv.inputs, ctx = panelCtx(pv.bt, inputs), hasPrefill = !!inputs.fleet.prefill;
  el("pvkpis").innerHTML = pvKpis(live, pv.slo, ctx, pv.grid, hasPrefill, pv.at).map(pvKpiHTML).join("");
  for (const m of ["requests", "tokens"]) el("pvmode-" + m).setAttribute("aria-pressed", String(pv.mode === m));
  el("pvgrouptitle").textContent = PV_GROUPS[pv.mode].title;
  el("pvgroupsub").textContent = PV_GROUPS[pv.mode].sub;
  const ticks = pvTicks(live.t0, live.t1, 4);
  const row = pv.hover != null ? panelNearest(live.traffic, pv.hover) : null;
  pv.charts = PV_TRAFFIC[pv.mode].map(s => pvTrafficChart(live, s, row));
  el("pvtraffic").innerHTML = pv.charts.map(c => pvTrafficHTML(c, ticks)).join("");
  const state = panelLineState(pv.choice), srcKind = pvSourceKind();
  el("pvpresets").innerHTML = `<span class="muted tiny">Show</span>` + Object.entries(PANEL_PRESETS).map(([k, p]) =>
    `<button type="button" data-preset="${k}" aria-pressed="${pv.choice.preset === k && !Object.keys(pv.choice.set).length}">${esc(p.label)}</button>`).join("") +
    (Object.keys(pv.choice.set).length ? `<span class="muted tiny">${esc(PANEL_PRESETS[pv.choice.preset].label)}, with your own toggles</span>` : "") +
    pvCtlChooser(live);
  for (const kind of ["ttft", "tpot"]) {
    const box = el("pvlat-" + kind);
    if (!pv.bt) {
      box.innerHTML = `<div class="lathead"><h2>${kind.toUpperCase()}: measured vs predicted</h2></div><p class="chartnote">` +
        esc(pv.btErr ? "the check of the planner could not run: " + pvErrWords(pv.btErr).head : "reading the check of the planner...") + `</p>`;
      continue;
    }
    const c = pvLatChart(live, kind, pv.slo, ctx, pv.drag && pv.drag.kind === kind && pv.drag.chart === "lat" ? pv.drag.yMax : null, state, pv.at);
    const buttons = PANEL_STATS.map(x => `<button type="button" data-stat="${kind}" data-value="${x}" aria-pressed="${x === c.stat}">${x}</button>`).join("");
    const nowFig = (c.pred ? (c.pred.prov ? `Predicted now at Serving${esc(pvPredRateWords(c.pred))} (the plan at the running count, at the measured load, one fit with Planned and Needed):${panelFigureHTML(c.pred.prov)}` :
      "Predicted now at Serving: pricing the plan at the running count...") : "") +
      (c.now ? `${c.pred ? " · " : ""}${esc(panelLine("check").label)} at its last judged step: ${panelFigureHTML(c.now.prov)}` : "");
    const tgt = ` <b class="tgtval">${esc(pvTargetText(kind, kind === "ttft" ? pv.slo.ttftT : pv.slo.tpotT))}</b>`;
    box.innerHTML = `<div class="lathead"><h2>${kind.toUpperCase()} ${esc(c.stat)}: measured vs predicted</h2>` +
      `<div class="stats" role="group" aria-label="${kind.toUpperCase()} statistic">${buttons}</div></div>` +
      pvChips(live, "lat", state, srcKind, `<span class="muted tiny">target${tgt}: drag the line or the slider</span>` +
        (c.overloaded ? `<span><span class="sw ovl"></span> no figure: overloaded (${c.overloaded} steps)</span>` : "") +
        (c.offScale ? `<span><span class="sw offscale"></span> off this scale (${c.offScale}): hover the mark for its value</span>` : "")) +
      `<div class="pvplot">` + c.markup + `<div class="ltip" data-tip="${kind}" hidden></div></div>` +
      `<div class="verdict ${c.tone}">${esc(c.verdict)}</div>` + (nowFig ? `<div class="chartnote">${nowFig}</div>` : "") +
      `<div class="chartnote">Predicted at Planned and at Needed: the planner's figure at those replica counts, drawn only where the count is not Serving's. ` +
      `Controller: ${esc(panelControllerLatencyNote(live))}.</div>`;
  }
  for (const role of ["prefill", "decode"]) {
    const box = el("pvrep-" + role);
    box.hidden = role === "prefill" && !hasPrefill;
    if (box.hidden) continue;
    const r = pvRepChart(live, role, state, srcKind);
    box.innerHTML = `<div class="lathead"><h2>${role[0].toUpperCase() + role.slice(1)} replicas: running vs planned</h2></div>` +
      pvChips(live, "rep", state, srcKind, `<span><span class="sw shade-short"></span> short</span><span><span class="sw shade-spare"></span> to spare</span>`) +
      `<div class="pvplot">` + r.markup + `<div class="ltip" data-tip="${role}" hidden></div></div>` +
      `<div class="verdict">${esc(r.note)}</div>` + `<div class="chartnote">${esc(panelControllerReplicasNote(live))}</div>`;
  }
  pvRenderCycles(live, hasPrefill);
  const at = pvLivePoint(live);
  el("pvcap").innerHTML = `<table class="ptab"><thead><tr><th>Role</th><th>Per replica</th><th>Busy now</th></tr></thead><tbody>` +
    pvCapacity(pv.grid, at, pv.slo, inputs).map(r => `<tr${r.title ? ` title="${esc(r.title)}"` : ""}><td>${esc(r.what)}</td><td>${esc(r.per)}</td><td>${esc(r.busy)}</td></tr>`).join("") +
    `</tbody></table>`;
  pvRenderGrid();
  el("pvwhy").innerHTML = pvWhy(live, inputs).map(r => `<div><span>${esc(r.k)}</span><span${r.tone ? ` class="${r.tone}"` : ""}>${esc(r.v)}</span></div>`).join("");
  el("pvfoot").textContent = "Traffic graphs: the planner's day plan of the source (POST /v1/dayplan), one bucket each " + PV_DAY_STEP + "; C and U are λ·I·h and λ·I·(1−h) of " +
    "each bucket's own λ, I and h. Measured: the router's, per step (POST /v1/backtest). The planner's check (part of the window): POST /v1/backtest, fitted on part of the window and judged against what was measured; it is never a count's prediction. " +
    (live.advisory ? "Needed and Planned: the planner's, the day plan's at the SLO (sized to your SLO); the dashed controller line is the replay at the default policy (dayplan buckets[].controllerReplayed), not a plan. " :
      live.controller ? "Needed and Planned come from the " + panelControllerSource(live, pvSourceKind()) + " (dayplan buckets[]." + (live.replayed ? "controllerReplayed" : "controller") + "); the planner's figure is the day plan's at the SLO. " :
      "Needed and Planned: the planner's, the day plan's at the SLO; the controller's are " + PANEL_NOT_ON_SOURCE + ". ") +
    "Predicted at Serving, at Planned and at Needed, and the grid: POST /v1/plan at each fleet, one fit, all at the rate the day plan sized each bucket for, " +
    "so they differ only by their count. Predicted at Serving, at the measured load: the same plan at each bucket's measured mean rate, drawn beside Measured and never compared with a count." +
    " The SLO bar, the charts' statistic buttons and their target sliders set one SLO, shared by both tabs.";
  pvShowCross(pv.hover);
}

// pvCtlChooser is the chooser of the replayed controller's switch set, on
// a recording the server replays the controller over: the set the day plan
// asked for pressed. Empty elsewhere.
function pvCtlChooser(live) {
  if (!panelReplayOffered(live)) return "";
  const cur = (live.replay && live.replay.set) || pv.ctlSet;
  return `<span class="vsep"></span><span class="muted tiny">Replay the</span><span role="group" aria-label="controller replayed" class="ctlsets">` +
    PANEL_CONTROLLER_SETS.map(s => `<button type="button" data-ctlset="${s.key}" aria-pressed="${s.key === cur}">${esc(s.label)}</button>`).join("") + `</span>`;
}

// pvRenderGrid draws the candidate fleets.
function pvRenderGrid() {
  const g = pv.grid, box = el("pvgrid");
  if (!g) { box.innerHTML = `<p class="chartnote">pricing the candidate fleets after the check...</p>`; return; }
  if (g.rate == null) { box.innerHTML = `<p class="chartnote">No bucket of the window served traffic: nothing to price the fleets at.</p>`; return; }
  const foot = panelFoot();
  const named = Object.assign({}, g, {rows: g.rows.filter(r => r.cand.labels.length)});
  const rows = pvGridRows(named, pv.slo, foot);
  const cut = panelGridCutWords(g), going = panelGridProgressWords(g);
  box.innerHTML = (going ? `<p class="chartnote" id="pvgridprogress">${esc(going)}</p>` : "") + `<table class="ptab small"><caption class="chartnote">each fleet at ${esc(panelPricedRateWords(g.rate, g.rateFrom, g.mean))}, at the latest bucket as the day plan prices it · ` +
    `priced by the planner; the controller's own grid is ${esc(PANEL_NOT_ON_SOURCE)}</caption>` +
    `<thead><tr><th>Replicas P / D</th><th>TTFT ${esc(pv.slo.ttftStat)}</th><th>TPOT ${esc(pv.slo.tpotStat)}</th><th>Max r/s at SLO</th><th>Verdict</th></tr></thead><tbody>` +
    rows.map(r => r.error ? `<tr><td>${esc(r.fleet)}</td><td colspan="4">${esc(r.error)}</td></tr>` :
      `<tr><td>${esc(r.fleet)}</td><td class="${r.ttftTone}">${r.ttft}</td><td class="${r.tpotTone}">${r.tpot}</td><td${r.maxTitle ? ` title="${esc(r.maxTitle)}"` : ""}>${esc(r.max)}</td>` +
      `<td class="${r.verdictTone}" title="${esc(r.title)}">${esc(r.verdict)}</td></tr>`).join("") + `</tbody></table>` +
    pvGridMatrix(g, pv.inputs) + (cut ? `<p class="chartnote" id="pvgridcut">${esc(cut)}</p>` : "") + foot.html();
}

// pvGridCost is a fleet's cost: its GPUs where the inputs state both
// roles' GPUs per replica, else its replicas.
function pvGridCost(fleet, inputs) {
  const f = (inputs && inputs.fleet) || {};
  const gp = f.prefill && f.prefill.gpusPerReplica, gd = f.decode && f.decode.gpusPerReplica;
  const gpus = gd > 0 && (!fleet.prefill || gp > 0);
  return {value: gpus ? fleet.prefill * (gp || 0) + fleet.decode * gd : fleet.prefill + fleet.decode, unit: gpus ? "GPUs" : "replicas"};
}

// pvGridCheapest is the key of the cheapest fleet of the grid that meets
// the SLO at its rate (pvGridCost; ties to fewer prefill), "" where none.
function pvGridCheapest(grid, inputs) {
  let best = null;
  for (const r of grid.rows || []) {
    if (r.error || !r.meets) continue;
    const c = pvGridCost(r.cand.fleet, inputs).value;
    if (!best || c < best.c || (c === best.c && r.cand.fleet.prefill < best.r.cand.fleet.prefill)) best = {c, r};
  }
  return best ? best.r.cand.key : "";
}

// pvGridMatrix is the grid's fleets as a prefill-by-decode matrix: each cell
// says meets or misses and the most it serves at the SLO, the labelled
// fleets are tagged, the cheapest fleet that meets is marked, and a pair
// not priced (left out by the budget, or not landed yet) is a dot.
function pvGridMatrix(grid, inputs) {
  const rows = (grid.rows || []).filter(r => r.cand && r.cand.fleet);
  if (rows.length < 2) return "";
  const ps = [...new Set(rows.map(r => r.cand.fleet.prefill))].sort((a, b) => b - a);
  const ds = [...new Set(rows.map(r => r.cand.fleet.decode))].sort((a, b) => a - b);
  const pAll = ps.length ? Array.from({length: ps[0] - ps[ps.length - 1] + 1}, (_, i) => ps[0] - i) : [];
  const dAll = ds.length ? Array.from({length: ds[ds.length - 1] - ds[0] + 1}, (_, i) => ds[0] + i) : [];
  const at = new Map(rows.map(r => [r.cand.key, r]));
  const cheapest = pvGridCheapest(grid, inputs);
  const tag = {provided: "R", suggested: "S", [PANEL_GRID_PLANNER]: "PL", [PANEL_GRID_SETTLED]: "ST"};
  const cell = (p, d) => {
    const r = at.get(p + "/" + d);
    if (!r) return `<td class="muted" title="${esc(p + " / " + d)}: not priced">·</td>`;
    const tags = r.cand.labels.map(l => tag[l] || l).join(" ");
    const cost = pvGridCost(r.cand.fleet, inputs);
    if (r.error) return `<td class="bad" title="${esc(r.cand.key + ": could not price: " + r.error)}">?</td>`;
    const word = r.meets ? "meets" : r.saturated ? "misses" : r.max == null ? "no figure" : "misses";
    const most = r.saturated ? "saturated" : r.limit && r.limit.value != null ? r.limit.text : r.maxText;
    const best = r.cand.key === cheapest;
    return `<td class="${r.meets ? "good" : "bad"}${best ? " gridbest" : ""}" data-fleet="${esc(r.cand.key)}" title="${esc(p + " prefill / " + d + " decode · " + cost.value + " " + cost.unit + " · " + r.verdict + (r.cand.labels.length ? " · " + r.cand.labels.join(", ") : "") + (best ? " · the cheapest that meets" : ""))}">` +
      `${best ? "★ " : ""}${esc(word === "meets" ? "✓" : word === "misses" ? "✗" : "–")} ${esc(most || "")}${tags ? ` <span class="tiny">${esc(tags)}</span>` : ""}</td>`;
  };
  const head = (grid.rows.some(r => r.cand.fleet.prefill > 0) ? "P \\ D" : "pods");
  return `<div class="gridwrap"><table class="ptab small gridmatrix" id="pvgridmatrix"><caption class="chartnote">every pair around the provided (R), suggested (S) and planner's (PL) fleets` +
    (rows.some(r => r.cand.labels.includes(PANEL_GRID_SETTLED)) ? `, and the settled fleet (ST) while fewer serve` : "") + `: ` +
    `✓ meets or ✗ misses the SLO at the rate, with the most r/s it serves there; ★ the cheapest that meets` +
    (cheapest ? ` (${esc(cheapest)}, ${esc(String(pvGridCost(at.get(cheapest).cand.fleet, inputs).value))} ${esc(pvGridCost(at.get(cheapest).cand.fleet, inputs).unit)})` : ": none meets") + `</caption>` +
    `<thead><tr><th>${esc(head)}</th>${dAll.map(d => `<th>${d}</th>`).join("")}</tr></thead><tbody>` +
    pAll.map(p => `<tr><th>${p}</th>${dAll.map(d => cell(p, d)).join("")}</tr>`).join("") + `</tbody></table></div>`;
}

// pvShowCross puts the crosshair at t on every Live chart (null hides it),
// with the dot on each traffic line, and writes the readout and the values.
function pvShowCross(t) {
  const live = pv.live;
  if (!live) return;
  const row = t == null ? null : panelNearest(live.traffic, t);
  const shown = row || pvLivePoint(live);
  const ro = pvReadout(live, pv.mode, shown, row != null);
  el("pvreadout").innerHTML = `<b>${esc(ro.at)}</b>` + ro.items.map(i => `<span>${esc(i.sym)} <b>${esc(i.val)}</b> ${esc(i.unit)}</span>`).join("");
  const f = row ? (row.t - live.t0) / Math.max(live.t1 - live.t0, 1) : null;
  for (const c of pv.charts || []) {
    const box = document.querySelector(`[data-tbox="${c.key}"]`);
    if (!box) continue;
    const cross = box.querySelector(".tcross"), dot = box.querySelector(".tdot");
    const v = row ? row[c.key] : null;
    cross.style.display = row ? "block" : "none";
    if (row) cross.style.left = (f * 100).toFixed(3) + "%";
    dot.style.display = row && c.has && v != null && isFinite(v) ? "block" : "none";
    if (row && c.has && v != null && isFinite(v)) {
      dot.style.left = (f * 100).toFixed(3) + "%";
      dot.style.top = c.yOf(v).toFixed(2) + "%";
    }
    const d = pvDef(c.key);
    const val = document.querySelector(`[data-val="${c.key}"]`);
    if (val) val.textContent = shown && shown[c.key] != null && isFinite(shown[c.key]) ? d.fmt(shown[c.key]) : "-";
  }
  for (const svg of document.querySelectorAll("#pvcharts svg.chart")) {
    const line = svg.querySelector(".pcross");
    if (!line) continue;
    if (!row) { line.setAttribute("visibility", "hidden"); continue; }
    const x = (40 + f * 590).toFixed(1);
    line.setAttribute("x1", x);
    line.setAttribute("x2", x);
    line.setAttribute("visibility", "visible");
  }
  // The tooltip lists every line of the chart at the cursor, hidden ones
  // too, and which counts are the same there.
  const state = panelLineState(pv.choice);
  for (const tip of document.querySelectorAll("#pvcharts .ltip")) {
    tip.hidden = !row || tip.closest(".card").id !== pv.hoverChart;
    if (tip.hidden) continue;
    if (!row) continue;
    const k = tip.dataset.tip, lat = k === "ttft" || k === "tpot";
    const o = lat ? {chart: "lat", kind: k, stat: k === "ttft" ? pv.slo.ttftStat : pv.slo.tpotStat, target: k === "ttft" ? pv.slo.ttftT : pv.slo.tpotT, at: pv.at} :
      {chart: "rep", role: k, at: pv.at, slo: pv.slo};
    const tt = panelTooltip(live, t, Object.assign(o, {state, sourceKind: pvSourceKind()}));
    tip.innerHTML = `<b>${esc(pvClock(tt.t, live.t1, live.step))}</b>` + tt.items.map(i =>
      `<div class="${i.hidden ? "hid" : ""}" data-tip-line="${i.key}"><span>${esc(i.label)}${i.hidden ? " (hidden)" : ""}</span><b>${esc(i.value)}</b></div>`).join("") +
      (tt.notes.length ? `<div class="eq">${esc(tt.notes.join(" · "))}</div>` : "");
    tip.classList.toggle("right", f > 0.55);
  }
}

// pvHoverT is the time under the pointer on a Live chart, or null.
function pvHoverT(e) {
  const live = pv.live;
  if (!live) return null;
  const tbox = e.target.closest("[data-tbox]");
  if (tbox) {
    const r = tbox.getBoundingClientRect();
    return live.t0 + Math.max(0, Math.min(1, (e.clientX - r.left) / r.width)) * (live.t1 - live.t0);
  }
  const svg = e.target.closest("#pvcharts svg.chart");
  if (!svg) return null;
  const r = svg.getBoundingClientRect();
  const F = svg.dataset.chart === "lat" ? PV_LAT : {vbX: 0, vbW: 640};
  const x = F.vbX + (e.clientX - r.left) / r.width * F.vbW;
  if (x < 40 || x > 630) return null;
  return live.t0 + (x - 40) / 590 * (live.t1 - live.t0);
}

// pvDragValue is the target under the pointer on a chart's y scale.
function pvDragValue(e, svg, kind) {
  const F = svg.dataset.chart === "lat" ? PV_LAT : PV_WI;
  const r = svg.getBoundingClientRect();
  const y = (e.clientY - r.top) / r.height * F.vbH;
  const yc = Math.max(F.py0, Math.min(F.py1, y));
  return pvRoundTarget(kind, (F.py1 - yc) / (F.py1 - F.py0) * +svg.dataset.ymax);
}

// pvWireDrag wires the target sliders of the charts under root: press or
// drag the thumb, the track or the line, or the arrow keys on the thumb. A
// drag holds the chart's y scale (pv.drag.yMax) while it lasts; the
// window follows the pointer, since the chart is drawn again under it.
function pvWireDrag(root) {
  root.addEventListener("pointerdown", e => {
    const part = e.target.closest("[data-drag]");
    if (!part) return;
    const svg = part.ownerSVGElement || part.closest("svg");
    const kind = part.dataset.drag;
    pv.drag = {kind, chart: svg.dataset.chart, yMax: +svg.dataset.ymax};
    e.preventDefault();
    pvSetSLO({[kind === "ttft" ? "ttftT" : "tpotT"]: pvDragValue(e, svg, kind)}, false);
  });
  root.addEventListener("keydown", e => {
    const part = e.target.closest(".thumb[data-drag]");
    if (!part) return;
    const m = {ArrowUp: 1, ArrowRight: 1, ArrowDown: -1, ArrowLeft: -1, PageUp: 10, PageDown: -10}[e.key];
    if (!m) return;
    e.preventDefault();
    const kind = part.dataset.drag, key = kind === "ttft" ? "ttftT" : "tpotT";
    pvSetSLO({[key]: pvRoundTarget(kind, pv.slo[key] + m * (kind === "ttft" ? 0.05 : 0.001))});
    const again = document.querySelector(`#${pv.tab === "live" ? "pvcharts" : "pvwcharts"} .thumb[data-drag="${kind}"]`);
    if (again) again.focus();
  });
}

// PANEL_TABS are the panel's tabs, in order.
const PANEL_TABS = ["live", "whatif"];

// panelTabKey is the tab a key moves to from tab in the tab list (arrow
// keys wrap, Home and End go to the ends), null for any other key: with a
// roving tabindex only the selected tab takes Tab, so the arrows are how a
// keyboard reaches the other.
function panelTabKey(tab, key) {
  const i = PANEL_TABS.indexOf(tab), n = PANEL_TABS.length;
  if (i < 0) return null;
  const to = {ArrowRight: (i + 1) % n, ArrowLeft: (i + n - 1) % n, Home: 0, End: n - 1}[key];
  return to == null ? null : PANEL_TABS[to];
}

// pvShowTab shows a tab.
function pvShowTab(tab) {
  pv.tab = tab;
  el("pvlive").hidden = tab !== "live";
  el("pvwhatif").hidden = tab !== "whatif";
  for (const t of ["live", "whatif"]) {
    el("pvtab-" + t).setAttribute("aria-selected", String(t === tab));
    el("pvtab-" + t).tabIndex = t === tab ? 0 : -1;
  }
  el("pvwindow").hidden = tab !== "live";
  el("pvexample").hidden = el("pvreset").hidden = tab !== "whatif";
  pvRenderHead();
  pvRender();
}

// ---- What if: the DOM ----

// pvRenderWhatIf draws the What-if tab from the sliders and the answers.
function pvRenderWhatIf() {
  const wi = pv.wi;
  if (pv.tab !== "whatif") return;
  const ready = !!(wi && pv.inputs);
  el("pvwiflex").hidden = !ready;
  el("pvwiwait").hidden = ready;
  if (!ready) {
    el("pvwiwait").textContent = pv.failed ? "The What-if tab starts from the live point: " + PV_FAILED + "." :
      "The What-if tab starts from the latest bucket as soon as its day plan is read (the first answer the Live tab draws).";
    return;
  }
  const inputs = pv.inputs, hasPrefill = !!inputs.fleet.prefill;
  el("pvrp").closest(".field").hidden = !hasPrefill;
  el("pvrp").max = String(Math.max(10, 2 * wi.liveFleet.prefill));
  el("pvrd").max = String(Math.max(20, 2 * wi.liveFleet.decode));
  el("pvrp").value = String(wi.fleet.prefill);
  el("pvrd").value = String(wi.fleet.decode);
  el("pvrpv").textContent = String(wi.fleet.prefill);
  el("pvrdv").textContent = String(wi.fleet.decode);
  const cap = panelTieCaption(wi.last, wi.v, wi.locks);
  el("pvcaption").textContent = cap.text + (wi.from ? " Starts from " + wi.from + "." : "") + (wi.note ? " " + wi.note + "." : "");
  el("pvcaption").className = "caption " + cap.tone;
  pvRenderSliders(wi);
  el("pvcheck").textContent = pvCheckText(wi.v);
  el("pvcheck").title = pvCheckDetail(wi.v);
  // Only the answer to the sliders as they stand is drawn in the cards:
  // while the newest request is on the wire they say so, and a failure says
  // why. The graphs keep the last answer, dimmed, until the new one lands:
  // a wait note in their place closed them under the pointer at every
  // move of a slider or a target thumb, and moved the page.
  const plan = pvWiFresh(), size = pvWiSizeFresh();
  const drawn = plan || (pv.planErr ? null : pv.plan);
  const waitWords = pv.planErr ? "not priced: " + pv.planErr : "re-pricing the sliders...";
  // The cards sit above the graphs: one wait card in place of four made
  // the page shorter above them while a move was priced, so the graphs
  // jumped up and back. They keep their height until the answer lands.
  const kpis = el("pvwkpis");
  if (plan) kpis.style.minHeight = "";
  else if (!kpis.style.minHeight && kpis.offsetHeight) kpis.style.minHeight = kpis.offsetHeight + "px";
  kpis.innerHTML = plan ? pvWiKpis(plan, pv.slo, wi, size, panelCtx(pv.bt, inputs)).map(pvKpiHTML).join("") :
    pvKpiHTML({label: "What-if", value: pv.planErr ? "not priced" : "pricing", unit: "", tone: pv.planErr ? "bad" : "", note: waitWords});
  // Past what the window measured the answer is the model carried beyond
  // its data: said under the sliders, never refused. It sits there, not
  // above the graphs, so that showing it moves neither the graphs nor the
  // fleet sliders.
  const beyond = panelTieMeasured(wi.v, wi.dayRange);
  el("pvwextrap").hidden = !beyond;
  el("pvwextrap").textContent = beyond ? "Warning: " + beyond + "." : "";
  // The live point is the provided fleet's plan from the grid, which is
  // re-priced after an SLO change: until the grid of this SLO lands it is not
  // drawn, so it never sits off the curve at an old statistic or target.
  const gridNow = pv.grid && pv.grid.sloKey === pvSLOKey(pv.slo);
  const prow = gridNow && pv.grid.rows ? pv.grid.rows.find(r => r.cand.labels.includes("provided") && r.plan) : null;
  const sizeFleet = size && size.answer ? size.answer.fleet : null;
  const charts = drawn ? ["ttft", "tpot"].map(kind => pvWiChart({kind, wi, slo: pv.slo, plan: drawn, sugPlan: size && size.answer ? size.answer.plan : null,
    livePlan: prow ? prow.plan : null, mode: pv.mode, sizeFleet, sizeNote: pv.sizeNote,
    yFrozen: pv.drag && pv.drag.chart === "wi" && pv.drag.kind === kind ? pv.drag.yMax : null})) : [];
  el("pvwlattitle").textContent = pv.mode === "requests" ? "Latency against request rate" : "Latency against token rate";
  el("pvwlatrange").textContent = pv.mode === "requests" ?
    `x: ${panelFixed(0.3 * wi.v.lambda, 1)} to ${panelFixed(1.6 * wi.v.lambda, 1)} r/s (0.3x to 1.6x the slider rate) · at ${hasPrefill ? wi.fleet.prefill + " prefill, " : ""}${wi.fleet.decode} decode` :
    `x: 0.3x to 1.6x the slider load, at its shape · at ${hasPrefill ? wi.fleet.prefill + " prefill, " : ""}${wi.fleet.decode} decode`;
  el("pvwcharts").classList.toggle("stale", !plan && !!drawn);
  el("pvwcharts").setAttribute("aria-busy", String(!plan));
  el("pvwcharts").title = !plan && drawn ? waitWords + " The graphs show the last answer until then." : "";
  el("pvwcharts").innerHTML = !drawn ? `<p class="chartnote">${esc(waitWords)}</p>` : charts.map((c, i) => {
    const kind = i ? "tpot" : "ttft";
    const stat = kind === "ttft" ? pv.slo.ttftStat : pv.slo.tpotStat;
    const buttons = PANEL_STATS.map(x => `<button type="button" data-stat="${kind}" data-value="${x}" aria-pressed="${x === stat}">${x}</button>`).join("");
    return `<div class="wchart"><div class="lathead"><div><h2>${esc(c.title)}</h2><div class="sub">${esc(c.sub)}</div></div>` +
      `<div class="stats" role="group" aria-label="${kind.toUpperCase()} statistic">${buttons}</div></div>` +
      (c.axes ? `<div class="axes" role="group" aria-label="${kind.toUpperCase()} x axis"><span class="muted tiny">x axis</span>${c.axes}</div>` : "") + c.markup +
      `<div class="legend"><span><span class="sw ser"></span>${esc(c.setText)}</span><span><span class="sw sug"></span>${esc(c.sugText)}</span>` +
      `<span><span class="sw dot"></span>${esc(c.nowText)}</span><span><span class="sw dia"></span>${esc(c.liveText)}</span>` +
      `<span><span class="sw ring"></span>${esc(c.maxText)}</span>` +
      (c.offScale ? `<span><span class="sw offscale"></span> off this scale (${c.offScale}): hover the mark for its value</span>` : "") + `</div></div>`;
  }).join("");
  el("pvwsweep").hidden = pv.mode !== "tokens";
  el("pvwsweep").textContent = `Sweeping load at the current shape: input ${panelFixed(wi.v.I, 0)} tok/req, hit ${(wi.v.h * 100).toFixed(1)}%, output ${panelTokens(wi.v.O)} tok/req. ` +
    "A token rate here is the request rate times tokens per request, so these are the request-rate curves relabelled.";
  el("pvneed").innerHTML = pvNeed(plan, size, wi, hasPrefill, size ? pv.sizeNote : pv.sizeNote && /^could not/.test(pv.sizeNote) ? pv.sizeNote : "sizing").map(r => `<div><span>${esc(r.k)}</span><span>${esc(r.v)}</span></div>`).join("");
  const req = pvWiRequest(pvBase(inputs, pv.slo), wi, inputs);
  const a = pvAssume(wi, req);
  const open = !!(el("pvassume").querySelector && el("pvassume").querySelector("details[open]"));
  el("pvassume").innerHTML = `<div><b>Assumptions:</b> ${esc(a.assume)}</div>` +
    `<div>The tab prices the sliders on the planner, the same pricing code as the controller, and keeps the seven values consistent. ` +
    `The controller's own figures are ${esc(PANEL_NOT_ON_SOURCE)}.</div>` +
    `<details class="devdetails"${open ? " open" : ""}><summary>Details for developers</summary>` +
    `<div><b>Sent to the planner:</b> POST /v1/plan ${esc(a.sent)}` + (pv.planMs ? ` · ${esc(panelTiming(pv.planMs, pv.planHeader))}` : "") + `</div>` +
    `<div>The set fleet is priced on POST /v1/plan, the fleet the load needs on POST /v1/size; the API takes the request form only. ` +
    `Sliders: ${esc(pvCheckDetail(wi.v))}.</div></details>`;
}

// pvRenderSliders draws the seven sliders: built once for a start and a
// mode, then updated in place, so that the slider held is never replaced
// under the pointer. A row the link moved flashes, then fades.
function pvRenderSliders(wi) {
  const box = el("pvsliders");
  const shape = pv.mode + "|" + wi.limits.lambda.join(",") + "|" + wi.limits.I.join(",") + "|" + wi.limits.O.join(",");
  if (box.dataset.shape !== shape || !box.querySelector("[data-row]")) {
    const groups = [{title: "REQUESTS", sub: "lock = hold when a token slider moves", keys: PANEL_TIE_REQUEST}, {title: "TOKENS", sub: "tokens per second", keys: ["C", "U", "G"]}];
    if (pv.mode === "tokens") groups.reverse();
    box.innerHTML = groups.map(g => `<div class="sgroup"><div class="sgrouphead"><div>${g.title}</div><div class="muted tiny">${esc(g.sub)}</div></div>` +
      g.keys.map(k => pvSliderHTML(pvSliderView(wi, k))).join("") + `</div>`).join("");
    box.dataset.shape = shape;
  }
  const flashed = [];
  for (const k of PANEL_TIE_KEYS) {
    const s = pvSliderView(wi, k), row = box.querySelector(`[data-row="${k}"]`);
    if (!row) continue;
    const val = row.querySelector(".sval"), note = row.querySelector(".snote"), input = row.querySelector("input");
    val.textContent = s.text;
    val.className = "sval" + (s.tone ? " " + s.tone : "");
    note.textContent = s.note || " ";
    note.className = "snote" + (s.tone ? " " + s.tone : "");
    if (input.min !== String(s.min)) input.min = String(s.min);
    pvHitBand(input, s.band);
    if (document.activeElement !== input || wi.anchorKey !== k) input.value = String(s.value);
    // The typed box follows the slider, except while it is typed in or
    // holds a value refused (left as typed, beside why).
    const entry = row.querySelector("input[data-entry]"), err = row.querySelector(".serr");
    if (entry) {
      if (document.activeElement !== entry && !s.entryErr) entry.value = s.entry;
      entry.setAttribute("aria-invalid", s.entryErr ? "true" : "false");
    }
    if (err) err.textContent = s.entryErr || "";
    const lock = row.querySelector("button[data-lock]");
    if (lock) {
      lock.setAttribute("aria-pressed", String(s.locked));
      lock.setAttribute("aria-label", (s.locked ? "Unlock " : "Lock ") + PANEL_TIE_DEFS[k].sym + (s.locked ? "" : ": hold it when a token slider moves"));
      lock.innerHTML = pvLockIcon(s.locked);
    }
    if (s.flash) flashed.push(row);
  }
  for (const r of flashed) r.classList.add("flash");
  clearTimeout(pv.flashTimer);
  pv.flashTimer = setTimeout(() => { for (const r of flashed) r.classList.remove("flash"); }, 60);
}

// pvSchedule asks the What-if plan after ms. The newest request wins: a
// move cuts off the plan on the wire (pvPrice), and only the answer to the
// sliders as they stand is drawn (pvWiFresh).
function pvSchedule(ms) {
  clearTimeout(pv.timer);
  pv.timer = setTimeout(pvPrice, ms);
}

// pvWiKey is the What-if plan request as a key: an answer is drawn only
// where its key is the sliders' now.
function pvWiKey(inputs, slo, wi) {
  return inputs && wi ? JSON.stringify(pvWiRequest(pvBase(inputs, slo), wi, inputs)) : "";
}

// pvWiFresh is the What-if plan held where it answers the sliders as they
// stand (its request is pvWiKey's now), else null: an answer to an older
// slider state, or one that failed, is never drawn beside the new sliders.
function pvWiFresh() {
  return pv.plan && pv.planKey && pv.planKey === pvWiKey(pv.inputs, pv.slo, pv.wi) ? pv.plan : null;
}

// pvWiSizeFresh is the size held where it answers the sliders as they
// stand, else null.
function pvWiSizeFresh() {
  if (!pv.size || !pv.inputs || !pv.wi) return null;
  return pv.sizeKey === JSON.stringify(pvWiSizeRequest(pvBase(pv.inputs, pv.slo), pv.wi, pv.inputs)) ? pv.size : null;
}

// pvWiHold is what the Live tab's background plans (the lines at the
// counts, the candidate grid) wait on before each plan they post: the
// What-if plan on the wire, so a slider is priced ahead of them.
function pvWiHold() {
  return pv.wiHold || null;
}

// pvPrice prices the sliders (POST /v1/plan), then sizes the load (POST
// /v1/size) after a pause. A newer call aborts the plan on the wire; an
// answer is kept only where it is the newest call's, with the request it
// answers (planKey), and a failure clears the answer held rather than
// leave an older one beside the sliders.
async function pvPrice() {
  if (!pv.inputs || !pv.wi) return;
  const inputs = pv.inputs, t0 = performance.now();
  const req = pvWiRequest(pvBase(inputs, pv.slo), pv.wi, inputs), key = JSON.stringify(req);
  if (pv.plan && pv.planKey === key) return;
  if (pv.priceAbort) pv.priceAbort.abort();
  const ctl = pv.priceAbort = typeof AbortController === "function" ? new AbortController() : null;
  const seq = pv.priceSeq = (pv.priceSeq || 0) + 1;
  let release = null;
  pv.wiHold = new Promise(r => { release = r; });
  pv.planErr = "";
  pv.planAsking = key;
  pvRenderWhatIf();
  try {
    const p = await api("POST", "v1/plan", req, ctl ? ctl.signal : undefined);
    if (seq !== pv.priceSeq || inputs !== pv.inputs) return;
    pv.plan = p;
    pv.planKey = key;
    pv.planMs = performance.now() - t0;
    pv.planHeader = apiLast.serverTiming;
    pvRenderWhatIf();
    clearTimeout(pv.sizeTimer);
    pv.sizeTimer = setTimeout(pvSize, 400);
  } catch (e) {
    if (seq !== pv.priceSeq || (e && e.name === "AbortError")) return;
    pv.plan = null;
    pv.planKey = "";
    pv.planErr = pvErrWords(e).head;
    pvStatus("Could not price the sliders: " + pv.planErr, true);
    pvRenderWhatIf();
  } finally {
    if (seq === pv.priceSeq) {
      pv.planAsking = "";
      pv.wiHold = null;
    }
    release();
  }
}

// pvSize sizes the slider load: the fleet it needs and the plan there (the
// faint curve). A newer one cancels it; the answer keeps the request it
// answers (sizeKey), and is drawn only beside those sliders.
async function pvSize() {
  if (!pv.inputs || !pv.wi) return;
  if (pv.sizeAbort) pv.sizeAbort.abort();
  const ctl = pv.sizeAbort = new AbortController(), inputs = pv.inputs;
  const req = pvWiSizeRequest(pvBase(inputs, pv.slo), pv.wi, inputs), key = JSON.stringify(req);
  pv.sizeNote = "sizing";
  pv.sizeStarted = Date.now();
  // The need card counts the seconds while the search runs.
  if (pv.sizeTimer) clearInterval(pv.sizeTimer);
  pv.sizeTimer = setInterval(() => {
    if (ctl !== pv.sizeAbort || pv.sizeNote !== "sizing") { clearInterval(pv.sizeTimer); pv.sizeTimer = 0; return; }
    const el = document.getElementById("pvneed");
    if (el && pv.wi) pvRenderWhatIf();
  }, 5000);
  pvRenderWhatIf();
  try {
    const s = await api("POST", "v1/size", req, ctl.signal);
    if (ctl !== pv.sizeAbort || inputs !== pv.inputs) return;
    pv.size = s;
    pv.sizeKey = key;
    pv.sizeNote = pvSizeNote(s);
  } catch (e) {
    if (e.name === "AbortError") return;
    pv.size = null;
    pv.sizeKey = "";
    pv.sizeNote = "could not size: " + pvErrWords(e).head;
  }
  pvRenderWhatIf();
}

// pvMove moves one tied slider to x (panelTieMove): a drag is solved from
// the state it started in, so the result does not depend on how many input
// events it produced.
function pvMove(key, x) {
  const wi = pv.wi;
  if (!wi) return;
  const base = wi.anchorKey === key && wi.anchor ? wi.anchor : Object.assign({}, wi.v);
  const m = panelTieMove(base, key, x, wi.locks, wi.limits);
  wi.anchor = base;
  wi.anchorKey = key;
  wi.last = Object.assign({key}, m);
  wi.entryErr = {};
  if (m.v) {
    for (const q of ["I", "h"]) if (Math.abs(m.v[q] - wi.live[q]) > 1e-9) wi.touched[q] = true;
    wi.v = m.v;
    wi.moved = true;
    pvSchedule(120);
  }
  pvRenderWhatIf();
}

// pvEntry takes a value typed beside the lambda, I or O slider. One the
// planner takes moves the slider there by the tie (panelTieMove), within
// PANEL_TIE_LIMITS rather than the track, and the tracks widen to hold it;
// one it does not take is left as typed with why under it, and nothing
// moves: never a value clamped in silence.
function pvEntry(key, text) {
  const wi = pv.wi;
  if (!wi || !PANEL_TIE_TYPED.includes(key)) return;
  const e = panelTieEntry(key, text, wi.v, pvCtxLen(pv.inputs));
  if (e.err) {
    wi.entryErr = Object.assign({}, wi.entryErr, {[key]: e.err});
    pvRenderWhatIf();
    return;
  }
  const base = Object.assign({}, wi.v);
  const m = panelTieMove(base, key, e.x, wi.locks, PANEL_TIE_LIMITS);
  wi.anchor = wi.anchorKey = null;
  wi.last = Object.assign({key}, m);
  wi.entryErr = {};
  if (m.v) {
    for (const q of ["I", "h"]) if (Math.abs(m.v[q] - wi.live[q]) > 1e-9) wi.touched[q] = true;
    wi.v = m.v;
    wi.moved = true;
    wi.limits = panelTieLimits(wi.live, wi.dayRange, wi.v);
    pvSchedule(0);
  }
  pvRenderWhatIf();
}

// pvExample is the sticky note's move from the live point: U to 1.5 times
// its live value, with the default locks.
function pvExample() {
  if (!pv.wi) return;
  const wi = pv.wi;
  wi.v = Object.assign({}, wi.live);
  wi.fleet = Object.assign({}, wi.liveFleet);
  wi.locks = {lambda: false, I: false, h: false, O: true};
  wi.anchor = wi.anchorKey = null;
  wi.touched = {};
  pvMove("U", 1.5 * panelTied(wi.live).U);
}

// pvWire wires the page's controls.
function pvWire() {
  el("pvstatus").onclick = e => { if (e.target && e.target.closest && e.target.closest("[data-retry]")) pvRetry(); };
  for (const t of PANEL_TABS) {
    el("pvtab-" + t).onclick = () => pvShowTab(t);
    el("pvtab-" + t).onkeydown = e => {
      const to = panelTabKey(t, e.key);
      if (!to) return;
      e.preventDefault();
      pvShowTab(to);
      el("pvtab-" + to).focus();
    };
  }
  for (const m of ["requests", "tokens"]) {
    el("pvmode-" + m).onclick = () => {
      pv.mode = m;
      for (const x of ["requests", "tokens"]) el("pvmode-" + x).setAttribute("aria-pressed", String(pv.mode === x));
      pvRender();
    };
  }
  el("pvttft").onchange = () => { const v = +el("pvttft").value; if (v > 0) pvSetSLO({ttftT: v / 1000}); };
  el("pvtpot").onchange = () => { const v = +el("pvtpot").value; if (v > 0) pvSetSLO({tpotT: v / 1000}); };
  el("pvttftstat").onchange = () => pvSetSLO({ttftStat: el("pvttftstat").value});
  el("pvtpotstat").onchange = () => pvSetSLO({tpotStat: el("pvtpotstat").value});
  el("pvns").onchange = async () => {
    if (typeof replayActive === "function" && replayActive()) return;
    pv.wi = null;
    await pvLoad(pvAsked());
    await pvReadLive();
  };
  window.addEventListener("pointermove", e => {
    const d = pv.drag;
    if (!d) return;
    const svg = document.querySelector(`svg[data-chart="${d.chart}"][data-kind="${d.kind}"]`);
    if (!svg) return;
    svg.dataset.ymax = String(d.yMax);
    pvSetSLO({[d.kind === "ttft" ? "ttftT" : "tpotT"]: pvDragValue(e, svg, d.kind)}, false);
  });
  const dragEnd = () => {
    if (!pv.drag) return;
    pv.drag = null;
    pvRender();
    pvSLOChanged();
  };
  window.addEventListener("pointerup", dragEnd);
  window.addEventListener("pointercancel", dragEnd);
  for (const root of [el("pvcharts"), el("pvwcharts")]) {
    pvWireDrag(root);
    root.addEventListener("click", e => {
      const b = e.target.closest("button[data-stat]");
      if (b) pvSetSLO({[b.dataset.stat === "ttft" ? "ttftStat" : "tpotStat"]: b.dataset.value});
      const a = e.target.closest("button[data-axis]");
      if (a && pv.wi) {
        pv.wi[a.dataset.axis === "ttft" ? "ttftAxis" : "tpotAxis"] = a.dataset.key;
        pvRenderWhatIf();
      }
    });
  }
  const view = el("pvlive");
  // The presets and the legend chips choose the lines; the choice is
  // remembered where the browser lets it be (panelSaveChoice), and the
  // panel draws the same where it does not.
  view.addEventListener("click", e => {
    // The switch set the controller is replayed with: remembered where the
    // browser lets it be, and the day plan asked again with it.
    const cs = e.target.closest("button[data-ctlset]");
    if (cs) {
      if (cs.dataset.ctlset === pv.ctlSet && pv.live && pv.live.replay && pv.live.replay.set === pv.ctlSet) return;
      pv.ctlSet = cs.dataset.ctlset;
      panelSaveControllerSet(pvStore, pv.ctlSet);
      if (pv.inputs) pvReadLive("controller");
      return;
    }
    const p = e.target.closest("button[data-preset]"), l = e.target.closest("button[data-line]");
    if (!p && !l) return;
    const hadReplay = !!pvCtlSet(pv.inputs || {});
    pv.choice = p ? panelChoosePreset(p.dataset.preset) : panelToggleLine(pv.choice, l.dataset.line);
    panelSaveChoice(pvStore, pv.choice);
    // The replayed controller's line turned on where its replay was not
    // asked: the day plan is asked again with it.
    if (pv.inputs && !hadReplay && pvCtlSet(pv.inputs)) {
      pvReadLive("controller");
      return;
    }
    pvRenderLive();
  });
  view.addEventListener("pointermove", e => {
    if (pv.drag) return;
    const t = pvHoverT(e);
    if (t == null && !e.target.closest("[data-tbox], #pvcharts svg.chart")) return;
    pv.hover = t;
    const card = e.target.closest("#pvcharts .card");
    pv.hoverChart = card ? card.id : "";
    pvShowCross(t);
  });
  view.addEventListener("pointerleave", () => { pv.hover = null; pvShowCross(null); });
  el("pvsliders").addEventListener("input", e => {
    const k = e.target.dataset.tie;
    if (k) pvMove(k, +e.target.value);
  });
  // A typed value is taken on Enter or on leaving the box, not each key.
  el("pvsliders").addEventListener("change", e => {
    const k = e.target.dataset && e.target.dataset.entry;
    if (k) pvEntry(k, e.target.value);
  });
  el("pvsliders").addEventListener("click", e => {
    const b = e.target.closest("button[data-lock]");
    if (!b || !pv.wi) return;
    const k = b.dataset.lock, wi = pv.wi;
    wi.locks[k] = !wi.locks[k];
    wi.anchor = wi.anchorKey = null;
    wi.last = {lock: k, on: wi.locks[k]};
    pvRenderWhatIf();
  });
  const fleet = (id, role) => {
    el(id).oninput = () => {
      if (!pv.wi) return;
      pv.wi.fleet[role] = Math.max(1, Math.round(+el(id).value));
      pv.wi.moved = true;
      pvRenderWhatIf();
      pvSchedule(120);
    };
  };
  fleet("pvrp", "prefill");
  fleet("pvrd", "decode");
  el("pvexample").onclick = pvExample;
  el("pvreset").onclick = () => {
    if (!pv.live || !pv.inputs) return;
    pv.wi = pvWiStart(pv.live, pv.inputs);
    pvRenderWhatIf();
    pvSchedule(0);
  };
}

if (typeof document !== "undefined" && document.addEventListener) document.addEventListener("DOMContentLoaded", pvStart);

// The window's read, and its refresh. The server answers a Prometheus
// window again, without reading it, while it is read and for its
// freshSeconds after (read.freshSeconds: a minute, or the capture step
// where longer); a later ask reads only the cycles since the last read.
// Refresh asks at once, and auto-refresh, off by default, every 5 minutes.

// PV_AUTO_REFRESH_MS is auto-refresh's period.
const PV_AUTO_REFRESH_MS = 5 * 60 * 1000;

// pvSpan is a span in seconds in words: "40 s", "12 min", "1.5 h".
function pvSpan(secs) {
  const s = Math.max(0, Math.round(+secs || 0));
  if (s < 90) return s + " s";
  if (s < 90 * 60) return Math.round(s / 60) + " min";
  return (s / 3600).toFixed(1).replace(/\.0$/, "") + " h";
}

// pvReadText is what the header says of the window's read (source.read):
// how long ago, and how much of the window was held and how much read;
// "" for a source with no read (a recording).
function pvReadText(read, nowMs) {
  if (!read || !read.at) return "";
  const ago = pvSpan((nowMs - Date.parse(read.at)) / 1000);
  const how = read.cachedSeconds > 0 ?
    "from cache" + (read.fromDisk ? " on disk" : "") + ", " + pvSpan(read.cacheAgeSeconds) + " old + " + pvSpan(read.fetchedSeconds) + " fetched" :
    "read in full, " + pvSpan(read.fetchedSeconds);
  return "read " + ago + " ago · " + how;
}

// pvLearnedText is what the header says of the learned state a live window
// was read from (source.learned): "learned state: warm from <anchor>, N
// cycles", or "learned state: cold"; "" for a source with none.
function pvLearnedText(learned) {
  if (!learned) return "";
  if (!learned.warm) return "learned state: cold";
  const from = learned.from ? new Date(learned.from).toISOString().slice(0, 16).replace("T", " ") + " UTC" : "?";
  return "learned state: warm from " + from + ", " + (learned.cycles || 0) + " cycles";
}

// pvRenderRead writes the read's and the learned state's labels, and shows
// Refresh, auto-refresh and Load learned state on a Prometheus window only.
function pvRenderRead() {
  const src = (pv.inputs && pv.inputs.source) || {};
  const live = src.kind === "prometheus" && !(typeof replayActive === "function" && replayActive());
  el("pvread").textContent = live ? pvReadText(src.read, Date.now()) : "";
  el("pvlearned").textContent = live ? pvLearnedText(src.learned) : "";
  el("pvrefresh").hidden = el("pvautolabel").hidden = el("pvloadstate").hidden = el("pvexportstate").hidden = !live;
}

// pvStateError is an Error from a learned-state answer: the status, the
// server's reason code and its message, which a reader acts on.
function pvStateError(status, statusText, doc) {
  const e = new Error(status + ": " + ((doc && doc.error) || statusText));
  e.status = status;
  e.reason = (doc && doc.reason) || "";
  e.detail = (doc && doc.error) || statusText || "";
  return e;
}

// pvPostState posts a learned state file (POST v1/state/import, gzip as
// saved): the state loaded, or an Error with the server's reason
// (pvStateError).
async function pvPostState(path, body) {
  const resp = await fetch(path, {method: "POST", headers: {"Content-Type": "application/gzip"}, body});
  let doc = null;
  try { doc = await resp.json(); } catch (e) { doc = null; }
  if (!resp.ok) throw pvStateError(resp.status, resp.statusText, doc);
  return doc;
}

// PV_IMPORT_CONFIRM is the query the page adds to replace the current
// learned state with an older file once the reader confirmed it.
// TODO: the server's parameter name for this is not settled yet; "confirm=1"
// is the page's guess until POST /v1/state/import names one.
const PV_IMPORT_CONFIRM = "confirm=1";

// pvOlderState says the server refused a state file as older than the
// window's current state, and waits for a confirmation to replace it: a
// 409, or a reason or message that says older.
function pvOlderState(e) {
  return !!e && (e.status === 409 || /older/i.test(e.reason || "") || /older than/i.test(e.detail || e.message || ""));
}

// pvConfirm asks the reader to confirm msg; false where the page cannot ask.
function pvConfirm(msg) {
  return typeof confirm === "function" ? !!confirm(msg) : false;
}

// pvLoadState loads the learned state file chosen for the window's model:
// the server checks it, and the window's next read starts warm from it. A
// file older than the current state is loaded only once the reader
// confirms the server's warning. A file refused says why, and the window
// learns cold.
async function pvLoadState(file) {
  if (!file || !pv.inputs) return;
  const path = "v1/state/import" + (pv.inputs.model ? "?model=" + encodeURIComponent(pv.inputs.model) : "");
  pvStatus("Loading the learned state " + (file.name || "") + ": the server replays it");
  try {
    const body = await file.arrayBuffer();
    let l;
    try {
      l = await pvPostState(path, body);
    } catch (e) {
      if (!pvOlderState(e)) throw e;
      const warn = e.detail || "the file is older than the learned state the window holds now";
      if (!pvConfirm("Replace the current learned state with an older one?\n\n" + warn)) {
        pvStatus("Kept the current learned state: " + warn);
        return;
      }
      l = await pvPostState(path + (path.includes("?") ? "&" : "?") + PV_IMPORT_CONFIRM, body);
    }
    pvStatus("Learned state loaded: " + pvLearnedText(l).replace(/^learned state: /, "") + "; the next read of the window starts from it" +
      (l && l.warning ? ". " + l.warning : ""));
  } catch (e) {
    pvStatus("The learned state is refused, and the window learns cold: " + e.message, true);
  }
}

// pvExportPath is the address of the learned state of the window on
// screen: GET v1/state/export with its namespace and model.
function pvExportPath(inputs) {
  const q = [];
  if (inputs && inputs.namespace) q.push("namespace=" + encodeURIComponent(inputs.namespace));
  if (inputs && inputs.model) q.push("model=" + encodeURIComponent(inputs.model));
  return "v1/state/export" + (q.length ? "?" + q.join("&") : "");
}

// pvFetchState fetches the learned state at path: the file and its name,
// or an Error with the server's reason (pvStateError).
async function pvFetchState(path) {
  const resp = await fetch(path);
  if (!resp.ok) {
    let doc = null;
    try { doc = await resp.json(); } catch (e) { doc = null; }
    throw pvStateError(resp.status, resp.statusText, doc);
  }
  const m = /filename="?([^";]+)"?/.exec(resp.headers.get("Content-Disposition") || "");
  return {blob: await resp.blob(), name: m ? m[1] : "learned-state.json.gz"};
}

// pvSaveFile hands the browser blob to save as name.
function pvSaveFile(blob, name) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

// pvExportState saves the window's learned state as a file, to load later
// with Load learned state. A refusal (a 400: no state learned yet, or the
// model not found) says the server's reason in words, never a bare status.
async function pvExportState() {
  if (!pv.inputs) return;
  pvStatus("Exporting the learned state...");
  try {
    const f = await pvFetchState(pvExportPath(pv.inputs));
    pvSaveFile(f.blob, f.name);
    pvStatus("Learned state saved as " + f.name + ". Load it later with Load learned state.");
  } catch (e) {
    const why = e && e.detail ? e.detail : String((e && e.message) || e);
    pvStatus("Could not export the learned state: " + why + (e && e.status ? " (the server answered " + e.status + ")" : ""), true);
  }
}

// pvRefresh asks the window again (POST v1/inputs): an answer with the
// same inputs id is the window as read, and only its label moves; a new
// one is taken, and the Live tab read again on it.
async function pvRefresh() {
  if (pv.refreshing || !pv.inputs || pvSourceKind() !== "prometheus") return;
  const asked = pvAsked();
  if (!asked) return;
  const seq = ++pv.seq, before = pv.inputs.inputsId;
  pv.refreshing = true;
  el("pvrefresh").disabled = true;
  pvStatus("Refreshing the window: only the cycles since the last read are read");
  try {
    const inputs = await api("POST", "v1/inputs", asked);
    if (seq !== pv.seq) return;
    if (inputs.inputsId === before) {
      pv.inputs = inputs;
      pvRenderRead();
      pvStatus("The window is as read " + pvSpan((Date.now() - Date.parse((inputs.source.read || {}).at || 0)) / 1000) + " ago: nothing new to read yet");
      return;
    }
    pvSetInputs(inputs);
    await pvReadLive();
  } catch (e) {
    if (seq === pv.seq) pvStatus("Could not refresh the window: " + e.message, true);
  } finally {
    pv.refreshing = false;
    el("pvrefresh").disabled = false;
  }
}

// pvAutoRefresh turns auto-refresh on or off.
function pvAutoRefresh(on) {
  clearInterval(pv.autoTimer);
  pv.autoTimer = on ? setInterval(pvRefresh, PV_AUTO_REFRESH_MS) : 0;
}

// pvRefreshWire wires Refresh and auto-refresh, and keeps the read's age
// current.
function pvRefreshWire() {
  el("pvrefresh").onclick = pvRefresh;
  el("pvauto").checked = false;
  el("pvauto").onchange = () => pvAutoRefresh(el("pvauto").checked);
  el("pvloadstate").onclick = () => el("pvstatefile").click();
  el("pvexportstate").onclick = pvExportState;
  el("pvstatefile").onchange = () => {
    const f = el("pvstatefile").files && el("pvstatefile").files[0];
    el("pvstatefile").value = "";
    pvLoadState(f);
  };
  setInterval(() => { if (pv.inputs) pvRenderRead(); }, 10 * 1000);
}

if (typeof document !== "undefined" && document.addEventListener) document.addEventListener("DOMContentLoaded", pvRefreshWire);
