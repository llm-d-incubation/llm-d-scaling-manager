// The capacity panel's shared part: the Live view's reading of the answers
// (the source's window, measured, beside what the planner predicts and the
// replicas it suggests) and the What-if traffic, tied by C = lambda*I*h,
// U = lambda*I*(1-h), G = lambda*O. Two pages load it: the planner's page
// (its Live tab and tied boxes, panel.js) and the capacity panel at /panel
// (panelview.js). Every function here takes answers and returns values or
// markup, or asks the API through a function it is given, so
// hack/check-planner-panel.mjs runs them under node.
//
// Every predicted figure says which model priced it, why that model, and
// how far to trust it (a band, "+-xx %"). Where the model refused, the page
// shows the fallback figure the server gives (Figure.estimate) with its
// reason, never a bare "no result". Two of those pieces come from the
// server only once it serves them: the per-class choice of model
// (models.ttft, models.tpot) and the estimate with its band
// (Figure.estimate). Until then each one says "not yet available".

// PAGE_TTFT and PAGE_TPOT are the objectives both pages set when the policy
// sets none: a TTFT target is required to read a prefill limit.
const PAGE_TTFT = {statistic: "p90", seconds: 1};
const PAGE_TPOT = {statistic: "mean", seconds: 0.05};

// panelSLOFrom is where a source's starting SLO comes from, in words: each
// objective the policy p (inputs.policy) carries is the policy's, or the
// server's where it says from "server" (serve --ttft-target,
// --tpot-target); one it does not carry is the page's (PAGE_TTFT,
// PAGE_TPOT).
function panelSLOFrom(p) {
  p = p || {};
  const of = o => !o ? "the page" : o.from === "server" ? "the server" : "the policy";
  const t = of(p.ttft), d = of(p.tpot);
  if (t === d) return t === "the page" ? "the page (the policy sets none)" : t;
  return "TTFT " + t + ", TPOT " + d;
}

// panelSLONotConfigured says the SLO on screen is not one the controller is
// configured for: the viewer set it (set), or an objective is not the
// policy's (the server's --ttft-target or --tpot-target, or the page's own).
// The planner's figure on auto is then drawn beside the controller's.
function panelSLONotConfigured(p, set) {
  p = p || {};
  const policys = o => !!o && o.from !== "server";
  return !!set || !policys(p.ttft) || !policys(p.tpot);
}

// PANEL_STATS are the statistics the Live charts offer: the backtest's.
const PANEL_STATS = ["mean", "p50", "p90", "p95"];

// PANEL_NOT_YET is what a piece the server does not serve yet says.
const PANEL_NOT_YET = "not yet available";

// PANEL_NEAR_KNEE is the estimate source of a TTFT the planner priced near
// its knee (Figure.estimate.source), and PANEL_NEAR_KNEE_WORDS what the
// panel says beside it: such a TTFT is a bound from below, "≥ x".
const PANEL_NEAR_KNEE = "model-near-knee";
const PANEL_NEAR_KNEE_WORDS = "near an uncertain knee";

// PANEL_DECODE_FALLBACK is the estimate source of a decode figure the
// planner priced on its decode fallback line (Figure.estimate.source, flag
// DecodeFallbackLine): the model's own value, provisional, with a band
// calibrated where the full line was known. The panel shows it as "≈ x"
// with that band and the source, as it shows a fallback figure.
const PANEL_DECODE_FALLBACK = "decode-fallback-line";

// PANEL_DECODE_CLASS_PRIOR is the estimate source of a decode figure priced
// on the model class's prior (flag DecodeClassPrior), where even the
// fallback line could not price decode; shown as a fallback figure is.
const PANEL_DECODE_CLASS_PRIOR = "decode-class-prior";

// PANEL_TTFT_FALLBACK is the estimate source of a TTFT the TTFT fallback
// priced where the TTFT model refused (whatif.EstimateTTFTFallback).
const PANEL_TTFT_FALLBACK = "ttft-fallback";

// panelFallbackSource says an estimate source is a fallback's: the TTFT
// fallback's (and its law's), the decode fallback line's, or the decode
// class prior's. A figure from one is marked a fallback whether or not
// the figure itself carries the value.
function panelFallbackSource(source) {
  return source === PANEL_TTFT_FALLBACK || source === PANEL_TTFT_FALLBACK + "-law" ||
    source === PANEL_DECODE_FALLBACK || source === PANEL_DECODE_CLASS_PRIOR;
}

// PANEL_MODEL_NAMES are the models' short names, as the panel prints them.
const PANEL_MODEL_NAMES = {
  "rank-mixture-nl-line": "v2nl-line", "rank-mixture": "v2",
  "renewal-lognormal": "TPOT v2", "per-length-mixture": "TPOT v2 (per length)",
};

// PANEL_TPOT_V2 are the TPOT v2 models: they price the percentiles, never
// the mean. PANEL_CLASSIC_MEAN is what a TPOT mean says where the class
// chose one of them, and PANEL_CLASSIC_MEAN_WHY why.
const PANEL_TPOT_V2 = {"renewal-lognormal": true, "per-length-mixture": true};
const PANEL_CLASSIC_MEAN = "classic mean (TPOT v2 prices percentiles)";
const PANEL_CLASSIC_MEAN_WHY = "the class chose TPOT v2, which prices the percentiles alone: the mean is the classic model's";

// panelModelName is a model's short name, or the model as given.
function panelModelName(m) { return PANEL_MODEL_NAMES[m] || m; }

// PANEL_PLAIN are the server's codes as an operator reads them: estimate
// sources, refusal reasons and the experimental models' names. The page
// shows the words; the code stays in the markup's data-source and in a
// hover, for a developer.
// panelFallbackName is a fallback source in words, marked a fallback once:
// "TTFT fallback estimate", never "TTFT fallback estimate (fallback)".
function panelFallbackName(source) {
  const w = panelPlain(source);
  return /fallback/i.test(w) ? w : w + " (fallback)";
}

const PANEL_PLAIN = [
  [/\bv2nl-line without modes\b/g, "the experimental TTFT model"],
  [/\bv2nl-line\b/g, "the experimental TTFT model"],
  [/\bttft-fallback(-law)?\b/g, "TTFT fallback estimate"],
  [/\bdecode-fallback-line\b/g, "decode trend estimate"],
  [/\bdecode-class-prior\b/g, "typical figures for this model class"],
  [/\bmodel-near-knee\b/g, "near-knee estimate"],
  [/\bitl-band\b/g, "ITL band"],
  [/\bPastLowerBoundKnee\b/g, "the load is past the highest knee measured"],
  [/\bTargetBelowFloor\b/g, "the target is below the zero-load latency"],
  [/\bTargetNearFloor\b/g, "the target is close to the zero-load latency"],
  [/\bAboveDecodeOnset\b/g, "the load is past where decode starts to queue"],
  [/\bSaturated\b/g, "the fleet is saturated"],
  [/\bNoCapacity\b/g, "no capacity measured"],
  [/\bNoBatchCap\b/g, "no batch limit measured"],
  [/\bNoLine\b/g, "too few measured points to fit a line"],
  [/\bNoPrefillReplicas\b/g, "no prefill replicas"],
  [/\bNoDecodeReplicas\b/g, "no decode replicas"],
  [/\bNoPrefillCapacity\b/g, "no prefill capacity measured"],
  [/\bNoTraffic\b/g, "no traffic"],
  [/\bKVBelowContext\b/g, "the KV cache is smaller than one context"],
  [/\bTooManySlots\b/g, "more slots than the engine holds"],
  [/\bAssumedPromptSpread\b/g, "the prompt spread assumed, not measured"],
  [/\bSpreadBeyondProcessorSharing\b/g, "a prompt spread past what the TTFT model covers"],
  [/\bTooFewDecodeMinutes\b/g, "too few minutes of decode measured"],
  [/\bTooFewHopWindows\b/g, "too few windows to fit the router hop"],
  [/\bReplicaBoundReached\b/g, "the replica bound is reached"],
  [/(\d+)h0m0s\b/g, "$1 h"],
];

// panelPlain is s with the server's codes in plain words (PANEL_PLAIN).
function panelPlain(s) {
  let out = String(s == null ? "" : s);
  for (const [re, words] of PANEL_PLAIN) out = out.replace(re, words);
  return out;
}

// panelV2Flag is the flag a figure the experimental model priced carries.
function panelV2Flag(kind) { return kind === "ttft" ? "RankMixtureTTFT" : "TPOTDistribution"; }

// panelSpread is how far a band [lo, hi] reaches either side of v, as a
// share: the larger side. Null where it says nothing.
function panelSpread(v, lo, hi) {
  if (!(v > 0) || lo == null || hi == null || !isFinite(lo) || !isFinite(hi)) return null;
  return Math.max(hi / v - 1, 1 - lo / v, 0);
}

// panelProvenance is where a latency figure came from: the model that
// priced it and why that one, its value or the fallback value the server
// gave, the source of that value, the reason where the model refused, and
// its band. ctx holds what the answer says of the models: models (the
// per-class choice, where served), ttftModel and tpotModel (the
// experimental models as fitted). stat is the figure's statistic, where the
// caller knows it: TPOT v2 prices the percentiles alone, so a TPOT mean is
// the classic model's even where the class chose TPOT v2, and says so.
function panelProvenance(fig, kind, ctx, stat) {
  fig = fig || {};
  ctx = ctx || {};
  const flags = fig.flags || [];
  const sel = ctx.models ? ctx.models[kind] : null;
  const info = kind === "ttft" ? ctx.ttftModel : ctx.tpotModel;
  const out = {model: "classic", why: "", value: null, unit: fig.unit || "s", source: "", reason: "", band: null, bandFrom: "",
    fallback: false, bound: "", nearKnee: false, boundBand: null, provisional: false, meanOfClassic: false,
    atFloor: kind === "tpot" && flags.includes("AtTPOTFloor")};
  const v2 = flags.includes(panelV2Flag(kind));
  if (v2) {
    out.model = panelModelName((sel && sel.model) || (info && info.model) || (kind === "ttft" ? "rank-mixture" : "renewal-lognormal"));
    out.provisional = !!(sel && sel.provisional);
  }
  if (!v2 && kind === "tpot" && stat === "mean" && sel && PANEL_TPOT_V2[sel.model]) {
    out.model = PANEL_CLASSIC_MEAN;
    out.meanOfClassic = true;
    out.why = PANEL_CLASSIC_MEAN_WHY;
  } else if (sel && sel.reason) out.why = sel.reason;
  else if (out.model === "classic" && info && info.abstained) out.why = "the experimental model abstained: " + info.abstained;
  else out.why = "why this model: " + PANEL_NOT_YET;
  const est = fig.estimate || null;
  if (est && est.bound && est.value != null) {
    // A bound is shown as a bound, never as a point or with a "±": its
    // value is the bound (a near-knee TTFT's no-queue floor, not the
    // figure's value), and its band reaches one side only.
    out.value = est.value;
    out.source = est.source;
    out.bound = est.bound;
    out.nearKnee = est.source === PANEL_NEAR_KNEE;
    out.fallback = fig.value == null || panelFallbackSource(est.source);
    out.reason = est.reason || est.modelRefused || (fig.refused ? fig.refused.reason : "");
    if (est.band) out.boundBand = est.bound === "atLeast" ? {side: "lo", v: est.band.lo} : {side: "hi", v: est.band.hi};
    return out;
  }
  if (fig.value != null) {
    out.value = fig.value;
    out.source = est && est.source ? est.source : out.model;
    // A figure the fallback priced carries its value as the figure's too:
    // it is still the fallback's, and is marked so.
    if (est && panelFallbackSource(est.source)) {
      out.fallback = true;
      out.reason = est.reason || est.modelRefused || "";
    }
  } else if (est && est.value != null) {
    out.value = est.value;
    out.source = est.source;
    out.fallback = true;
    out.bound = est.bound || "";
    out.reason = est.reason || est.modelRefused || (fig.refused ? fig.refused.reason : "");
  } else {
    out.source = "none";
    out.reason = fig.refused ? fig.refused.reason + (fig.refused.detail ? ": " + fig.refused.detail : "") : "the answer carries no figure";
  }
  if (out.value != null && est && est.band && est.band.spread != null) {
    out.band = est.band.spread;
    out.bandFrom = est.band.calibration || "calibrated";
  } else if (fig.value != null && fig.band) {
    out.band = panelSpread(fig.value, fig.band.lo, fig.band.hi);
    out.bandFrom = "bootstrap of the ITL line";
  } else if (fig.value != null && fig.sensitivity) {
    out.band = panelSpread(fig.value, fig.sensitivity.lo, fig.sensitivity.hi);
    out.bandFrom = out.band != null ? "span over V_P and f" : "";
  } else if (out.value != null && est) {
    // A fallback with no band object states its factor in its reason
    // ("within a factor of 1.57 either way (-36% to +57%..."): that is its
    // band, not "band not yet available" (PAGE-AUDIT-9q dev 14).
    const m = /within a factor of [\d.]+ either way \(-(\d+(?:\.\d+)?)% to \+(\d+(?:\.\d+)?)%/.exec(est.reason || "");
    if (m) {
      out.bandRange = {lo: +m[1] / 100, hi: +m[2] / 100};
      out.bandFrom = "the fallback's stated factor";
    }
  }
  // A percentile under the p90 priced at the p90's R_q is an upper bound
  // (P90BoundedTPOTPercentile): shown "≤ x", never as a point, which read
  // a p50 above the mean beside it.
  if (kind === "tpot" && !out.bound && out.value != null && flags.includes("P90BoundedTPOTPercentile")) {
    out.bound = "atMost";
    if (fig.band && fig.band.hi != null) out.boundBand = {side: "hi", v: fig.band.hi};
  }
  // A TTFT this window's own check reads low: its band reaches up by that
  // error too, toward safety (panelFigureText), and says so.
  const chk = kind === "ttft" ? panelTTFTCheckFor(ctx.ttftCheck, stat) : null;
  if (panelTTFTLow(chk) > 0) out.checkLow = {under: panelTTFTLow(chk), stat: chk.stat, steps: chk.steps};
  return out;
}

// panelPct is a share as a whole percent.
function panelPct(x) { return Math.round(100 * x) + " %"; }

// panelLimit is a plan's limit lim (limits.fleet, .prefill or .decode) as
// the page shows it: the model's own value where it priced one, else the
// limit's estimate, the planner's fallback (Figure.estimate: the role's
// latency trend at the target, the fleet's the lower role's), with its
// band, its source and why the model refused. value is null only where no
// source read one. text is the value ("18.8", "≈ 18.8", "≥ 40"), band the
// band ("±38 %", "may read down to 12.5 r/s", "band too wide to plan on"),
// rel how a figure off it reads ("" a priced one, "≈", "≥" or "≤"), note
// why it is a fallback.
// limits, where given, are the plan's role limits: a fleet limit a prefill
// limit binds carries prefill's band and source, never the decode
// fallback's beside it (PAGE-AUDIT-9q dev 15).
function panelLimit(lim, limits) {
  lim = lim || {};
  const fb = lim.estimate && (lim.estimate.source === PANEL_DECODE_FALLBACK || lim.estimate.source === PANEL_DECODE_CLASS_PRIOR) ? lim.estimate : null;
  const binds = lim.binding || [];
  if (lim.value != null && fb && limits && binds.length && !binds.includes("decode") && limits[binds[0]]) {
    const R = panelLimit(limits[binds[0]]);
    if (R.fallback) return Object.assign({}, R, {value: lim.value, text: R.rel + " " + panelNum(lim.value, "r/s")});
    return {value: lim.value, fallback: false, bound: "", rel: "", text: panelNum(lim.value, "r/s"), band: "", source: "model", note: ""};
  }
  if (lim.value != null && fb) {
    const band = fb.band && fb.band.wide ? "band too wide to plan on" : fb.band && fb.band.spread != null ? "±" + panelPct(fb.band.spread) : "no band";
    return {value: lim.value, fallback: true, bound: "", rel: "≈", text: "≈ " + panelNum(lim.value, "r/s"), band, source: panelPlain(fb.source) + " (provisional)",
      note: panelPlain(fb.reason || "priced on the decode fallback line"), code: fb.source};
  }
  if (lim.value != null) return {value: lim.value, fallback: false, bound: "", rel: "", text: panelNum(lim.value, "r/s"), band: "", source: "model", note: ""};
  const why = lim.refused ? lim.refused.reason : "no limit";
  const e = lim.estimate;
  if (!e || e.value == null) {
    return {value: null, fallback: false, bound: "", rel: "", text: "no figure", band: "", source: "",
      note: panelPlain("the model refused it (" + why + ")" + (e && e.reason ? "; no fallback: " + e.reason : "; a fallback figure is " + PANEL_NOT_YET)), code: why,
      reason: lim.refused ? lim.refused.reason : ""};
  }
  const b = e.band, bound = e.bound || "";
  let band = "no band";
  if (b && b.wide) band = "band too wide to plan on";
  else if (b && bound === "atLeast") band = "may read down to " + panelNum(b.lo, "r/s") + " r/s";
  else if (b && bound === "atMost" && b.hi != null) band = "may read up to " + panelNum(b.hi, "r/s") + " r/s";
  else if (b && b.spread != null) band = "±" + panelPct(b.spread);
  const rel = bound === "atLeast" ? "≥" : bound === "atMost" ? "≤" : "≈";
  return {value: e.value, fallback: true, bound, rel, text: rel + " " + panelNum(e.value, "r/s"), band, source: panelFallbackName(e.source),
    note: panelPlain(panelRefusedWords(e.reason || why)), code: e.source + (lim.refused ? ", " + lim.refused.reason : ""),
    reason: lim.refused ? lim.refused.reason : ""};
}

// panelRefusedWords is why a figure is a fallback, said once: a reason the
// server already words as the model's refusal ("the model refused it
// (TargetBelowFloor); ...") is not prefixed again.
function panelRefusedWords(reason) {
  const r = String(reason || "");
  return /^the model refused/.test(r) ? r : "the model refused: " + r;
}

// panelLimitBinding is what binds the fleet's limit lim as L
// (panelLimit) reads it: the model's binding roles where it priced the
// limit; on the fallback figure, the role the estimate names as binding
// (its reason's "the <role> limit binds"), since a refused limit's binding
// is the refused role, not the one the fallback figure is set by.
function panelLimitBinding(lim, L) {
  lim = lim || {};
  if (L && L.fallback) {
    const m = /the (prefill|decode) limit binds/.exec((lim.estimate && lim.estimate.reason) || "");
    if (m) return "bound by " + m[1];
  }
  return "bound by " + ((lim.binding || []).join(", ") || "-");
}

// panelLimitWords is a limit's figure in one line: its value in r/s, and
// where it is the fallback its band and source.
function panelLimitWords(L) {
  if (L.value == null) return L.text;
  return L.text + " r/s" + (L.fallback ? " (" + L.band + ", " + L.source + ")" : "");
}

// panelSec is seconds as ms under one second, else s. Under 20 ms it keeps
// 0.1 ms (0.01 ms under 10 ms): a TPOT of 11.4 ms against a target of
// 11 ms read "11 ms, target 11 ms", a miss that looked like a meet.
function panelSec(v) {
  if (v == null || !isFinite(v)) return "-";
  return v < 1 ? (v * 1000).toFixed(v < 0.01 ? 2 : v < 0.02 ? 1 : 0) + " ms" : v.toFixed(2) + " s";
}

// panelChip is the short label of the model that priced a figure: its
// name, "· provisional" where a provisional entry of the class table chose
// it, and the estimate's source where it is not the model's own; a
// fallback's source; or the classic mean beside TPOT v2.
function panelChip(p) {
  if (p.fallback) return panelFallbackName(p.source);
  if (p.meanOfClassic) return p.model;
  const via = p.source && p.source !== p.model && p.source !== "model" ? ", " + panelPlain(p.source) : "";
  return panelPlain(p.model) + (p.provisional ? " · provisional" : "") + via;
}

// PANEL_AT_TPOT_FLOOR is the note beside a TPOT held to a floor that does
// not move with the decode count (the AtTPOTFloor flag): read alone, a TPOT
// flat across decode counts looked like a pricing fault.
const PANEL_AT_TPOT_FLOOR = "at its floor: more decode pods do not lower TPOT at this load";

// panelFigureText is a figure's provenance in one line: the value and its
// band, the chip, the note to read beside it (why the model refused, or a
// bound's reason) and why that model (the class table's reason, for a
// hover or a footnote). A figure with no value still says why, and that no
// fallback was given.
function panelFigureText(p) {
  if (p.value == null) {
    return {value: "no figure", band: "", source: p.model, chip: panelPlain(p.model), why: panelPlain(p.why), note: panelPlain(p.reason) + "; a fallback figure is " + PANEL_NOT_YET};
  }
  const chip = panelChip(p);
  if (p.bound) {
    // A bound: "≥ x" or "≤ x", and the one side its band reaches, never a "±".
    const reach = p.boundBand && p.boundBand.v != null && isFinite(p.boundBand.v)
      ? (p.boundBand.side === "lo" ? "may read down to " : "may read up to ") + panelSec(p.boundBand.v) : "";
    const band = p.nearKnee ? "(" + PANEL_NEAR_KNEE_WORDS + (reach ? "; " + reach : "") + ")" : reach ? "(" + reach + ")" : "(a bound: no band)";
    const value = (p.bound === "atLeast" ? "≥ " : "≤ ") + panelSec(p.value);
    const source = p.fallback ? panelFallbackName(p.source) : panelPlain(p.model) + ", " + panelPlain(p.source);
    const note = panelPlain(p.fallback ? panelRefusedWords(p.reason) : p.reason);
    return {value, band, source, chip, why: panelPlain(p.why), note};
  }
  const r = p.bandRange || (p.band != null ? {lo: p.band, hi: p.band} : null);
  let band = p.band != null ? "±" + panelPct(p.band) : r ? "-" + panelPct(r.lo) + " to +" + panelPct(r.hi) : "band " + PANEL_NOT_YET;
  if (p.checkLow) {
    // Widened toward safety: the upper edge over the window's own bias.
    const up = (1 + (r ? r.hi : 0)) / (1 - p.checkLow.under) - 1;
    band = (r ? "-" + panelPct(r.lo) + " to +" : "up to +") + panelPct(up) +
      " (widened: this window's own check reads the TTFT " + panelPct(p.checkLow.under) + " low)";
  }
  const value = (p.fallback ? "≈ " : "") + panelSec(p.value);
  const source = p.fallback ? panelFallbackName(p.source) : p.source === p.model ? panelPlain(p.model) : panelPlain(p.model) + ", " + panelPlain(p.source);
  const note = p.fallback ? panelPlain(panelRefusedWords(p.reason)) : p.atFloor ? PANEL_AT_TPOT_FLOOR : "";
  return {value, band, source, chip, why: panelPlain(p.why), note};
}

// panelFigureHTML is panelFigureText as markup, escaped: the chip carries
// why that model as its hover. With foot, a table's footnotes (panelFoot),
// the note and the why are footnotes, each said once however many rows
// share it; without, the note reads below the figure.
function panelFigureHTML(p, foot) {
  const t = panelFigureText(p);
  const cls = p.value == null ? "pfig refused" : p.fallback ? "pfig fallback" : "pfig";
  const head = `<span class="${cls}" data-model="${esc(p.model)}" data-source="${esc(p.source)}"${p.bound ? ` data-bound="${esc(p.bound)}"` : ""}><b>${esc(t.value)}</b>` +
    (t.band ? ` <span class="pband">${esc(t.band)}</span>` : "") +
    ` <span class="psrc" title="${esc((t.why ? t.why + " · " : "") + "model " + p.model + (p.source ? ", source " + p.source : ""))}">${esc(t.chip)}</span>`;
  if (foot) {
    const marks = [t.note, t.why].filter(Boolean).map(n => foot.mark(n));
    return head + (marks.length ? `<sup class="pfn">${[...new Set(marks)].join(",")}</sup>` : "") + `</span>`;
  }
  return head + (t.note ? `<span class="pwhy">${esc(t.note)}</span>` : "") + `</span>`;
}

// panelFoot is a table's footnotes: mark numbers a note, the same note the
// same number, and html is the list of them.
function panelFoot() {
  const notes = [];
  return {
    mark(note) {
      const i = notes.indexOf(note);
      if (i >= 0) return i + 1;
      notes.push(note);
      return notes.length;
    },
    notes,
    html() {
      return notes.length ? `<ol class="pfoot">` + notes.map(n => `<li>${esc(n)}</li>`).join("") + `</ol>` : "";
    },
  };
}

// panelCtx is what an answer says of the models, for panelProvenance.
function panelCtx(answer, inputs) {
  const a = answer || {}, i = inputs || {};
  return {models: a.models || i.models || null, ttftModel: a.ttftModel || i.ttftModel || null, tpotModel: a.tpotModel || i.tpotModel || null,
    ttftCheck: panelTTFTCheck(answer)};
}

// panelTTFTCheck is this window's own TTFT check, off its backtest
// (summary.ttft): per statistic scored, bias (the median of predicted over
// measured), steps, and the median and 90th percentile error. null with no
// backtest or no statistic scored on a step.
function panelTTFTCheck(bt) {
  const rows = (bt && bt.summary && bt.summary.ttft) || [];
  const out = {};
  for (const r of rows) {
    const a = r.all || {};
    if (a.steps > 0 && a.bias != null && isFinite(a.bias) && a.bias > 0) {
      out[r.statistic] = {stat: r.statistic, bias: a.bias, steps: a.steps, medianError: a.medianError, p90Error: a.p90Error};
    }
  }
  return Object.keys(out).length ? out : null;
}

// panelTTFTCheckFor is the check at stat, else the one scored on the most
// steps: a p90 the histogram cannot resolve on any step is judged by its
// mean's check, and says which statistic it was.
function panelTTFTCheckFor(checks, stat) {
  if (!checks) return null;
  if (stat && checks[stat]) return checks[stat];
  return Object.values(checks).sort((a, b) => b.steps - a.steps)[0] || null;
}

// panelTTFTLow is how far under the router's measurement this window's
// check reads the TTFT (1 - bias), where it reads low; 0 otherwise.
function panelTTFTLow(c) {
  return c && c.bias < 1 ? 1 - c.bias : 0;
}

// panelLive is the Live view's series: per day-plan bucket the traffic
// (lambda, I, h, O, and lambda*I, C, U, G from them), the replicas
// provided, those the controller published (controller) and those the
// planner suggests at the SLO (planner); suggested is the controller's
// where the source carries any, else the planner's, and live.controller
// says which. Per backtest step each statistic measured and predicted. win
// is the source's own shape (inputs.observed), for a bucket priced at it.
function panelLive(day, bt, win) {
  win = win || {};
  const traffic = [];
  // One source of the controller's figures for the whole window: its own
  // where any bucket carries them, and then no bucket falls back to the
  // replayed controller's, which ran with no quota or inventory and would
  // be drawn under the controller's own name.
  const anyOwn = ((day && day.buckets) || []).some(b => b.controller);
  for (const b of (day && day.buckets) || []) {
    const sh = b.shape || {};
    const lam = b.rate ? b.rate.mean : null;
    const I = sh.promptTokens != null ? sh.promptTokens : win.I != null ? win.I : null;
    const O = sh.outputTokens != null ? sh.outputTokens : win.O != null ? win.O : null;
    const h = sh.prefixHitRate != null ? sh.prefixHitRate : win.h != null ? win.h : null;
    // The controller's own figures where the bucket carries them, else
    // what the controller replayed over the recording ordered there
    // (controllerReplayed), which has no predicted latency of its own.
    const own = b.controller || null, rep = anyOwn ? null : b.controllerReplayed || null;
    const c = own || rep || {}, l = own || {};
    const row = {t: dayTime(b.start), lambda: lam, I, h, O, shape: sh.source || "", status: b.status || "", samples: b.samples != null ? b.samples : null,
      provided: b.actual || null, settled: b.settled || null, notServing: b.notServing || null, controller: c.planned || null, ctlNeeded: c.needed || null, short: c.short || null,
      ctlFrom: own ? "own" : rep ? "replayed" : "", warmUp: !!(rep && b.controllerReplayedWarmUp),
      ctlLat: {ttft: l.ttft || null, tpot: l.tpot || null}, planner: b.needed || null, verdict: b.verdict || "",
      sizedBy: c.sizedBy || null, paths: c.paths || null, measuredTTFT: b.measuredTTFT != null ? b.measuredTTFT : null,
      start: b.start || null, sizedRate: b.sizedRate != null ? b.sizedRate : null, sizedFor: b.sizedFor || "",
      tpotFloor: b.tpotFloor || null,
      // A bucket no count meets at the TPOT target (under the floor, or a
      // percentile the histogram cannot resolve), in the day plan's words.
      floorUnmet: dayFloorKind(b) ? dayUnmetWhy(b) : ""};
    const ok = x => x != null && isFinite(x);
    row.lI = ok(lam) && ok(I) ? lam * I : null;
    row.C = ok(row.lI) && ok(h) ? row.lI * h : null;
    row.U = ok(row.lI) && ok(h) ? row.lI * (1 - h) : null;
    row.G = ok(lam) && ok(O) ? lam * O : null;
    traffic.push(row);
  }
  const latency = [];
  for (const s of (bt && bt.steps) || []) {
    const row = {t: dayTime(s.start), excluded: s.excluded || "", ttft: {}, tpot: {}};
    for (const k of ["ttft", "tpot"]) {
      for (const p of s[k] || []) row[k][p.statistic] = {measured: p.measured != null ? p.measured : null, predicted: p.predicted || {}};
    }
    latency.push(row);
  }
  // pending says the replayed controller is still replaying toward the
  // cursor at the plan's SLO (a new SLO starts it from the recording's
  // first cycle): its figures so far are drawn and the rest is still to
  // come, never the planner's under the controller's name.
  const replay = (day && day.controllerReplay) || null;
  const pending = !anyOwn && !!replay && replay.status === "replaying" && replay.caughtUp === false;
  // advisory says the replayed controller ran at the default policy (serve
  // without --policy): the cluster's own is not known, and may be none. Its
  // counts are then not a plan and are not sized to the SLO, so Planned and
  // Needed are the planner's, sized to the SLO, and the replay is its own
  // line (ctlReplay), off unless the viewer turns it on.
  const advisory = panelReplayAdvisory(replay, anyOwn);
  // Needed and Planned are the controller's (X and Y) where the source
  // carries them, and the planner's figure for both only where it carries
  // none of the controller's. Serving is what served (provided).
  const controller = !advisory && (pending || traffic.some(r => r.controller != null || r.ctlNeeded != null));
  for (const r of traffic) {
    r.running = r.provided;
    r.planned = controller ? r.controller : r.planner;
    r.needed = controller ? r.ctlNeeded : r.planner;
    r.suggested = r.planned;
    r.ctlReplay = advisory ? r.controller : null;
  }
  const controllerLatency = traffic.some(r => r.ctlLat.ttft || r.ctlLat.tpot);
  // replayed says the controller's figures drawn are the replayed
  // controller's (no bucket carries its own); replay is the replay's state.
  const replayed = controller && !traffic.some(r => r.ctlFrom === "own");
  const ts = traffic.map(r => r.t).concat(latency.map(r => r.t));
  const step = (day && day.step) || (bt && bt.step) || 300;
  return {traffic, latency, controller, controllerLatency, replayed, replay, pending, advisory, t0: ts.length ? Math.min(...ts) : 0, t1: ts.length ? Math.max(...ts) + step : 1, step};
}

// panelReplayAdvisory says a day plan's replayed controller (replay,
// dayplan controllerReplay) ran at the default policy, not one given to
// serve (--policy), and no bucket carries the controller's own figures
// (anyOwn): its counts are then shown apart from Planned, never as it.
function panelReplayAdvisory(replay, anyOwn) {
  return !anyOwn && !!replay && !!replay.policy && replay.policy.source === "defaults";
}

// PANEL_SIZED_TO_SLO names Planned and Needed where they are the planner's:
// sized to the SLO on screen.
const PANEL_SIZED_TO_SLO = "planner, sized to your SLO";

// panelCtlReplayLabel is the replayed controller's own line, where it ran at
// the default policy (live.advisory): the policy's band, that the cluster
// runs no autoscaler of ours, and that it is not sized to the SLO.
function panelCtlReplayLabel(live) {
  const p = (live && live.replay && live.replay.policy) || {};
  const band = p.scaleUpThreshold > 0 && p.scaleDownBoundary > 0 ? p.scaleUpThreshold.toFixed(2) + "/" + p.scaleDownBoundary.toFixed(2) : "0.85/0.70";
  return "our controller, default policy " + band + " (your cluster has no autoscaler): not sized to your SLO";
}

// panelAtFor is the planner's figures priced at bucket r's count which
// (running, planned, needed or ctlReplay), from at (panelAtCountRead by
// bucket time): a count the same as one priced before it reads that one's
// figures, since panelAtCountJobs prices each fleet once. Null where none.
function panelAtFor(at, r, which) {
  const figs = at && r ? at[r.t] : null;
  if (!figs || !r[which]) return null;
  if (figs[which]) return figs[which];
  for (const k of ["running", "planned", "needed"]) if (k !== which && figs[k] && panelSameCount(r[which], r[k], "fleet")) return figs[k];
  return null;
}

// panelSLOMiss is where the planner's figures at a count (fig: {ttft, tpot},
// panelAtFor) miss the SLO on screen (slo: ttftStat, ttftT, tpotStat,
// tpotT), in words: "misses TPOT mean 11.0 ms: 14.9 ms", or "saturated"
// where the plan refused the latency as saturated. "" where it meets both,
// or nothing was priced.
function panelSLOMiss(fig, slo) {
  if (!fig || !slo) return "";
  const out = [];
  for (const [kind, stat, T] of [["ttft", slo.ttftStat, slo.ttftT], ["tpot", slo.tpotStat, slo.tpotT]]) {
    const f = fig[kind];
    if (!f || !(T > 0)) continue;
    const v = f.value;
    const name = kind.toUpperCase() + " " + (stat || "") + " " + panelSec(T);
    if (v != null && isFinite(v)) {
      if (v > T) out.push("misses " + name.replace(/ +/g, " ") + ": " + panelSec(v));
    } else if (f.refused && f.refused.reason) {
      out.push("misses " + name.replace(/ +/g, " ") + ": " + (/Saturat/.test(f.refused.reason) ? "saturated" : panelPlain(f.refused.reason)));
    }
  }
  return out.join("; ");
}

// PANEL_SUGGESTED_CONTROLLER and PANEL_SUGGESTED_PLANNER name the suggested
// replicas line: the controller's own, or the planner's where the source
// carries none of the controller's. PANEL_PLANNER_LINE names the planner's
// faint comparison line beside the controller's.
const PANEL_SUGGESTED_CONTROLLER = "suggested by the controller";
const PANEL_SUGGESTED_PLANNER = "planner (controller not on this source)";
const PANEL_PLANNER_LINE = "planner";

// panelSuggestedLabel is what the suggested replicas line is labelled on
// live: never plain "suggested", always whose.
function panelSuggestedLabel(live) { return live && live.controller ? PANEL_SUGGESTED_CONTROLLER : PANEL_SUGGESTED_PLANNER; }

// ---- The Live charts' lines: what each is, the presets, the toggles ----

// PANEL_LINES are the lines of the Live replica (rep) and latency (lat)
// charts: the key, the chip's label and the style class. Each style means
// one thing: solid is measured (Serving, Measured), dashed is the model at
// today's count (predicted at Serving), dotted is the model at the
// controller's count (predicted at Planned), and Needed, the count before
// the share and limits, is light dotted on both charts. Planned is the
// solid accent line. The three predictions at a count are one plan each
// (POST /v1/plan, panelAtCountRead): one fit, model, statistic and load,
// so only the count differs between them. The planner's check (POST
// /v1/backtest) is fitted on part of the window and judged against what
// was measured: its own line, with its band, never drawn as a count's.
const PANEL_LINES = [
  {key: "running", chart: "rep", label: "Serving", cls: "ln-running"},
  {key: "planned", chart: "rep", label: "Planned", cls: "ln-planned"},
  {key: "needed", chart: "rep", label: "Needed", cls: "ln-needed"},
  {key: "planner", chart: "rep", label: "planner's figure", cls: "ln-planner"},
  {key: "ctlReplay", chart: "rep", label: "our controller", cls: "ln-ctlreplay"},
  {key: "measured", chart: "lat", label: "Measured", cls: "ln-measured"},
  {key: "check", chart: "lat", label: "planner's check (part of the window)", cls: "ln-check"},
  {key: "atRunning", chart: "lat", label: "predicted at Serving", cls: "ln-atrunning"},
  {key: "atMeasured", chart: "lat", label: "predicted at Serving, at the measured load", cls: "ln-atmeasured"},
  {key: "atPlanned", chart: "lat", label: "predicted at Planned", cls: "ln-atplanned"},
  {key: "atNeeded", chart: "lat", label: "predicted at Needed", cls: "ln-needed"},
  {key: "band", chart: "lat", label: "± band of the check", cls: "ln-band"},
  {key: "controllerLat", chart: "lat", label: "controller predicted", cls: "ln-ctl"},
  {key: "target", chart: "lat", label: "Target", cls: "ln-target"},
];

// PANEL_PRESETS are the three presets above the charts: the lines each
// turns on, and those it shows only where they say something (auto):
// Needed, and the latency at Needed, where Needed is above Planned, that
// is where the share or the limits cut it. The prediction at Serving is on
// in every preset, beside what was measured, and so is the controller's own
// prediction wherever the source records it: it is the one predicted line
// left when the planner prices nothing. The planner's figure is on
// auto where the controller's counts are drawn: shown once the viewer sets
// an SLO the controller is not configured for (live.sloSet), so both
// figures stand side by side, each labelled by its source. Checking the
// model draws the planner's check beside what was measured.
const PANEL_PRESETS = {
  check: {label: "Check the model", on: ["running", "measured", "check", "atMeasured", "controllerLat", "target"], auto: ["planner"]},
  act: {label: "Act on it", on: ["running", "planned", "measured", "atMeasured", "atRunning", "atPlanned", "controllerLat", "target"], auto: ["needed", "atNeeded", "planner"]},
  all: {label: "Everything", on: PANEL_LINES.map(l => l.key), auto: []},
};

// PANEL_DEFAULT_PRESET is the preset a viewer starts on.
const PANEL_DEFAULT_PRESET = "act";

// PANEL_CHOICE_KEY is where the viewer's choice of lines is remembered.
const PANEL_CHOICE_KEY = "llmsm.panel.lines";

// panelLine is the line of key.
function panelLine(key) { return PANEL_LINES.find(l => l.key === key); }

// panelLineState is each line's state under choice ({preset, set}): "on",
// "off" or "auto". The viewer's own toggles (set) win over the preset's,
// auto included: the auto rule never overrides a line the viewer set.
function panelLineState(choice) {
  const p = PANEL_PRESETS[choice && choice.preset] || PANEL_PRESETS[PANEL_DEFAULT_PRESET];
  const out = {};
  for (const l of PANEL_LINES) out[l.key] = p.on.includes(l.key) ? "on" : p.auto.includes(l.key) ? "auto" : "off";
  for (const [k, v] of Object.entries((choice && choice.set) || {})) if (k in out && typeof v === "boolean") out[k] = v ? "on" : "off";
  return out;
}

// panelChoosePreset is the choice of preset key: its lines, none set.
function panelChoosePreset(key) { return {preset: PANEL_PRESETS[key] ? key : PANEL_DEFAULT_PRESET, set: {}}; }

// panelToggleLine is choice with key turned off where it shows (on or
// auto), on where it does not.
function panelToggleLine(choice, key) {
  const st = panelLineState(choice)[key];
  return {preset: (choice && choice.preset) || PANEL_DEFAULT_PRESET, set: Object.assign({}, (choice && choice.set) || {}, {[key]: st === "off"})};
}

// panelLoadChoice is the choice remembered in the store store() returns
// (localStorage), or the default preset where there is none, it does not
// read, or reading it throws: the panel draws the same without it.
function panelLoadChoice(store) {
  try {
    const s = store();
    const v = s ? JSON.parse(s.getItem(PANEL_CHOICE_KEY) || "null") : null;
    if (v && PANEL_PRESETS[v.preset]) {
      const set = {};
      for (const [k, b] of Object.entries(v.set && typeof v.set === "object" ? v.set : {})) if (panelLine(k) && typeof b === "boolean") set[k] = b;
      return {preset: v.preset, set};
    }
  } catch (e) { /* no store: the default */ }
  return panelChoosePreset(PANEL_DEFAULT_PRESET);
}

// panelSaveChoice remembers choice in the store, and says whether it could.
function panelSaveChoice(store, choice) {
  try {
    const s = store();
    if (!s) return false;
    s.setItem(PANEL_CHOICE_KEY, JSON.stringify(choice));
    return true;
  } catch (e) {
    return false;
  }
}

// panelControllerSource is whose Needed and Planned live draws: the
// controller's, live or as a recording carried them, else the planner's,
// and says so.
function panelControllerSource(live, sourceKind) {
  if (live && live.advisory) return PANEL_SIZED_TO_SLO;
  if (!live || !live.controller) return PANEL_SUGGESTED_PLANNER;
  if (live.replayed) return PANEL_REPLAYED + " · " + panelControllerSetLabel(live.replay);
  return sourceKind === "prometheus" ? "controller" : "controller (recorded)";
}

// PANEL_REPLAYED labels the controller replayed over a recording that
// carries none of its own figures (DayControllerReplay.label).
const PANEL_REPLAYED = "controller (replayed, no quota/inventory)";

// PANEL_CONTROLLER_SETS are the switch sets the replayed controller runs
// with: its constructor defaults, or the planner's switches on it. The
// chooser offers both; the day plan asks for one (controllerReplay).
const PANEL_CONTROLLER_SETS = [
  {key: "shipped", label: "controller as shipped"},
  {key: "planner", label: "controller with the planner's recipe"},
];

// PANEL_CONTROLLER_SET_KEY is where the viewer's switch set is remembered.
const PANEL_CONTROLLER_SET_KEY = "llmsm.panel.controllerSet";

// panelControllerSetLabel is a replay's switch set in words: the server's
// (setLabel), else the page's for its set.
function panelControllerSetLabel(replay) {
  if (replay && replay.setLabel) return replay.setLabel;
  const s = PANEL_CONTROLLER_SETS.find(x => x.key === (replay && replay.set));
  return s ? s.label : PANEL_CONTROLLER_SETS[0].label;
}

// panelLoadControllerSet is the switch set remembered in the store store()
// returns, or the first where there is none, it is not a set, or reading
// throws: the panel draws the same without it.
function panelLoadControllerSet(store) {
  try {
    const s = store();
    const v = s ? s.getItem(PANEL_CONTROLLER_SET_KEY) : null;
    if (PANEL_CONTROLLER_SETS.some(x => x.key === v)) return v;
  } catch (e) { /* no store: the first */ }
  return PANEL_CONTROLLER_SETS[0].key;
}

// panelSaveControllerSet remembers set in the store, and says whether it
// could.
function panelSaveControllerSet(store, set) {
  try {
    const s = store();
    if (!s) return false;
    s.setItem(PANEL_CONTROLLER_SET_KEY, set);
    return true;
  } catch (e) {
    return false;
  }
}

// panelWantsReplay says whether a day plan of inputs asks for the
// replayed controller: on a recording or a live Prometheus window, unless a
// day plan of it already carried the controller's own figures (own).
// policy is the server's (GET /v1/sources, controllerPolicy) and on says
// the viewer turned the replayed controller's line on: without --policy
// (source "defaults") the replay is no plan, and it priced dozens of
// fleets ahead of the What-if on every load, so it is asked only once the
// viewer turns its line on.
function panelWantsReplay(inputs, own, policy, on) {
  const kind = inputs && inputs.source && inputs.source.kind;
  return (kind === "recording" || kind === "prometheus") && !own && (!!on || !!(policy && policy.source === "file"));
}

// panelReplayLineOffered says the replayed controller's line is offered before
// its replay is read: a source with no controller of its own, on a server
// with no --policy.
function panelReplayLineOffered(inputs, own, policy) {
  const kind = inputs && inputs.source && inputs.source.kind;
  return (kind === "recording" || kind === "prometheus") && !own && !(policy && policy.source === "file");
}

// panelSourceKey names the source of inputs for what the panel remembers of
// it: a recording by its name, a live window by its namespace.
function panelSourceKey(inputs) {
  const s = (inputs && inputs.source) || {};
  return s.kind === "prometheus" ? "prometheus:" + ((inputs && inputs.namespace) || s.namespace || "") : s.name || "";
}

// panelReplayedOver is what the controller was replayed over, in words: the
// live window, or the recording.
function panelReplayedOver(live) {
  return live && live.sourceKind === "prometheus" ? "window" : "recording";
}

// panelDayOwnController says a day plan carries the controller's own
// figures on any bucket.
function panelDayOwnController(day) {
  return !!(day && (day.buckets || []).some(b => b.controller));
}

// panelReplayOffered says the chooser of switch sets shows: the day plan
// asked for the replay and the server replays this source.
function panelReplayOffered(live) {
  return !!(live && live.replay && live.replay.status !== "unavailable" && !live.traffic.some(r => r.ctlFrom === "own"));
}

// PANEL_WARMUP_NOTE is what a warm-up bucket says: the replay started with
// no learned state, so its first cycles are not what a warm controller
// orders.
const PANEL_WARMUP_NOTE = "controller warm-up: the replay started with no learned state";

// panelWarmUps are the stretches where the replayed controller is warming
// up: [{t0, t1}].
function panelWarmUps(live) {
  const out = [];
  let cur = null;
  for (const r of (live && live.traffic) || []) {
    if (!r.warmUp) { if (cur) out.push(cur); cur = null; continue; }
    if (cur) cur.t1 = r.t + live.step;
    else cur = {t0: r.t, t1: r.t + live.step};
  }
  if (cur) out.push(cur);
  return out;
}

// PANEL_PASSIVE says what the per-cycle chart draws: the replayed
// controller's recommendation, which nothing applies.
const PANEL_PASSIVE = "Controller recommendation (replayed from the measured window; not applied)";

// panelPassiveLabel is PANEL_PASSIVE for live's source: the measured
// window on Prometheus, the recording on a recording.
function panelPassiveLabel(live) {
  return panelReplayedOver(live) === "window" ? PANEL_PASSIVE : "Controller recommendation (replayed from the recording; not applied)";
}

// panelCycleRows is one role's replayed controller, cycle by cycle (dayplan
// controllerCycles[]): each cycle's time, the count it recommended (Y) and
// asked for (X), what was running, its warm-up, and why, as it said at
// that cycle (the reasons Y is short of X, then the decision paths). A
// cycle that decided nothing has no count. Where a bucket's
// controllerReplayed is a median over five minutes, these keep the swing
// from one cycle to the next.
function panelCycleRows(day, role) {
  return ((day && day.controllerCycles) || []).map(c => ({t: dayTime(c.at), cycle: c.cycle,
    rec: c.recommended && c.recommended[role] != null ? c.recommended[role] : null,
    needed: c.needed && c.needed[role] != null ? c.needed[role] : null,
    run: c.running && c.running[role] != null ? c.running[role] : null,
    warmUp: !!c.warmUp, failed: c.failed || "",
    why: [].concat((c.short && c.short[role]) || [], (c.paths && c.paths[role]) || [])}));
}

// panelCycleSummary is how a role's recommendation moved over the cycles
// past the warm-up that recommended a count: the share of them at the
// running count (over those with one), the moves (a cycle whose count is
// not the one before's), the reversals (a move against the last move's
// direction) and the least and most recommended; null with no such cycle.
function panelCycleSummary(rows) {
  const rs = rows.filter(r => !r.warmUp && r.rec != null);
  if (!rs.length) return null;
  let moves = 0, reversals = 0, last = 0, at = 0, withRun = 0;
  for (let i = 0; i < rs.length; i++) {
    if (rs[i].run != null) {
      withRun++;
      if (rs[i].rec === rs[i].run) at++;
    }
    if (i === 0) continue;
    const d = rs[i].rec - rs[i - 1].rec;
    if (d === 0) continue;
    moves++;
    if (last && Math.sign(d) !== Math.sign(last)) reversals++;
    last = d;
  }
  const recs = rs.map(r => r.rec);
  return {cycles: rs.length, warmUp: rows.filter(r => r.warmUp).length, withRun, atRunning: withRun ? at / withRun : null,
    moves, reversals, min: Math.min(...recs), max: Math.max(...recs)};
}

// panelCycleText is the summary in words.
function panelCycleText(s) {
  if (!s) return "no cycle past the warm-up recommended a count";
  const n = (k, w) => k + " " + w + (k === 1 ? "" : "s");
  return (s.atRunning != null ? "at serving on " + Math.round(s.atRunning * 100) + " % of " + n(s.withRun, "cycle") : n(s.cycles, "cycle") + ", serving not known") +
    " · " + n(s.moves, "move") + " · " + n(s.reversals, "reversal") +
    " · recommended " + (s.min === s.max ? String(s.min) : s.min + "–" + s.max) +
    (s.warmUp ? " · " + n(s.warmUp, "warm-up cycle") + " left out" : "");
}

// panelLineLabel is a chip's label: the controller's lines name their
// source (panelControllerSource), the planner's figure its own.
function panelLineLabel(key, live, sourceKind) {
  const l = panelLine(key);
  if (key === "planned" || key === "needed") return l.label + " · " + panelControllerSource(live, sourceKind);
  if (key === "controllerLat") return l.label + " · " + (sourceKind === "prometheus" ? "controller" : "controller (recorded)") + ", at Serving";
  if (key === "ctlReplay") return panelCtlReplayLabel(live);
  return l.label;
}

// panelLinesOffered are the lines a chart of live offers: the planner's
// figure only beside the controller's, its predicted latency only where the
// source carries it, and the replayed controller's own line only where it
// ran at the default policy (live.advisory) and Planned is the planner's.
function panelLinesOffered(live, chart) {
  return PANEL_LINES.filter(l => l.chart === chart && (l.key !== "planner" || live.controller) && (l.key !== "controllerLat" || live.controllerLatency) &&
    (l.key !== "ctlReplay" || !!live.advisory || !!live.replayOffered));
}

// panelSameCount says role's count is the same in fleets a and b (role
// "fleet": both roles), and false where either has none.
function panelSameCount(a, b, role) {
  if (!a || !b) return false;
  if (role === "fleet") return (a.prefill || 0) === (b.prefill || 0) && (a.decode || 0) === (b.decode || 0);
  return a[role] != null && a[role] === b[role];
}

// panelAbove says role's count of a is above b's (role "fleet": either).
function panelAbove(a, b, role) {
  if (!a || !b) return false;
  if (role === "fleet") return (a.prefill || 0) > (b.prefill || 0) || (a.decode || 0) > (b.decode || 0);
  return a[role] != null && b[role] != null && a[role] > b[role];
}

// panelRepLines are one role's replica lines as drawn under state: each
// key's points [t, v], null where it is not drawn. Needed on auto is drawn
// only where it is above Planned.
function panelRepLines(live, role, state) {
  const at = (r, k) => panelCounts(r[k], role);
  const out = [];
  for (const l of panelLinesOffered(live, "rep")) {
    if (state[l.key] === "off") continue;
    if (l.key === "planner" && state.planner === "auto" && !live.sloSet) continue;
    const pts = live.traffic.map(r => {
      const v = at(r, l.key);
      if (v == null) return [r.t, null];
      if (l.key === "needed" && state.needed === "auto" && !panelAbove(r.needed, r.planned, role)) return [r.t, null];
      return [r.t, v];
    });
    out.push({key: l.key, cls: l.cls, pts});
  }
  return out;
}

// PANEL_SHORT_CAUSE names each reason llmsm_replicas_short gives as the
// marker says it: the share, the limits, or the variant's ceiling.
const PANEL_SHORT_CAUSE = {"share-lent": "share", quota: "limits", gpu: "limits", "node-fit": "limits", "max-replicas": "ceiling"};

// panelCause is why Needed and Planned differ in bucket r for role: the
// causes the controller named, the share where Planned is above Needed (it
// lent the variant GPUs), else "after share/limits".
function panelCause(r, role) {
  if (panelAbove(r.planned, r.needed, role)) return "share";
  const reasons = (r.short && r.short[role]) || [];
  const causes = [...new Set(reasons.map(x => PANEL_SHORT_CAUSE[x]).filter(Boolean))];
  return causes.length ? causes.join(" + ") : "after share/limits";
}

// panelRepMarks are the stretches of a role where the controller's Needed
// and Planned differ, each with its cause: [{t0, t1, cause}]. None where
// the counts are the planner's.
function panelRepMarks(live, role) {
  if (!live.controller) return [];
  const out = [];
  let cur = null;
  for (const r of live.traffic) {
    const n = panelCounts(r.needed, role), p = panelCounts(r.planned, role);
    const differs = n != null && p != null && n !== p;
    const cause = differs ? panelCause(r, role) : "";
    if (cur && (!differs || cause !== cur.cause)) { out.push(cur); cur = null; }
    if (differs && !cur) cur = {t0: r.t, t1: r.t + live.step, cause};
    else if (cur) cur.t1 = r.t + live.step;
  }
  if (cur) out.push(cur);
  return out;
}

// panelRepShade is the gap between Serving and Planned per bucket of a
// role: [{t, lo, hi, kind, n}], kind "short" where Planned is above
// Serving, "spare" where below; none where they agree.
function panelRepShade(live, role) {
  const out = [];
  for (const r of live.traffic) {
    const run = panelCounts(r.running, role), plan = panelCounts(r.planned, role);
    if (run == null || plan == null || run === plan) continue;
    out.push({t: r.t, lo: Math.min(run, plan), hi: Math.max(run, plan), kind: plan > run ? "short" : "spare", n: Math.abs(plan - run)});
  }
  return out;
}

// panelShadeText is what a gap says: "short by n" or "n to spare".
function panelShadeText(s) { return s.kind === "short" ? "short by " + s.n : s.n + " to spare"; }

// panelFigValue is a figure's value, or its fallback estimate's, or null.
function panelFigValue(f) {
  if (!f) return null;
  if (f.value != null) return f.value;
  return f.estimate && f.estimate.value != null ? f.estimate.value : null;
}

// panelAtFigure is the planner's figure of kind priced at a count (at, a
// bucket's entry of panelAtCountRead: {running, planned, needed}), or null.
function panelAtFigure(at, which, kind) {
  const p = at && at[which];
  return p && p[kind] ? p[kind] : null;
}

// panelLatLines are one latency chart's lines at a statistic under state:
// each key's points [t, v] (band: [t, lo, hi]), null where not drawn. The
// lines at Running, Planned and Needed are the plans at each bucket's
// counts, by bucket time (at, panelAtCountRead): one fit, model, statistic
// and load, so a line moves from another only by its count. They collapse
// where two counts are the same, since their predictions are: at Planned
// is drawn only where Planned is not Running, at Needed only where Needed
// is neither, and on auto only where Needed is above Planned. The
// planner's check and its band are the backtest's, per step: fitted on
// part of the window, they are judged against what was measured and are
// never a count's prediction.
function panelLatLines(live, kind, stat, state, at) {
  at = at || {};
  const out = [];
  const shows = k => state[k] !== "off" && panelLinesOffered(live, "lat").some(l => l.key === k);
  const add = (key, pts) => out.push({key, cls: panelLine(key).cls, pts});
  if (shows("measured")) add("measured", live.latency.map(r => [r.t, r[kind][stat] ? r[kind][stat].measured : null]));
  if (shows("check")) add("check", live.latency.map(r => [r.t, r[kind][stat] ? panelFigValue(r[kind][stat].predicted) : null]));
  if (shows("atRunning")) add("atRunning", live.traffic.map(r => [r.t, r.running ? panelFigValue(panelAtFigure(at[r.t], "running", kind)) : null]));
  if (shows("atMeasured")) add("atMeasured", live.traffic.map(r => [r.t, r.running ? panelFigValue(panelAtFigure(at[r.t], "atMeasured", kind)) : null]));
  if (shows("band")) {
    add("band", live.latency.map(r => {
      const p = r[kind][stat];
      const pr = p ? panelProvenance(p.predicted, kind, null, stat) : null;
      return pr && pr.value != null && pr.band > 0 ? [r.t, pr.value * (1 - pr.band), pr.value * (1 + pr.band)] : [r.t, null];
    }));
  }
  if (shows("atPlanned")) {
    add("atPlanned", live.traffic.map(r => !r.planned || panelSameCount(r.planned, r.running, "fleet") ? [r.t, null] :
      [r.t, panelFigValue(panelAtFigure(at[r.t], "planned", kind))]));
  }
  if (shows("atNeeded")) {
    add("atNeeded", live.traffic.map(r => {
      if (!r.needed || panelSameCount(r.needed, r.planned, "fleet") || panelSameCount(r.needed, r.running, "fleet")) return [r.t, null];
      if (state.atNeeded === "auto" && !panelAbove(r.needed, r.planned, "fleet")) return [r.t, null];
      return [r.t, panelFigValue(panelAtFigure(at[r.t], "needed", kind))];
    }));
  }
  if (shows("controllerLat")) add("controllerLat", live.traffic.map(r => [r.t, r.ctlLat[kind] && r.ctlLat[kind][stat] != null ? r.ctlLat[kind][stat] : null]));
  return out;
}

// panelEqualNotes says which of a bucket's counts are the same: "Serving =
// Planned", "Needed = Planned", "Serving = Needed" (role "fleet": both
// roles).
function panelEqualNotes(r, role) {
  if (!r) return [];
  const out = [];
  if (panelSameCount(r.running, r.planned, role)) out.push("Serving = Planned");
  if (panelSameCount(r.needed, r.planned, role)) out.push("Needed = Planned");
  else if (panelSameCount(r.running, r.needed, role)) out.push("Serving = Needed");
  return out;
}

// panelTooltip is what the tooltip lists at t on a chart: every line the
// chart offers, hidden ones too (hidden says so), with its value there, and
// which counts are the same. chart is "rep" (of role) or "lat" (of kind,
// at stat).
// panelTPOTFloorWords is, where a bucket's TPOT target is within the
// measurement error under the lowest TPOT measured (the day plan's
// tpotFloor), that in plain words: the floor priced against the target,
// and that the target is not met as priced. "" otherwise.
function panelTPOTFloorWords(bucket) {
  if (bucket && bucket.floorUnmet) return bucket.floorUnmet;
  return bucket && bucket.tpotFloor && bucket.tpotFloor.words ? bucket.tpotFloor.words : "";
}

// panelCountMissWords is where the controller's count in bucket r misses
// the SLO at the planner's price (at, panelAtCountRead; slo, the screen's),
// in words: the replayed controller's line where it ran at the default
// policy (live.advisory), else Planned where it is the controller's. ""
// where it meets the SLO, or nothing is priced there yet.
function panelCountMissWords(live, r, at, slo) {
  if (!live || !r) return "";
  const which = live.advisory ? "ctlReplay" : live.controller ? "planned" : "";
  if (!which || !r[which]) return "";
  const miss = panelSLOMiss(panelAtFor(at, r, which), slo);
  if (!miss) return "";
  const n = r[which].prefill != null ? r[which].prefill + "/" + r[which].decode : String(r[which].decode);
  return (live.advisory ? "our controller's " : "Planned ") + n + " " + miss + " at the planner's price";
}

function panelTooltip(live, t, o) {
  const bucket = panelNearest(live.traffic, t);
  const step = panelNearest(live.latency, t);
  const all = {};
  for (const l of PANEL_LINES) all[l.key] = "on";
  const items = [];
  if (o.chart === "rep") {
    const shownLines = panelRepLines(live, o.role, o.state);
    for (const l of panelLinesOffered(live, "rep")) {
      const v = bucket ? panelCounts(bucket[l.key], o.role) : null;
      const line = shownLines.find(x => x.key === l.key);
      const p = line && bucket ? line.pts.find(q => q[0] === bucket.t) : null;
      items.push({key: l.key, label: panelLineLabel(l.key, live, o.sourceKind), value: v == null ? "-" : String(v), hidden: !(p && p[1] != null)});
    }
    const notes = panelEqualNotes(bucket, o.role);
    if (bucket && bucket.warmUp) notes.push(PANEL_WARMUP_NOTE);
    if (o.role === "decode" && panelTPOTFloorWords(bucket)) notes.push("planner's decode: " + panelTPOTFloorWords(bucket));
    const miss = panelCountMissWords(live, bucket, o.at, o.slo);
    if (miss) notes.push(miss);
    return {t: bucket ? bucket.t : t, items, notes};
  }
  const lines = panelLatLines(live, o.kind, o.stat, all, o.at);
  const shownLines = panelLatLines(live, o.kind, o.stat, o.state, o.at);
  const notes = panelEqualNotes(bucket, "fleet");
  if (bucket && bucket.warmUp) notes.push(PANEL_WARMUP_NOTE);
  if (o.kind === "tpot" && panelTPOTFloorWords(bucket)) notes.push(panelTPOTFloorWords(bucket));
  const priced = panelAtRateNote(o.at, bucket);
  if (priced) notes.push(priced);
  for (const l of panelLinesOffered(live, "lat")) {
    let value = "-";
    if (l.key === "target") value = o.target != null ? panelSec(o.target) : "-";
    else {
      const line = lines.find(x => x.key === l.key);
      const rows = l.key === "measured" || l.key === "check" || l.key === "band" ? step : bucket;
      const p = line && rows ? line.pts.find(q => q[0] === rows.t) : null;
      if (l.key === "band") value = p && p[1] != null ? panelSec(p[1]) + " – " + panelSec(p[2]) : "-";
      else if (p && p[1] != null) value = panelSec(p[1]);
      else if (l.key === "atPlanned" && bucket && panelSameCount(bucket.planned, bucket.running, "fleet")) value = "as at Serving (Serving = Planned)";
      else if (l.key === "atNeeded" && bucket && panelSameCount(bucket.needed, bucket.planned, "fleet")) value = "as at Planned (Needed = Planned)";
      else if (l.key === "atNeeded" && bucket && panelSameCount(bucket.needed, bucket.running, "fleet")) value = "as at Serving (Serving = Needed)";
    }
    const drawn = l.key === "target" ? o.state.target !== "off" : shownLines.some(x => x.key === l.key && x.pts.some(q => q[1] != null));
    items.push({key: l.key, label: panelLineLabel(l.key, live, o.sourceKind), value, hidden: !drawn});
  }
  return {t: bucket ? bucket.t : t, items, notes};
}

// panelAtRateNote says the rate the lines at Running, Planned and Needed
// are priced at in bucket (at[bucket.t], panelAtCountRead), or "" where
// none was priced there.
function panelAtRateNote(at, bucket) {
  const figs = at && bucket ? at[bucket.t] : null;
  if (!figs) return "";
  const words = f => panelPricedRateWords(f.rate, f.rateFrom, f.mean != null ? f.mean : bucket.lambda);
  const counts = ["running", "planned", "needed"].map(w => figs[w]).find(x => x && x.rate > 0) || null;
  const meas = figs.atMeasured && figs.atMeasured.rate > 0 ? figs.atMeasured : null;
  const parts = [];
  if (counts) parts.push("at Running, Planned and Needed: priced at " + words(counts));
  if (meas) parts.push("at Serving, at the measured load: priced at " + words(meas));
  if (!parts.length) return "";
  return parts.join("; ") + ", at the bucket's own shape and what it measured";
}

// panelPricedRate is the rate a bucket's fleets are priced at, and which
// rate it is: the rate the day plan sized the bucket for (sizedRate,
// "sized"), so a figure beside Needed is read at the load Needed was sized
// for; the bucket's mean ("mean") where the day plan sized none. Null
// where the bucket has neither.
function panelPricedRate(r) {
  if (r && r.sizedRate > 0) return {rate: r.sizedRate, from: "sized", stat: r.sizedFor || ""};
  if (r && r.lambda > 0) return {rate: r.lambda, from: "mean", stat: "mean"};
  return null;
}

// panelPricedRateWords names the rate a figure is priced at: its value and
// which rate it is, beside the bucket's measured mean where they differ.
function panelPricedRateWords(rate, from, mean) {
  const r = panelNum(rate, "r/s") + " r/s";
  if (from !== "sized") return r + ", the bucket's mean";
  const m = mean > 0 && Math.abs(mean - rate) > 5e-5 ? "; measured mean " + panelNum(mean, "r/s") + " r/s" : "";
  return r + ", the rate the day plan sized the bucket for" + m;
}

// panelBucketMix is a plan's mix at a day plan's bucket: the bucket itself
// ({bucket: start}), which the plan prices as the day plan priced it, at
// its own shape and held to what it measured (TTFT, decode's TPOT scale
// and R_q, the rate decode served). step is the day plan's step, seconds
// (live.step): the bucket is the day plan's at that step, so a step other
// than the server's 5m default is sent beside it. Null where the row names
// no bucket.
function panelBucketMix(r, step) {
  if (!r || !r.start) return null;
  return step > 0 && step !== 300 ? {bucket: r.start, step: step + "s"} : {bucket: r.start};
}

// panelAtCountJobs are the plans the lines at Running, Planned and Needed
// need: one per distinct fleet, rate and bucket, so the three are priced
// alike, as the day plan priced the bucket, and differ only by their
// count. Each is priced at the rate the bucket was sized for
// (panelPricedRate) and at the bucket itself (panelBucketMix): at the
// bucket's mean and stated lengths the plan held none of what the bucket
// measured, and priced the fleet Needed was sized on as missing the SLO
// the day plan said it met. Planned is priced where it is not Running's
// (where it is, the line at Running says the same), and Needed where it is
// neither. Each job lists the buckets it prices (uses: {t, which}).
// Running, Planned and Needed share that one rate in every preset, so fewer
// pods never read a lower latency through load. One more job per bucket,
// "atMeasured", prices the running fleet at the bucket's measured mean: the
// figure predicted at Serving at the measured load, drawn beside what was
// measured and never compared with a count.
function panelAtCountJobs(live, hasPrefill) {
  const jobs = new Map();
  for (const r of live.traffic) {
    if (!(r.lambda > 0)) continue;
    const mean = {rate: r.lambda, from: "mean", stat: "mean"}, sized = panelPricedRate(r);
    for (const which of ["running", "planned", "needed", "ctlReplay", "atMeasured"]) {
      const priced = which === "atMeasured" ? mean : sized;
      const f = which === "atMeasured" ? r.running : r[which];
      if (!f || (which !== "running" && which !== "atMeasured" && panelSameCount(f, r.running, "fleet"))) continue;
      if ((which === "needed" || which === "ctlReplay") && panelSameCount(f, r.planned, "fleet")) continue;
      if (which === "ctlReplay" && panelSameCount(f, r.needed, "fleet")) continue;
      const fleet = hasPrefill ? {prefill: f.prefill, decode: f.decode} : {decode: f.decode};
      if (!(fleet.decode >= 1) || (hasPrefill && !(fleet.prefill >= 1))) continue;
      const rate = Math.round(priced.rate * 1e4) / 1e4;
      let mix = panelBucketMix(r, live.step);
      if (!mix) {
        mix = {};
        if (r.I > 0) mix.promptTokens = Math.round(r.I);
        if (r.O > 0) mix.outputTokens = Math.max(1, Math.round(r.O));
      }
      const key = JSON.stringify([fleet, rate, mix]);
      if (!jobs.has(key)) jobs.set(key, {key, fleet, rate, rateFrom: priced.from, mean: r.lambda, mix, uses: []});
      jobs.get(key).uses.push({t: r.t, which});
    }
  }
  return [...jobs.values()];
}

// panelAtCountRequest is job's plan: base (a plan request with no fleet or
// traffic of its own) at the job's fleet, rate and mix. A bucket's mix
// stands alone: it states no length beside it.
function panelAtCountRequest(base, job) {
  const traffic = Object.assign({}, base.traffic || {}, {classes: {critical: {rate: job.rate}}});
  if (job.mix.bucket) traffic.mix = job.mix;
  else if (Object.keys(job.mix).length) traffic.mix = Object.assign({}, (base.traffic && base.traffic.mix) || {}, job.mix);
  return Object.assign({}, base, {fleet: job.fleet, traffic});
}

// panelAtCountRead prices o.jobs on POST /v1/plan (o.ask), o.width at
// once, and returns the figures by bucket time: at[t][which] = {ttft,
// tpot}, the plan's figures at its rate. A plan that fails leaves its
// buckets without a figure. It stops where o.current() turns false and
// then returns null; o.progress(at) draws as plans land. o.cache (a Map by
// job key, the caller's to drop when the SLO or the inputs move) holds each
// job's plan, priced or still on the wire: a later reading that asks the
// same fleet, rate and shape waits on it and posts nothing. o.signal, where
// given, goes with every ask: the caller aborts it with the cache, so plans
// no reading will use are cut off. A failed plan is not kept.
async function panelAtCountRead(o) {
  const at = {};
  const cache = o.cache || null;
  // Each figure carries the rate it was priced at, and which rate that is.
  const toFig = job => plan => ({ttft: plan.ttft && plan.ttft.line ? plan.ttft.line.atRate.figure : null, tpot: plan.tpot ? plan.tpot.atRate.figure : null,
    rate: job.rate, rateFrom: job.rateFrom || "", mean: job.mean != null ? job.mean : null});
  let next = 0;
  const run = async () => {
    while (next < o.jobs.length) {
      // A What-if plan on the wire goes first (o.hold): the lines wait.
      if (o.hold) await panelHold(o);
      if (!o.current()) return;
      if (next >= o.jobs.length) break;
      const job = o.jobs[next++];
      let p = cache ? cache.get(job.key) : null;
      if (!p) {
        p = Promise.resolve().then(() => o.ask("POST", "v1/plan", panelAtCountRequest(o.base, job), o.signal)).then(toFig(job));
        if (cache) {
          cache.set(job.key, p);
          p.catch(() => { if (cache.get(job.key) === p) cache.delete(job.key); });
        }
      }
      let fig = null;
      try {
        fig = await p;
      } catch (e) {
        fig = {ttft: null, tpot: null, error: e.message};
      }
      if (!o.current()) return;
      for (const u of job.uses) (at[u.t] = at[u.t] || {})[u.which] = fig;
      if (o.progress) o.progress(at);
    }
  };
  await Promise.all(Array.from({length: Math.max(1, Math.min(o.width || 4, o.jobs.length))}, run));
  return o.current() ? at : null;
}

// PANEL_TRAFFIC are the traffic charts of each mode: the key, its symbol,
// its unit and what it is read from.
const PANEL_TRAFFIC = {
  requests: [
    {key: "lambda", sym: "λ", unit: "r/s", label: "Request rate", from: "measured, router"},
    {key: "I", sym: "I", unit: "tokens", label: "Prompt length", from: "measured, mean"},
    {key: "h", sym: "h", unit: "", label: "Prefix hit", from: "measured, decode rows"},
    {key: "O", sym: "O", unit: "tokens", label: "Output length", from: "measured, mean"},
  ],
  tokens: [
    {key: "lI", sym: "λ·I", unit: "tok/s", label: "Prompt tokens", from: "λ × I"},
    {key: "C", sym: "C", unit: "tok/s", label: "Cached prompt tokens", from: "λ × I × h"},
    {key: "U", sym: "U", unit: "tok/s", label: "Computed prompt tokens", from: "λ × I × (1 − h)"},
    {key: "G", sym: "G", unit: "tok/s", label: "Generated tokens", from: "λ × O"},
  ],
};

// panelNum is a number short: k and M past a thousand.
function panelNum(v, unit) {
  if (v == null || !isFinite(v)) return "-";
  if (unit === "") return v.toFixed(2);
  const a = Math.abs(v);
  if (a >= 1e6) return (v / 1e6).toFixed(2) + "M";
  if (a >= 1e4) return (v / 1e3).toFixed(1) + "k";
  if (a >= 100) return v.toFixed(0);
  return v.toFixed(a >= 10 ? 1 : 2);
}

// panelShort is v to three significant figures, trailing zeros dropped,
// as the server's assumed lines write a learned figure (shortNum): a prompt
// cv of 3 reads 3 in both, never 3 beside 3.00.
function panelShort(v) {
  if (v == null || !isFinite(v)) return "-";
  const a = Math.abs(v);
  if (a >= 100 || a === 0) return String(Math.round(v));
  const d = 2 - Math.floor(Math.log10(a));
  return String(Number(v.toFixed(d)));
}

// PANEL_W and PANEL_H are a chart's viewBox; PANEL_PAD its margins.
const PANEL_W = 640, PANEL_H = 150;
const PANEL_PAD = {l: 48, r: 10, t: 8, b: 20};

// panelX maps a time onto a chart's x.
function panelX(t, t0, t1) { return PANEL_PAD.l + (t - t0) / Math.max(t1 - t0, 1) * (PANEL_W - PANEL_PAD.l - PANEL_PAD.r); }

// panelChart is one chart's markup: each series a path over the window,
// broken where a point is missing, on a y axis from 0 to the most any
// series reaches (or the target drawn). series is [{name, cls, pts: [[t,
// v]], dashed}]; o.target draws a horizontal line, o.fmt the y labels.
function panelChart(series, t0, t1, o) {
  o = o || {};
  let ymax = o.target != null ? o.target * 1.2 : 0;
  for (const s of series) for (const [, v] of s.pts) if (v != null && isFinite(v)) ymax = Math.max(ymax, v);
  if (!(ymax > 0)) ymax = 1;
  ymax *= 1.08;
  const y = v => PANEL_H - PANEL_PAD.b - v / ymax * (PANEL_H - PANEL_PAD.t - PANEL_PAD.b);
  const fmt = o.fmt || (v => panelNum(v, o.unit));
  let m = `<svg class="pchart" viewBox="0 0 ${PANEL_W} ${PANEL_H}" role="img" aria-label="${esc(o.aria || "")}" data-t0="${t0}" data-t1="${t1}">`;
  for (const f of [0, 0.5, 1]) {
    const yy = y(ymax / 1.08 * f).toFixed(1);
    m += `<line class="pgrid" x1="${PANEL_PAD.l}" x2="${PANEL_W - PANEL_PAD.r}" y1="${yy}" y2="${yy}"/>` +
      `<text class="ptick" x="${PANEL_PAD.l - 4}" y="${yy}" text-anchor="end" dy="0.3em">${esc(fmt(ymax / 1.08 * f))}</text>`;
  }
  if (o.target != null) {
    const yy = y(o.target).toFixed(1);
    m += `<line class="ptarget" data-target="${o.target}" x1="${PANEL_PAD.l}" x2="${PANEL_W - PANEL_PAD.r}" y1="${yy}" y2="${yy}"/>`;
  }
  for (const s of series) {
    let d = "", pen = false;
    for (const [t, v] of s.pts) {
      if (v == null || !isFinite(v)) { pen = false; continue; }
      d += (pen ? "L" : "M") + panelX(t, t0, t1).toFixed(1) + "," + y(v).toFixed(1);
      pen = true;
    }
    if (d) m += `<path class="pline ${esc(s.cls || "")}" data-series="${esc(s.name)}" d="${d}"${s.dashed ? ' stroke-dasharray="5 4"' : ""}/>`;
  }
  const hrs = (t1 - t0) / 3600;
  for (const f of [0, 0.5, 1]) {
    const t = t0 + f * (t1 - t0);
    const label = f === 1 ? "end" : "−" + (hrs * (1 - f)).toFixed(hrs >= 10 ? 0 : 1) + " h";
    m += `<text class="ptick" x="${panelX(t, t0, t1).toFixed(1)}" y="${PANEL_H - 4}" text-anchor="${f === 0 ? "start" : f === 1 ? "end" : "middle"}">${label}</text>`;
  }
  m += `<line class="pcross" x1="0" x2="0" y1="${PANEL_PAD.t}" y2="${PANEL_H - PANEL_PAD.b}" visibility="hidden"/>`;
  return m + "</svg>";
}

// panelNearest is the row of rows (each with t) nearest t, or null.
function panelNearest(rows, t) {
  let best = null;
  for (const r of rows) if (best == null || Math.abs(r.t - t) < Math.abs(best.t - t)) best = r;
  return best;
}

// panelTrafficCharts is the traffic charts of a mode, one per quantity.
function panelTrafficCharts(live, mode) {
  return PANEL_TRAFFIC[mode].map(c => ({key: c.key, title: `${c.label} (${c.sym}${c.unit ? ", " + c.unit : ""})`, from: c.from,
    markup: panelChart([{name: c.key, cls: "measured", pts: live.traffic.map(r => [r.t, r[c.key]])}], live.t0, live.t1,
      {unit: c.unit, aria: c.label + " over the window"})}));
}

// panelLatencyChart is one latency's chart at a statistic: measured and
// predicted over the backtest's steps, and the target.
function panelLatencyChart(live, kind, stat, target) {
  const meas = live.latency.map(r => [r.t, r[kind][stat] ? r[kind][stat].measured : null]);
  const pred = live.latency.map(r => {
    const p = r[kind][stat];
    if (!p) return [r.t, null];
    const f = p.predicted;
    return [r.t, f.value != null ? f.value : f.estimate && f.estimate.value != null ? f.estimate.value : null];
  });
  return panelChart([{name: kind + "-" + stat + "-measured", cls: "measured", pts: meas},
    {name: kind + "-" + stat + "-predicted", cls: "predicted", pts: pred, dashed: true}], live.t0, live.t1,
  {target, fmt: panelSec, aria: kind.toUpperCase() + " " + stat + ", measured against predicted"});
}

// panelLatencyNow is the latest step's predicted figure at a statistic,
// with its provenance, and the measured one.
function panelLatencyNow(live, kind, stat, ctx) {
  for (let i = live.latency.length - 1; i >= 0; i--) {
    const p = live.latency[i][kind][stat];
    if (p && !live.latency[i].excluded) return {t: live.latency[i].t, measured: p.measured, prov: panelProvenance(p.predicted, kind, ctx, stat)};
  }
  return null;
}

// panelPredictedNow is the planner's figure of kind at Serving at the live
// point (panelLastComplete), with its provenance and the rate it was priced
// at: the plan at the running count (at, panelAtCountRead), one fit with
// the lines at Planned and at Needed. which is "atMeasured" (the default:
// at the bucket's measured mean, beside what was measured) or "running"
// (at the rate Planned and Needed are priced at, for a count comparison).
// The check of the planner is fitted on part of the window and is never
// this figure. Null where the live point has no running count; {t, prov:
// null} while its plan is still being priced.
function panelPredictedNow(live, at, kind, ctx, stat, which) {
  which = which || "atMeasured";
  const lp = panelLastComplete(live);
  if (!lp || !(lp.running || lp.provided)) return null;
  const figs = at && at[lp.t] ? at[lp.t][which] : null;
  const f = panelAtFigure(at && at[lp.t], which, kind);
  return {t: lp.t, prov: f ? panelProvenance(f, kind, ctx, stat) : null,
    rate: figs && figs.rate > 0 ? figs.rate : null, rateFrom: figs ? figs.rateFrom || "" : ""};
}

// panelCounts reads a role's count off a day plan's fleet, null where none.
function panelCounts(f, role) { return f && f[role] != null ? f[role] : null; }

// panelReplicaChart is one role's provided and suggested replicas, and,
// beside the controller's, the planner's as a faint comparison line.
function panelReplicaChart(live, role) {
  const series = [{name: role + "-provided", cls: "measured", pts: live.traffic.map(r => [r.t, panelCounts(r.provided, role)])},
    {name: role + "-suggested", cls: "predicted", pts: live.traffic.map(r => [r.t, panelCounts(r.suggested, role)]), dashed: true}];
  if (live.controller) series.push({name: role + "-planner", cls: "planner", pts: live.traffic.map(r => [r.t, panelCounts(r.planner, role)]), dashed: true});
  return panelChart(series, live.t0, live.t1,
    {fmt: v => v.toFixed(0), aria: role + " replicas, provided and " + panelSuggestedLabel(live) + (live.controller ? ", beside the " + PANEL_PLANNER_LINE + "'s" : "")});
}

// panelSizedBy is which analyzers the controller's suggestion for role at
// row r came from and the decision path, as the bucket says
// (DayController.sizedBy, paths): "" where it says nothing.
function panelSizedBy(r, role) {
  const by = (r.sizedBy && r.sizedBy[role]) || [], paths = (r.paths && r.paths[role]) || [];
  if (!by.length) return "";
  return "; sized by " + by.join(" and ") + (by.length === 1 ? " alone" : "") + (paths.length ? " (" + paths.join(", ") + ")" : "");
}

// panelWhy is why the suggested count of a role differs from the one
// provided, at the latest bucket that has both, naming whose suggestion it
// is: the controller's, or the planner's at the SLO; and, for the
// controller's, which analyzers sized it where the bucket says
// (panelSizedBy).
function panelWhy(live, role) {
  const who = live.controller ? "suggested by the controller" : "suggested by the planner";
  const slo = live.controller ? "" : " at the SLO";
  for (let i = live.traffic.length - 1; i >= 0; i--) {
    const r = live.traffic[i];
    const has = panelCounts(r.provided, role), wants = panelCounts(r.suggested, role);
    if (has == null || wants == null) continue;
    const at = r.suggested.atLeast ? "at least " : "";
    const by = live.controller ? panelSizedBy(r, role) : "";
    if (wants > has) return `${at}${wants} ${who}, ${has} provided: ${wants - has} short${slo}${by}`;
    if (wants < has) return `${at}${wants} ${who}, ${has} provided: ${has - wants} to spare${slo}${by}`;
    return `${has} provided, as ${who}${by}`;
  }
  return live.controller ? "no bucket of the window has the controller's figure" : "no bucket of the window was sized";
}

// PANEL_GRID_BUDGET is the most fleets the grid prices: one plan each, from
// 0.5 s (small fleets) to 2.2 s (large) the first time a fleet is priced on
// a live window, measured on the panel review, so a full matrix lands in
// about a minute behind its labelled rows. Past it the farthest pairs from
// the suggested fleet are left out, and the grid says how many
// (panelGridFleets' cut).
const PANEL_GRID_BUDGET = 36;

// panelGridFleets is the candidate fleets the grid prices: the provided
// one, the suggested one and the planner's at the SLO where the suggested
// one is the controller's (planner, else null), labelled, then every pair
// of the matrix around them: each prefill count from one under the least
// of the three to one over the most, by each decode count the same way
// (a count at least 1). So a rebalance (one prefill fewer, one decode
// more) is priced, and every decode count between a short controller's and
// the planner's. The planner's is its own row because the controller sizes
// at the SLO it is configured for, which need not be the one on screen: its
// fleet can miss a target the planner's meets, and the grid then shows
// both. The unlabelled pairs are taken nearest the suggested fleet first,
// up to budget fleets in all; the list's cut is how many pairs were left
// out, and total how many the matrix holds. settled, where given, is the
// fleet the deployment settles at while fewer serve (a rolling update or a
// restart: DayBucket.Settled), labelled PANEL_GRID_SETTLED so the headroom
// at the full fleet is priced beside the headroom at what served.
function panelGridFleets(provided, suggested, hasPrefill, planner, budget, settled) {
  const cap = budget > 0 ? budget : PANEL_GRID_BUDGET;
  const out = [];
  const fleetOf = (p, d) => (d >= 1 && (!hasPrefill || p >= 1)) ? {prefill: hasPrefill ? p : 0, decode: d} : null;
  const add = (f, label) => {
    const key = f.prefill + "/" + f.decode;
    const had = out.find(x => x.key === key);
    if (had) { if (label && !had.labels.includes(label)) had.labels.push(label); return; }
    out.push({key, fleet: f, labels: label ? [label] : []});
  };
  const pv = provided || {}, sv = suggested || provided || {};
  for (const [c, label] of [[pv, "provided"], [sv, "suggested"], [planner, PANEL_GRID_PLANNER], [settled || null, PANEL_GRID_SETTLED]]) {
    const f = c ? fleetOf(c.prefill, c.decode) : null;
    if (f) add(f, label);
  }
  const named = out.length;
  if (!named) return Object.assign(out, {cut: 0, total: 0});
  const span = role => {
    const v = out.map(x => x.fleet[role]);
    return [Math.max(1, Math.min(...v) - 1), Math.max(...v) + 1];
  };
  const [p0, p1] = hasPrefill ? span("prefill") : [0, 0];
  const [d0, d1] = span("decode");
  const centre = fleetOf(sv.prefill, sv.decode) || out[0].fleet;
  const rest = [];
  for (let p = p0; p <= p1; p++) {
    for (let d = d0; d <= d1; d++) {
      const f = fleetOf(p, d);
      if (f && !out.some(x => x.fleet.prefill === f.prefill && x.fleet.decode === f.decode)) rest.push(f);
    }
  }
  const dist = f => Math.abs(f.prefill - centre.prefill) + Math.abs(f.decode - centre.decode);
  rest.sort((a, b) => dist(a) - dist(b) || (a.prefill + a.decode) - (b.prefill + b.decode) || a.prefill - b.prefill);
  const room = Math.max(0, cap - named);
  for (const f of rest.slice(0, room)) add(f, "");
  return Object.assign(out, {cut: Math.max(0, rest.length - room), total: named + rest.length, budget: cap});
}

// panelGridProgressWords says how far the grid's pricing has come while it
// is still pricing ("pricing pairs 4 of 36: ..."), "" once it is done.
function panelGridProgressWords(grid) {
  if (!grid || grid.done || !grid.rows) return "";
  const of = grid.total > 0 ? grid.total - (grid.cut || 0) : null;
  return `pricing pairs ${grid.rows.length}${of != null ? " of " + of : ""}: the matrix fills in as each plan lands`;
}

// panelGridCutWords says how many pairs of the matrix the grid left out,
// "" where it priced them all.
function panelGridCutWords(grid) {
  if (!grid || !(grid.cut > 0)) return "";
  return `priced ${grid.total - grid.cut} of the ${grid.total} pairs (the grid prices at most ${grid.budget || PANEL_GRID_BUDGET}): ` +
    `the ${grid.cut} farthest from the suggested fleet are not priced`;
}

// PANEL_GRID_PLANNER labels the planner's fleet at the SLO in the grid.
const PANEL_GRID_PLANNER = "planner at this SLO";
// PANEL_GRID_SETTLED labels the fleet the deployment settles at, priced in
// the grid where fewer serve at the live point (DayBucket.Settled).
const PANEL_GRID_SETTLED = "settled";

// panelSaturatedAt says plan's decode is saturated at rate: the TPOT at the
// rate, or a point of its TPOT curve at or under the rate, is refused as
// saturated (RefusedSaturated). No TPOT holds there, so a limit or a
// headroom percentage read as a plain number would be a figure that is not
// there; the page says "saturated" instead.
//
// A figure past the measured ceiling (PastMeasuredSequences) is refused as
// saturated too, but nothing queues there: the line still carries the
// rate, read past its data. It is not saturation (panelPastMeasuredAt).
function panelSaturatedAt(plan, rate) {
  const flagged = f => (f && f.flags) || [];
  return panelTPOTAtOrUnder(plan, rate, f => flagged(f).includes("RefusedSaturated") && !flagged(f).includes("PastMeasuredSequences"));
}

// panelPastMeasuredAt says plan's decode is past the measured range at
// rate, and not saturated (panelSaturatedAt): the TPOT at the rate, or a
// point of its curve at or under it, puts more sequences on each decode
// replica than any was measured to run, times its line's band
// (PastMeasuredSequences). The figure is the line read past its data,
// with the line's band: an answer, never "decode cannot keep up".
function panelPastMeasuredAt(plan, rate) {
  return !panelSaturatedAt(plan, rate) && panelTPOTAtOrUnder(plan, rate, f => !!(f && (f.flags || []).includes("PastMeasuredSequences")));
}

// PANEL_PAST_MEASURED_WORDS say what a figure past the measured range is.
const PANEL_PAST_MEASURED_WORDS = "past the measured range: each decode replica would run more sequences than any was measured to run, " +
  "so this is the line read past its data, within its band, and no count is sized there";

// panelTPOTAtOrUnder says the TPOT at rate, or a point of plan's TPOT
// curve at or under rate, is a figure pick says yes to.
function panelTPOTAtOrUnder(plan, rate, pick) {
  const tp = plan && plan.tpot;
  if (!tp || !(rate > 0)) return false;
  if (tp.atRate && pick(tp.atRate.figure)) return true;
  return (tp.curve || []).some(p => p && p.rate <= rate * (1 + 1e-9) && pick(p.figure));
}

// panelGridRow is one candidate fleet's row from its plan at the rate:
// the TTFT and TPOT there with their provenance, the most it serves under
// the SLO, and whether that reaches the rate; a fleet saturated at the
// rate (panelSaturatedAt) reads "saturated", with no limit.
function panelGridRow(cand, plan, rate, ctx) {
  // A fleet with no prefill role is priced on the aggregated models
  // (plan.aggregated): its pods' TTFT, TPOT and limit, provisional.
  const agg = plan.aggregated || null;
  const ttftFig = agg ? agg.ttftAt || null : plan.ttft && plan.ttft.line ? plan.ttft.line.atRate.figure : null;
  const ttft = panelProvenance(ttftFig, "ttft", ctx, plan.ttft && plan.ttft.statistic);
  const tpot = plan.tpot ? panelProvenance(agg ? agg.tpotAt || null : plan.tpot.atRate.figure, "tpot", ctx, plan.tpot.statistic) : null;
  const L = panelLimit(agg ? agg.limit : plan.limits && plan.limits.fleet ? plan.limits.fleet : {}, agg ? null : plan.limits);
  const on = (L.fallback ? " (on the fallback figure, " + L.text + " r/s)" : "") +
    (agg ? " · provisional, aggregated" + ((agg.flags || []).includes("TTFTNotPriced") ? ": TTFT not priced, a lower bound" : "") : "");
  let verdict, meets = false;
  if (panelSaturatedAt(plan, rate)) {
    return {cand, ttft, tpot, max: null, maxText: "saturated", limit: L, saturated: true,
      verdict: "saturated at " + panelNum(rate, "r/s") + " r/s: decode cannot keep up, so no TPOT holds there" + on, meets};
  }
  if (panelPastMeasuredAt(plan, rate)) {
    return {cand, ttft, tpot, max: null, maxText: "past the measured range", limit: L, pastMeasured: true,
      verdict: "at " + panelNum(rate, "r/s") + " r/s, " + PANEL_PAST_MEASURED_WORDS + on, meets};
  }
  if (L.value == null) verdict = "no figure: " + L.note;
  else if (L.bound === "atMost" && L.value >= rate) verdict = "not known: at most " + panelNum(L.value, "r/s") + " r/s" + on;
  else if (L.value >= rate) { verdict = "meets the SLO at " + panelNum(rate, "r/s") + " r/s" + on; meets = true; }
  else verdict = "misses: serves " + (L.fallback ? L.text : panelNum(L.value, "r/s")) + " r/s" + on;
  return {cand, ttft, tpot, max: L.value, maxText: L.value != null ? L.text + (L.fallback ? " " + L.band : "") : L.text, limit: L, verdict, meets};
}

// PANEL_TIE_KEYS are the seven sliders, in order: the request quantities
// first, then the token rates.
const PANEL_TIE_KEYS = ["lambda", "I", "h", "O", "C", "U", "G"];

// PANEL_TIE_REQUEST are the request quantities: the ones a lock may hold.
const PANEL_TIE_REQUEST = ["lambda", "I", "h", "O"];

// PANEL_TIE_LIMITS bound each traffic quantity: h stops at 0.99 and U at 1
// token a second, so the planner's shape parser (which refuses h = 1) never
// sees the edge. A page may pass narrower ones (panelTieLimits).
const PANEL_TIE_LIMITS = {lambda: [0.01, 10000], I: [1, 1048576], h: [0, 0.99], O: [1, 1048576], C: [0, Infinity], U: [1, Infinity], G: [0, Infinity]};

// PANEL_TIE_ORDER is what each slider holds by default, after any locked
// request quantity: lambda, I, h or O the other three request quantities; C
// or U lambda and O (O first: lambda = G / O) and the other input rate; G O,
// then I and h, so that C and U scale with lambda.
const PANEL_TIE_ORDER = {lambda: ["I", "h", "O"], I: ["lambda", "h", "O"], h: ["lambda", "I", "O"], O: ["lambda", "I", "h"],
  C: ["O", "lambda", "U"], U: ["O", "lambda", "C"], G: ["O", "I", "h"]};

// PANEL_TIE_DEFS are each quantity's symbol, label, unit, the identity it is
// solved from when a link moves it, and how its value is written.
const PANEL_TIE_DEFS = {
  lambda: {sym: "λ", label: "Request rate λ", unit: "r/s", why: "λ = G / O", fmt: x => panelFixed(x, 1)},
  I: {sym: "I", label: "Mean input I", unit: "tok/req", why: "I = (C + U) / λ", fmt: x => panelFixed(x, 0)},
  h: {sym: "h", label: "Cache hit rate h", unit: "%", why: "h = C / (C + U)", fmt: x => (x * 100).toFixed(1)},
  O: {sym: "O", label: "Mean output O", unit: "tok/req", why: "O = G / λ", fmt: x => panelTokens(x)},
  C: {sym: "C", label: "Cached input C", unit: "tok/s", why: "C = λ·I·h", fmt: x => panelFixed(x, 0)},
  U: {sym: "U", label: "Uncached input U", unit: "tok/s", why: "U = λ·I·(1−h)", fmt: x => panelFixed(x, 0)},
  G: {sym: "G", label: "Output G", unit: "tok/s", why: "G = λ·O", fmt: x => panelFixed(x, 0)},
};

// panelTokens is a token count: whole from 100 up ("1,057", never
// "1,057.0"), one decimal under it (PAGE-AUDIT-9q dev 12).
function panelTokens(x) {
  return panelFixed(x, x != null && Math.abs(x) >= 100 ? 0 : 1);
}

// panelFixed is x with d decimals and thousands separated by commas.
function panelFixed(x, d) {
  if (x == null || !isFinite(x)) return "-";
  const s = Math.abs(x).toFixed(d), dot = s.indexOf(".");
  const whole = dot < 0 ? s : s.slice(0, dot), frac = dot < 0 ? "" : s.slice(dot);
  return (x < 0 ? "-" : "") + whole.replace(/\B(?=(\d{3})+(?!\d))/g, ",") + frac;
}

// panelTied is the token rates of the request quantities.
function panelTied(v) {
  return {lambda: v.lambda, I: v.I, h: v.h, O: v.O, lI: v.lambda * v.I, C: v.lambda * v.I * v.h, U: v.lambda * v.I * (1 - v.h), G: v.lambda * v.O};
}

// panelTieSolve is every quantity the fixed ones f determine, through
// S = lambda*I = C + U; null where they do not.
function panelTieSolve(f) {
  const has = x => x !== undefined && x !== null;
  const v = {};
  for (const k of PANEL_TIE_KEYS) v[k] = has(f[k]) ? f[k] : null;
  let S = null;
  for (let pass = 0; pass < 6; pass++) {
    if (S === null) {
      if (has(v.C) && has(v.U)) S = v.C + v.U;
      else if (has(v.lambda) && has(v.I)) S = v.lambda * v.I;
      else if (has(v.C) && has(v.h) && v.h > 0) S = v.C / v.h;
      else if (has(v.U) && has(v.h) && v.h < 1) S = v.U / (1 - v.h);
    }
    if (S !== null) {
      if (!has(v.h) && S > 0) {
        if (has(v.C)) v.h = v.C / S;
        else if (has(v.U)) v.h = 1 - v.U / S;
      }
      if (!has(v.lambda) && has(v.I)) v.lambda = S / v.I;
      if (!has(v.I) && has(v.lambda)) v.I = S / v.lambda;
      if (has(v.h)) {
        if (!has(v.C)) v.C = S * v.h;
        if (!has(v.U)) v.U = S * (1 - v.h);
      }
    }
    if (!has(v.lambda) && has(v.G) && has(v.O)) v.lambda = v.G / v.O;
    if (!has(v.O) && has(v.G) && has(v.lambda)) v.O = v.G / v.lambda;
    if (!has(v.G) && has(v.lambda) && has(v.O)) v.G = v.lambda * v.O;
  }
  return v;
}

// panelTiePlan moves key to x from base (all seven): the locked request
// quantities are held first, then key's default holds (PANEL_TIE_ORDER),
// each only where the ones before do not already fix it, until four are
// fixed. held is what it held, in order; broken the locked quantities the
// move would change anyway, which refuse it.
function panelTiePlan(base, locks, key, x) {
  const fixed = {[key]: x}, held = [];
  let n = 1;
  const cand = PANEL_TIE_REQUEST.filter(k => locks[k] && k !== key).concat(PANEL_TIE_ORDER[key], PANEL_TIE_KEYS);
  for (const k of cand) {
    if (n === 4 || k in fixed) continue;
    if (panelTieSolve(fixed)[k] !== null) continue;
    fixed[k] = base[k];
    held.push(k);
    n++;
  }
  const r = panelTieSolve(fixed);
  const broken = PANEL_TIE_REQUEST.filter(k => locks[k] && k !== key && Math.abs(r[k] - base[k]) > 1e-12 * Math.max(1, Math.abs(base[k])));
  return {r, held, fixed, broken};
}

// panelTieWithin says every quantity of r is within limits.
function panelTieWithin(r, limits) {
  return PANEL_TIE_KEYS.every(k => {
    const lim = limits[k];
    return r[k] !== null && isFinite(r[k]) && (!lim || (r[k] >= lim[0] - 1e-12 && r[k] <= lim[1] + 1e-12));
  });
}

// panelTieMove is the sticky note's move: key set to x from the request
// quantities v, by panelTiePlan, held to the limits. x past key's own limit
// stops at it; where the move takes a linked quantity past its limit, the
// moved slider stops where the first one reaches it (clamp names it). It
// returns the new request quantities v (null where a lock refuses the
// move: blocked names the locks, why says to unlock one), whether it
// stopped short and why, what it held, the fixed quantities it solved from
// (panelTieWhy), and the quantities the link moved (linked).
function panelTieMove(v, key, x, locks, limits) {
  locks = locks || {O: true};
  limits = limits || PANEL_TIE_LIMITS;
  const base = panelTied(v), D = PANEL_TIE_DEFS;
  const own = limits[key] || [-Infinity, Infinity];
  const want = Math.min(own[1], Math.max(own[0], x));
  let clamp = want !== x ? key : null;
  let p = panelTiePlan(base, locks, key, want);
  if (p.broken.length) {
    return {v: null, blocked: p.broken, held: [], linked: [], stopped: false, clamp: null, from: base[key], to: base[key],
      why: `${D[key].sym} cannot move: it would change the locked ${p.broken.map(k => D[k].sym).join(", ")} (${D[key].why}); unlock one`};
  }
  if (!panelTieWithin(p.r, limits)) {
    const b0 = base[key];
    let lo = 0, hi = 1;
    for (let i = 0; i < 80; i++) {
      const mid = (lo + hi) / 2;
      if (panelTieWithin(panelTiePlan(base, locks, key, b0 + mid * (want - b0)).r, limits)) lo = mid; else hi = mid;
    }
    const over = panelTiePlan(base, locks, key, b0 + hi * (want - b0)).r;
    clamp = PANEL_TIE_KEYS.find(k => k !== key && limits[k] && !(over[k] >= limits[k][0] && over[k] <= limits[k][1])) || clamp;
    p = panelTiePlan(base, locks, key, b0 + lo * (want - b0));
    if (!panelTieWithin(p.r, limits)) p = {r: base, held: [], fixed: {}, broken: []};
  }
  const r = p.r;
  const linked = PANEL_TIE_KEYS.filter(k => k !== key && Math.abs(r[k] - base[k]) > 1e-9 * Math.max(1, Math.abs(base[k])));
  const stopped = clamp != null;
  const why = !stopped ? "" : clamp === key ? `${D[key].sym} reached its limit` : `a linked quantity reached its limit: ${D[clamp].sym}`;
  return {v: {lambda: r.lambda, I: r.I, h: r.h, O: r.O}, stopped, why, clamp, held: p.held, fixed: p.fixed, linked, blocked: null,
    from: base[key], to: r[key], target: x, base};
}

// panelTieWhy names the identity a linked quantity was solved from.
function panelTieWhy(k, fixed) {
  if (k === "lambda") return fixed && !("G" in fixed && "O" in fixed) && "I" in fixed ? "λ = (C + U) / I" : "λ = G / O";
  return PANEL_TIE_DEFS[k].why;
}

// panelTieCaption is what the sliders' caption says of the last move m
// (panelTieMove's answer, with its key), a lock changed (lock: the key, on),
// or nothing yet; cur is the request quantities now, locks the locks. tone
// is how it reads: muted, link, warn (stopped at a limit) or bad (refused).
function panelTieCaption(m, cur, locks) {
  const D = PANEL_TIE_DEFS;
  if (!m) return {text: "At the live point. Drag any slider; tied sliders move with it and flash.", tone: "muted"};
  if (m.lock) {
    const on = PANEL_TIE_REQUEST.filter(k => locks[k]).map(k => D[k].sym);
    return {text: (m.on ? "Locked " : "Unlocked ") + D[m.lock].sym + ". Held first when a token slider moves: " +
      (on.length ? on.join(", ") : "nothing locked, the default holds O") + ".", tone: "muted"};
  }
  const d = D[m.key];
  if (m.blocked) return {text: d.label + " cannot move: it would change the locked " + m.blocked.map(k => D[k].sym).join(", ") + " (" + d.why + "). Unlock one.", tone: "bad"};
  const now = panelTied(cur);
  const held = m.held.map(k => D[k].sym + (locks[k] ? " (locked)" : "")).join(", ");
  const moved = m.linked.map(k => D[k].sym + " " + D[k].fmt(m.base[k]) + " → " + D[k].fmt(now[k]) + " (" + panelTieWhy(k, m.fixed) + ")").join("; ");
  let t = "Moved " + d.sym + " " + d.fmt(m.from) + " → " + d.fmt(m.to) + ". Held: " + (held || "nothing") + ". " +
    (moved ? "Moved by link: " + moved + "." : "Nothing else moved.");
  if (m.clamp) t += " Stopped: " + D[m.clamp].label + " reached its limit.";
  return {text: t, tone: m.clamp ? "warn" : "link"};
}

// PANEL_TIE_TYPED are the request quantities a value may be typed for,
// past the slider's track, up to PANEL_TIE_LIMITS.
const PANEL_TIE_TYPED = ["lambda", "I", "O"];

// panelTieLimits are the What-if sliders' limits around the live point:
// each request quantity from a tenth of its live value to four times it,
// widened to the least and the most the window measured (day, from
// panelDayRange) and to the point at (a value typed past the track), all
// within PANEL_TIE_LIMITS; h from 0 to 0.99, and the token rates from the
// least to the most the request quantities reach, so that a slider's track
// spans what the others allow. With an evening O of 200 the track stopped
// at 800 while the morning measured 1,100.
function panelTieLimits(live, day, at) {
  const L = PANEL_TIE_LIMITS, out = {};
  const span = (k, x) => {
    let lo = x > 0 ? x / 10 : L[k][0], hi = x > 0 ? x * 4 : L[k][0] * 100;
    const r = day && day[k];
    if (r && isFinite(r[0]) && isFinite(r[1]) && r[0] > 0) { lo = Math.min(lo, r[0]); hi = Math.max(hi, r[1]); }
    const p = at && at[k];
    if (p > 0 && isFinite(p)) { lo = Math.min(lo, p); hi = Math.max(hi, p); }
    return [Math.max(L[k][0], lo), Math.min(L[k][1], hi)];
  };
  out.lambda = span("lambda", live.lambda);
  out.I = span("I", live.I);
  out.O = span("O", live.O);
  out.h = [0, 0.99];
  out.C = [0, out.lambda[1] * out.I[1] * 0.99];
  out.U = [1, out.lambda[1] * out.I[1]];
  out.G = [Math.max(L.G[0], out.lambda[0] * out.O[0]), out.lambda[1] * out.O[1]];
  return out;
}

// panelDayRange is the least and the most of lambda, I and O the window's
// buckets measured ({lambda: [lo, hi], I, O}; a quantity no bucket read is
// absent), over the buckets that served traffic; null with none. lambda
// spans the rates the day plan sized the buckets for as well as their
// means (panelPricedRate): a bucket is sized at its p95 modulation, a rate
// its own minutes ran, and the What-if starts there. Over the means alone,
// the evening's live point, sized at 15.7 r/s, read as past the measured
// 1.6..14.3 before any slider moved.
function panelDayRange(traffic) {
  const rows = (traffic || []).filter(r => r && r.lambda > 0);
  if (!rows.length) return null;
  const out = {};
  const ok = x => x != null && isFinite(x) && x > 0;
  for (const k of PANEL_TIE_TYPED) {
    const xs = rows.map(r => r[k]).filter(ok);
    if (k === "lambda") xs.push(...rows.map(r => r.sizedRate).filter(ok));
    if (xs.length) out[k] = [Math.min(...xs), Math.max(...xs)];
  }
  return out;
}

// panelTieEntry reads a value typed for the request quantity key (lambda, I
// or O) beside its slider: {x} where it is a number the planner takes, else
// {err} saying why, never a value clamped in silence. Past the slider's
// track is fine; past PANEL_TIE_LIMITS is not, nor a prompt and output
// longer together than the engines' context window (ctx, tokens, where
// known) at the other's value in v.
function panelTieEntry(key, text, v, ctx) {
  const D = PANEL_TIE_DEFS[key], L = PANEL_TIE_LIMITS[key];
  const s = String(text == null ? "" : text).replace(/[,\s]/g, "");
  if (!s) return {err: D.sym + ": type a number"};
  const x = /^[+]?(\d+\.?\d*|\.\d+)(e[+-]?\d+)?$/i.test(s) ? Number(s) : NaN;
  if (!isFinite(x)) return {err: D.sym + ": \"" + String(text).trim().slice(0, 20) + "\" is not a number"};
  const unit = D.unit === "r/s" ? " r/s" : " tokens";
  if (x < L[0]) return {err: D.sym + " " + panelFixed(x, key === "lambda" ? 2 : 0) + unit + " is under the least the planner takes, " + panelFixed(L[0], key === "lambda" ? 2 : 0) + unit};
  if (x > L[1]) return {err: D.sym + " " + panelFixed(x, 0) + unit + " is over the most the planner takes, " + panelFixed(L[1], 0) + unit};
  if (ctx > 0 && (key === "I" || key === "O")) {
    const other = key === "I" ? "O" : "I", sum = x + (v && v[other] > 0 ? v[other] : 0);
    if (sum > ctx) return {err: "I + O = " + panelFixed(sum, 0) + " tokens is past the engines' context window (" + panelFixed(ctx, 0) +
      " tokens, maxModelLen): they refuse a request that long"};
  }
  return {x};
}

// panelTieMeasured says where the request quantities v sit outside what
// the window measured (day, from panelDayRange): "" inside it, else which
// quantity, the range measured, and that the answer is extrapolated.
function panelTieMeasured(v, day) {
  if (!v || !day) return "";
  const out = [];
  for (const k of PANEL_TIE_TYPED) {
    const r = day[k], x = v[k];
    if (!r || x == null || !isFinite(x)) continue;
    const tol = 1e-6 * Math.max(1, Math.abs(r[1]));
    if (x < r[0] - tol || x > r[1] + tol) {
      const D = PANEL_TIE_DEFS[k];
      out.push(D.sym + " " + D.fmt(x) + " " + D.unit + " is beyond the measured range (" + D.fmt(r[0]) + ".." + D.fmt(r[1]) + "): extrapolated");
    }
  }
  return out.join("; ");
}

// panelTieMix is the plan's mix from the tied quantities: the prompt and
// the hit only where they were moved off the source's own (touched). A hit
// nets the prompt the plan states, so a hit moved sends the prompt beside
// it. The prompt is the whole one (inputs.observed.promptTokens), netted by
// the hit once, here (C, U) as in the plan; on a P/D fleet what the
// prefill pods computed is the promptTokens term, and is never I.
function panelTieMix(mix, tie) {
  if (!tie || !tie.v) return mix;
  if (tie.touched.I || tie.touched.h) mix.promptTokens = Math.max(1, Math.round(tie.v.I));
  if (tie.touched.h) mix.prefixHitRate = Math.round(tie.v.h * 1e4) / 1e4;
  return mix;
}

// panelTiming is what a priced answer says of its own time: the page's
// round trip, and the server's stages where it names them (Server-Timing).
function panelTiming(ms, header) {
  let s = "priced in " + Math.round(ms) + " ms";
  if (!header) return s + " (server stages: " + PANEL_NOT_YET + ")";
  const parts = [];
  for (const m of String(header).split(",")) {
    const name = m.split(";")[0].trim();
    const dur = /dur=([0-9.]+)/.exec(m);
    if (name && dur) parts.push(name + " " + Math.round(+dur[1]) + " ms");
  }
  return s + (parts.length ? " (server: " + parts.join(", ") + ")" : "");
}

// panelWin is the source's own shape, from the inputs.
function panelWin(inputs) {
  const o = (inputs && inputs.observed) || {};
  return {I: o.promptTokens ? o.promptTokens.value : null, O: o.outputTokens ? o.outputTokens.value : null,
    h: o.prefixHitRate ? o.prefixHitRate.value : null};
}

// PANEL_NOT_ON_SOURCE is what a piece no endpoint of the planner reads says:
// the controller's own figures, and anything else the source does not hold.
const PANEL_NOT_ON_SOURCE = "not available on this source";

// panelControllerLatencyNote is what the panel says of the controller's
// own predicted latency (llmsm_slo_predicted_*_seconds) on live's source.
function panelControllerLatencyNote(live) {
  return live && live.controllerLatency ?
    "the controller's own prediction (llmsm_slo_predicted_*, at the running replicas) is the \"controller predicted\" line" :
    "its own predicted latency is " + PANEL_NOT_ON_SOURCE + ", so the planner's is shown alone";
}

// PANEL_CONTROLLER_NOTE is the note of a source with no controller
// latency: the planner's page, which reads none.
const PANEL_CONTROLLER_NOTE = panelControllerLatencyNote(null);

// panelControllerReplicasNote is what the panel says of the controller's
// replicas (llmsm_replicas_suggested and _provided) on live's source.
function panelControllerReplicasNote(live) {
  if (live && live.advisory) {
    return "Needed and Planned: the planner's, sized to your SLO. Your cluster runs no autoscaler of ours, and serve was given no --policy, so the controller " +
      "replayed over this " + panelReplayedOver(live) + " ran at the default policy: its counts are not a plan and are not sized to your SLO. " +
      "Turn on the dashed line \"" + panelCtlReplayLabel(live) + "\" to see them; where its count misses the SLO at the planner's price, the chart marks it.";
  }
  if (live && live.controller && live.replayed) {
    return (live.pending ? panelRepricingNote(live.replay, panelReplayedOver(live), live.firstReplay) : "") +
      "Needed and Planned: the controller replayed over this " + panelReplayedOver(live) + ", " + panelControllerSetLabel(live.replay) +
      panelReplaySLONote(live.replay, live.policy) +
      "; it has no quota, node inventory, scale targets or router source, and uses the default variant cost." +
      " Needed keeps the controller's release hysteresis: a replica goes only once demand falls under the scale-down boundary, so on a flat or falling load Needed can sit above the planner's demand-sized line." +
      panelWarmUpNote(live) + (live.pending ? "" : panelReplayProgress(live.replay)) + panelReplayDetail(live.replay) + " The faint line is the planner's at this SLO.";
  }
  const why = live && live.replay && (live.replay.status === "unavailable" || live.replay.status === "failed") && live.replay.detail ?
    " The controller replay: " + live.replay.detail + "." : "";
  return (live && live.controller ?
    "Needed and Planned: the controller's (llmsm_replicas_suggested, before the share and limits; llmsm_replicas_provided, after); the faint line is the planner's at this SLO, for comparison." +
      " Needed keeps the controller's release hysteresis: a replica goes only once demand falls under the scale-down boundary, so on a flat or falling load Needed can sit above the planner's demand-sized line." :
    "Needed and Planned: the controller's (llmsm_replicas_suggested, _provided) are " + PANEL_NOT_ON_SOURCE + ", so both are the planner's at this SLO.") + why;
}

// panelWarmUpNote is what the replica note says of the replayed
// controller's cold start: the grey buckets where the window holds some of
// it, else where it was, before the window, when the replay had one.
function panelWarmUpNote(live) {
  if (live.traffic.some(r => r.warmUp)) return " Grey-shaded buckets marked warm-up are its cold start, before it has learned anything.";
  const r = live.replay;
  if (!r || !(r.warmUpCycles > 0) || !r.warmUpThrough) return "";
  return " Its warm-up (" + r.warmUpCycles + " cycles, through " +
    new Date(r.warmUpThrough).toISOString().slice(11, 16) + " UTC) is before this window: every bucket here is past it.";
}

// panelSLOWords is an SLO's targets in words, "TTFT p90 ≤ 1.00 s, TPOT
// mean ≤ 50 ms", or "" with none.
function panelSLOWords(slo) {
  const of = (name, o) => o ? name + " " + o.statistic + " ≤ " + panelSec(o.seconds) : "";
  return [of("TTFT", slo && slo.ttft), of("TPOT", slo && slo.tpot)].filter(x => x).join(", ");
}

// panelReplaySLONote is what the replica note says of the SLO the
// controller was replayed at (DayControllerReplay.slo): the page's, put in
// the place of the recording policy's own targets where they differ, as if
// someone set the SLO analyzer to it. policy is the inputs' (inputs.policy):
// an objective from the server is not the policy's own.
function panelReplaySLONote(replay, policy) {
  const slo = replay && replay.slo;
  if (!slo) return "";
  const words = panelSLOWords(slo);
  let out = words ? ", at this SLO (" + words + ")" : ", at the recording policy's own SLO (the page's targets are not ones a controller's policy states)";
  const own = o => o && o.from !== "server" ? o : null;
  const p = policy || {}, pt = own(p.ttft), pd = own(p.tpot);
  const differs = (mine, theirs) => !!mine && !!theirs && (mine.statistic !== theirs.statistic || Math.abs(mine.seconds - theirs.seconds) > 1e-9);
  const moved = [differs(slo.ttft, pt) ? "TTFT " + pt.statistic + " ≤ " + panelSec(pt.seconds) : "",
    differs(slo.tpot, pd) ? "TPOT " + pd.statistic + " ≤ " + panelSec(pd.seconds) : ""].filter(x => x);
  if (moved.length) out += ", in place of the recording policy's " + moved.join(", ");
  if (slo.unstated && slo.unstated.length) {
    out += "; " + slo.unstated.join(" and ") + " " + (slo.unstated.length > 1 ? "are" : "is") +
      " not a target a controller's policy states (TTFT at p50 to p99, TPOT as a mean), so the replay leaves " + (slo.unstated.length > 1 ? "them" : "it") + " out";
  }
  return out;
}

// panelRepricingNote is what the replica note opens with while the
// controller is replayed at a new SLO toward the cursor: how far it has
// got, and that the buckets past it fill in as it reaches them. first is
// the first replay over the window, before any SLO change: it is replaying,
// not re-pricing.
function panelRepricingNote(replay, over, first) {
  const through = replay && replay.through ? " through " + new Date(replay.through).toISOString().slice(11, 16) + " UTC" : "";
  const head = first ? "Replaying the controller over the " + (over || "recording") + " from its first cycle, " :
    "Re-pricing at the new SLO: the controller is replayed again from the " + (over || "recording") + "'s first cycle, ";
  return head + ((replay && replay.cycles) || 0) + " cycles so far" + through + "; Needed and Planned fill in as it reaches each bucket. ";
}

// panelReplayDetail is what the server says of a replay that runs or ran
// to its end (DayControllerReplay.detail): cycles replayed with no
// ScaledObject floor or ceiling. A failed replay's detail is in
// panelReplayProgress.
function panelReplayDetail(replay) {
  if (!replay || !replay.detail || (replay.status !== "replaying" && replay.status !== "done")) return "";
  return " The controller replay: " + replay.detail + ".";
}

// panelReplayProgress says how far the replayed controller has got, where
// it is still replaying or stopped: its figures end there.
function panelReplayProgress(replay) {
  if (!replay) return "";
  const through = replay.through ? " through " + new Date(replay.through).toISOString().slice(11, 16) + " UTC" : "";
  if (replay.status === "replaying") return " Replaying: " + (replay.cycles || 0) + " cycles so far" + through + ".";
  if (replay.status === "failed") return " The replay stopped after " + (replay.cycles || 0) + " cycles" + through + ": " + (replay.detail || "unknown") + ".";
  return "";
}

// panelGridRequest is the plan of one candidate fleet at a rate: base (a
// plan request with no fleet or rate of its own) at the candidate's
// replicas and the rate, at mix: the live point's bucket (panelBucketMix),
// priced as the day plan priced it, else the latest complete bucket's mix
// ("latest"). Where base states a mix, it stands over "latest"; a bucket
// stands alone, as at the lines at Running, Planned and Needed
// (panelAtCountRequest): it states no length beside it, and the server
// refuses one.
function panelGridRequest(base, cand, rate, hasPrefill, mix) {
  const traffic = Object.assign({mix: mix || "latest"}, base.traffic || {}, {classes: {critical: {rate}}});
  if (mix && mix.bucket) traffic.mix = mix;
  return Object.assign({}, base, {fleet: hasPrefill ? {prefill: cand.fleet.prefill, decode: cand.fleet.decode} : {decode: cand.fleet.decode},
    traffic});
}

// panelLatestRequest is the day plan request req scoped to the window's
// latest complete bucket (DayPlanRequest.latest), the bucket
// panelLastComplete reads: no controller replay, which only the whole
// window's plan carries.
function panelLatestRequest(req) {
  const out = Object.assign({}, req, {latest: true});
  delete out.controllerReplay;
  return out;
}

// panelReadLive reads the Live window from the API: the day plan, then the
// check of the planner, then each candidate fleet's plan at the latest
// bucket's rate. o holds ask (the page's api), the requests dayReq, btReq
// and planBase (panelGridRequest's base), hasPrefill, win (panelWin), ctx
// (panelCtx), clip (cuts the window, or null), current (false once the
// inputs moved on: the reading stops there), and day(d), bt(b, err) and
// grid(g), which draw each answer as it lands. A check that fails is no
// stop: bt gets its error, and the grid is still priced. Each grid row keeps
// its plan. Where o.latest(d) is given, the latest complete bucket alone
// (panelLatestRequest) is asked first and drawn by it, so the figures of
// now land within seconds; a failure of it is no stop, the whole window's
// plan is asked all the same. It returns false where it stopped.
async function panelReadLive(o) {
  if (o.latest) {
    let first = null;
    try {
      first = await o.ask("POST", "v1/dayplan", panelLatestRequest(o.dayReq));
    } catch (e) {
      if (e && e.name === "AbortError") throw e;
    }
    if (!o.current()) return false;
    if (first) o.latest(first);
  }
  const day = await o.ask("POST", "v1/dayplan", o.dayReq);
  if (!o.current()) return false;
  o.day(day);
  let bt = null, err = null;
  if (o.keepBt) {
    // The check of the planner does not depend on the SLO: an SLO change
    // keeps the one held and asks only what the SLO prices.
    bt = o.keepBt.bt;
    err = o.keepBt.err;
  } else {
    try {
      bt = await o.ask("POST", "v1/backtest", o.btReq);
    } catch (e) {
      err = e;
    }
    if (!o.current()) return false;
    o.bt(bt, err);
  }
  // The grid is priced at the newest day plan the page holds (o.dayNow): the
  // controller replay may have reached the latest bucket while the check
  // ran, and the first plan's suggested fleet was then the provided one.
  let live = panelLive((o.dayNow && o.dayNow()) || day, bt, o.win);
  if (o.clip) live = o.clip(live);
  return panelReadGrid(o, live);
}

// panelHold waits while o.hold() gives a promise (the What-if plan on the
// wire), so a background plan of the Live tab is never posted ahead of a
// slider the viewer moved; a hold that fails or gives none waits on nothing.
async function panelHold(o) {
  for (let i = 0; i < 100 && o && typeof o.hold === "function"; i++) {
    const h = o.hold();
    if (!h) return;
    try { await h; } catch (e) { return; }
  }
}

// panelLastComplete is the live point, the one bucket every "now" figure
// of the panel is read from (the Live cards, the candidate fleets, the
// What-if start and its live point): the latest bucket that served traffic,
// was sized and is complete, its cycles at least 0.8 of the window's usual
// bucket (the median), so a newest bucket only partly read is never the
// point; the latest with traffic where no bucket says how many cycles it
// holds. Null where none served traffic.
function panelLastComplete(live) {
  const rows = ((live && live.traffic) || []).filter(r => r.lambda > 0 && r.provided);
  const n = rows.map(r => r.samples).filter(x => x > 0).sort((a, b) => a - b);
  if (!n.length) return rows.length ? rows[rows.length - 1] : null;
  const med = n[Math.floor(n.length / 2)];
  for (let i = rows.length - 1; i >= 0; i--) if (rows[i].samples >= 0.8 * med) return rows[i];
  return rows.length ? rows[rows.length - 1] : null;
}

// panelGridLast is the bucket the candidate fleets are priced at: the live
// point (panelLastComplete), or null.
function panelGridLast(live) {
  return panelLastComplete(live);
}

// panelGridKey names the candidate fleets live prices and the rate they
// are priced at: a newer day plan whose key differs (the replayed
// controller reached the latest bucket, or a new bucket landed) asks for
// the grid again, since its suggested row was the provided fleet's until
// then.
function panelGridKey(live, hasPrefill) {
  const last = live ? panelGridLast(live) : null;
  if (!last) return "none";
  return panelGridFleets(last.provided, last.suggested, hasPrefill, live.controller ? last.planner : null, undefined, last.settled)
    .map(c => c.key + "=" + c.labels.join("+")).join(";") + "@" + panelPricedRate(last).rate + "@" + (last.start || "");
}

// panelReadGrid prices each candidate fleet of live at its latest
// bucket's priced rate (panelPricedRate: the rate the day plan sized it
// for) and at that bucket (panelBucketMix), as the day plan priced it (o
// as panelReadLive's), drawing each row as it lands; the grid it hands
// o.grid says its key (panelGridKey), the rate and which rate it is
// (rateFrom, mean), and, once every row is priced, done. It returns false
// where it stopped.
async function panelReadGrid(o, live) {
  const key = panelGridKey(live, o.hasPrefill);
  const last = panelGridLast(live);
  if (!last) {
    o.grid({rate: null, rows: [], key, done: true});
    return true;
  }
  const priced = panelPricedRate(last), mix = panelBucketMix(last, live.step);
  const rate = Math.round(priced.rate * 1e4) / 1e4;
  const rows = [];
  const cands = panelGridFleets(last.provided, last.suggested, o.hasPrefill, live.controller ? last.planner : null, undefined, last.settled);
  const shape = {cut: cands.cut, total: cands.total, budget: cands.budget};
  // One plan at a time, the labelled fleets first: the server prices them
  // one after another anyway (three at once took 1.9 s a pair against 2.2 s
  // one by one, and held the first row back five seconds).
  for (let i = 0; i < cands.length; i++) {
    const cand = cands[i];
    if (o.hold) await panelHold(o);
    if (!o.current()) return false;
    try {
      const p = await o.ask("POST", "v1/plan", panelGridRequest(o.planBase, cand, rate, o.hasPrefill, mix));
      if (!o.current()) return false;
      rows.push(Object.assign(panelGridRow(cand, p, rate, o.ctx), {plan: p}));
    } catch (e) {
      if (!o.current()) return false;
      rows.push({cand, error: e.message});
    }
    o.grid(Object.assign({rate, rateFrom: priced.from, mean: last.lambda, rows, at: last, key, done: i === cands.length - 1}, shape));
  }
  return true;
}
