// Runs the capacity panel's functions (internal/whatifapi/page/panelcore.js) on
// the day plan and the backtest the CLI's goldens hold, and on figures made
// to stand for each case a figure can be in: every traffic quantity is drawn
// and C + U is lambda*I at every bucket, the latency charts draw measured
// against predicted on the window the traffic charts share, every figure
// names its model and source and never reads a bare "no result", the tied
// traffic boxes solve the sticky note's example and stop at a limit, and
// everything taken from an answer is escaped. Called by
// hack/check-planner-scenarios.sh.
//
// Usage: node hack/check-planner-panel.mjs [scenario.js dayplan.js panelcore.js day.json backtest.json panelview.js]
import fs from "node:fs";
import vm from "node:vm";

const [scen, day, pan, dayGolden, btGolden] = [
  process.argv[2] || "internal/whatifapi/page/scenario.js",
  process.argv[3] || "internal/whatifapi/page/dayplan.js",
  process.argv[4] || "internal/whatifapi/page/panelcore.js",
  process.argv[5] || "cmd/capacity-planner/testdata/day-plan-ols-sweep-json.golden",
  process.argv[6] || "cmd/capacity-planner/testdata/backtest-q32-split-json.golden",
];
const view = process.argv[7] || "internal/whatifapi/page/panelview.js";
const ctx = vm.createContext({URLSearchParams});
for (const f of [scen, day, pan, view]) vm.runInContext(fs.readFileSync(f, "utf8"), ctx, {filename: f});
const {panelLive, panelTrafficCharts, panelLatencyChart, panelLatencyNow, panelProvenance, panelFigureText, panelFigureHTML, panelTieMove,
  panelTied, panelTieMix, panelGridFleets, panelGridRow, panelReplicaChart, panelWhy, panelTiming, panelCtx, panelFoot,
  panelSuggestedLabel, panelControllerReplicasNote, panelLineLabel, panelLinesOffered, panelLatLines, panelLineState, panelChoosePreset,
  panelToggleLine, panelRepLines, panelRepMarks, panelRepShade, panelShadeText, panelAtCountJobs, panelAtCountRead, panelTooltip, panelSaveChoice,
  panelLoadChoice, panelSec, panelControllerSource, panelControllerSetLabel, panelLoadControllerSet, panelSaveControllerSet, panelWantsReplay,
  panelDayOwnController, panelReplayOffered, panelWarmUps, pvDayRequest, pvCtlSet, pvCtlChooser, pvRepChart, pvPlannerVsController, panelSLOFrom,
  pvSLO, pvModels, pvWiStart, pvWiMix, pvKpis} = ctx;
// panelLimit is read apart, so a page without it fails its checks, not the run.
const panelLimit = typeof ctx.panelLimit === "function" ? ctx.panelLimit : () => ({});
// panelSourceKey too: a page without it fails the live-window checks.
const panelSourceKey = typeof ctx.panelSourceKey === "function" ? ctx.panelSourceKey : () => "";
const [PANEL_REPLAYED, PANEL_WARMUP_NOTE, PANEL_CONTROLLER_SET_KEY] = ["PANEL_REPLAYED", "PANEL_WARMUP_NOTE", "PANEL_CONTROLLER_SET_KEY"].map(k => vm.runInContext(k, ctx));
const pvState = vm.runInContext("pv", ctx);
const PANEL_PRESETS = vm.runInContext("PANEL_PRESETS", ctx);
const dayPlan = JSON.parse(fs.readFileSync(dayGolden, "utf8"));
const bt = JSON.parse(fs.readFileSync(btGolden, "utf8"));

let passed = 0;
const failures = [];
function check(name, ok, detail) {
  if (ok) passed++;
  else failures.push(name + (detail === undefined ? "" : ": " + detail));
}
const near = (a, b, tol) => Math.abs(a - b) <= tol * Math.max(1, Math.abs(b));
// expectedBand is the band a predicted figure's fields say the panel shows,
// by the server's field contract (Figure.estimate, api.md): a bound none,
// a point's estimate band.spread from band.calibration, else the span over
// V_P and f where the figure carries sensitivity. Null where none applies.
function expectedBand(f) {
  if (!f) return null;
  const e = f.estimate;
  if (e && e.bound && e.value != null) return {band: null, bound: e.bound};
  if (f.value != null && e && e.band && e.band.spread != null) return {band: e.band.spread, from: e.band.calibration || "calibrated"};
  if (f.value != null && f.sensitivity) return {from: /V_P/};
  return null;
}
// bandMatches says the provenance p shows the band want names.
function bandMatches(p, want) {
  if (want.bound) return p.band == null && p.bound === want.bound;
  if (want.from instanceof RegExp) return p.band > 0 && want.from.test(p.bandFrom);
  return p.band === want.band && p.bandFrom === want.from;
}
const series = m => [...m.matchAll(/data-series="([^"]+)"/g)].map(x => x[1]);
const domain = m => (/data-t0="([^"]+)" data-t1="([^"]+)"/.exec(m) || []).slice(1).join("/");

try {
  // The goldens hold something to draw: a check that drew nothing would pass.
  check("the day plan golden has buckets", dayPlan.buckets && dayPlan.buckets.length > 5, dayPlan.buckets && dayPlan.buckets.length);
  check("the backtest golden has steps", bt.steps && bt.steps.length > 5, bt.steps && bt.steps.length);

  // The golden's engines cache no prefix (h = 0, so C = 0 and C + U = lambda*I
  // reads true of any U): a copy at a hit of 0.35 tests the identities.
  const hit = JSON.parse(JSON.stringify(dayPlan));
  for (const b of hit.buckets) if (b.shape && b.shape.prefixHitRate != null) b.shape.prefixHitRate = 0.35;
  const live = panelLive(hit, bt, {I: 900, O: 300, h: 0.2});
  check("a traffic row a bucket", live.traffic.length === dayPlan.buckets.length, `${live.traffic.length} vs ${dayPlan.buckets.length}`);
  check("a latency row a step", live.latency.length === bt.steps.length);
  const full = live.traffic.filter(r => r.lambda > 0 && r.C != null);
  check("buckets with every quantity", full.length > 3, full.length);
  check("C is lambda*I*h, above 0", full.every(r => r.C > 0 && near(r.C, r.lambda * r.I * r.h, 1e-9)));
  check("C + U is lambda*I at every bucket", full.every(r => near(r.C + r.U, r.lambda * r.I, 1e-9)));
  check("G is lambda*O at every bucket", full.every(r => near(r.G, r.lambda * r.O, 1e-9)));
  check("a bucket's own shape is read", full.some(r => r.shape === "bucket"));

  for (const mode of ["requests", "tokens"]) {
    const charts = panelTrafficCharts(live, mode);
    check(mode + ": four charts", charts.length === 4, charts.length);
    check(mode + ": each draws its series", charts.every(c => series(c.markup).includes(c.key)), charts.map(c => series(c.markup).join("+")).join(" "));
    check(mode + ": one crosshair each", charts.every(c => (c.markup.match(/class="pcross"/g) || []).length === 1));
  }
  const trafficDomain = domain(panelTrafficCharts(live, "requests")[0].markup);
  for (const kind of ["ttft", "tpot"]) {
    for (const stat of ["mean", "p50", "p90", "p95"]) {
      const m = panelLatencyChart(live, kind, stat, 1);
      const s = series(m);
      check(`${kind} ${stat}: measured and predicted drawn`, s.includes(`${kind}-${stat}-measured`) && s.includes(`${kind}-${stat}-predicted`), s.join(","));
      check(`${kind} ${stat}: on the traffic charts' window`, domain(m) === trafficDomain, domain(m) + " vs " + trafficDomain);
    }
  }
  check("the target is drawn", /class="ptarget" data-target="0.5"/.test(panelLatencyChart(live, "ttft", "p90", 0.5)));
  for (const role of ["prefill", "decode"]) {
    const s = series(panelReplicaChart(live, role));
    check(role + ": provided and suggested drawn", s.includes(role + "-provided") && s.includes(role + "-suggested"), s.join(","));
    check(role + ": why suggested differs says so", /provided/.test(panelWhy(live, role)), panelWhy(live, role));
  }
  const now = panelLatencyNow(live, "ttft", "p90", panelCtx(bt, null));
  check("the latest judged step's TTFT p90", now && now.prov.value != null, JSON.stringify(now));
  // Its band follows the field contract (api.md, latency estimates), not a
  // byte of the golden: a golden written with estimates on carries the
  // server's band, one written with them off the span over V_P and f.
  let nowFig = null;
  for (let i = live.latency.length - 1; i >= 0 && !nowFig; i--) {
    const p = live.latency[i].ttft.p90;
    if (p && !live.latency[i].excluded) nowFig = p.predicted;
  }
  // Audit row 13: the share over the target counts the steps the check
  // judged. An excluded step over the target is no step of the check.
  {
    const rows = live.latency.map(r => JSON.parse(JSON.stringify(r)));
    for (const r of rows) r.excluded = "";
    const withP = rows.filter(r => r.ttft.p90);
    if (withP.length >= 2) {
      for (const r of withP) r.ttft.p90.measured = 0.1;
      withP[0].excluded = "warm-up";
      withP[0].ttft.p90.measured = 99;
      const judged = withP.length - 1;
      const c = (typeof ctx.pvLatChart === "function" ? ctx.pvLatChart : () => ({}))(Object.assign({}, live, {latency: rows}), "ttft",
        {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05}, panelCtx(bt, null), null, {}) || {};
      check("row 13: an excluded step is not counted over the target", new RegExp("over it 0 % of the " + judged + " steps checked").test(c.verdict || ""),
        JSON.stringify({verdict: c.verdict, judged}));
    } else {
      check("row 13: the golden holds two judged TTFT p90 steps", false, withP.length);
    }
  }
  const want = expectedBand(nowFig);
  check("the latest step's band is what its fields say", now && want && bandMatches(now.prov, want), JSON.stringify({want, got: now && now.prov}));
  // Each case of the contract, whatever the golden holds: the same figure
  // with no estimate, with a point's, and near the knee.
  const bare0 = JSON.parse(JSON.stringify(nowFig || {}));
  delete bare0.estimate;
  const vpf = panelProvenance(bare0, "ttft", {});
  check("with no estimate, its band is the span over V_P and f", bare0.sensitivity && vpf.band > 0 && /V_P/.test(vpf.bandFrom), JSON.stringify(vpf));
  const pt = panelProvenance({...bare0, estimate: {value: bare0.value, source: "model", band: {lo: 0.5, hi: 2, factor: 1.4, spread: 0.4, coverage: 0.8, calibration: "untested"}}}, "ttft", {});
  check("with a point's estimate, its band is the server's", pt.band === 0.4 && pt.bandFrom === "untested" && panelFigureText(pt).band === "±40 %", JSON.stringify(pt));
  const knee = {...bare0, value: 1.82, floor: 0.93, estimate: {value: 0.93, unit: "s", source: "model-near-knee", bound: "atLeast",
    reason: "near an uncertain knee (at 0.85 or more of the knee the model's queue term is not reliable); no band calibrated for it: at least its no-queue floor"}};
  const kp = panelProvenance(knee, "ttft", {});
  const kt = panelFigureText(kp);
  const kh = panelFigureHTML(kp);
  check("a near-knee TTFT is at least its floor", kt.value === "≥ 930 ms" && kt.band === "(near an uncertain knee)", JSON.stringify(kt));
  check("reads ≥ x (near an uncertain knee)", (kt.value + " " + kt.band) === "≥ 930 ms (near an uncertain knee)", kt.value + " " + kt.band);
  check("never a point or a ±", !/±/.test(kh) && !/1\.82/.test(kh) && kp.band == null && /data-bound="atLeast"/.test(kh), kh);
  check("and is no fallback: the model priced it", !kp.fallback && /near-knee estimate/.test(kt.source) && /data-source="model-near-knee"/.test(kh), JSON.stringify(kt));
  const past = panelFigureText(panelProvenance({refused: {reason: "Saturated"},
    estimate: {value: 3.1, source: "bound", bound: "atLeast", reason: "past the load measured", band: {lo: 2.2, factor: 1.4, coverage: 0.8, calibration: "pooled"}}}, "ttft", {}));
  check("a trend's bound from below reaches down only", past.value === "≥ 3.10 s" && past.band === "(may read down to 2.20 s)", JSON.stringify(past));
  const under = panelFigureText(panelProvenance({refused: {reason: "Saturated"},
    estimate: {value: 0.4, source: "bound", bound: "atMost", band: {lo: 0, hi: 0.6, factor: 1.5, coverage: 0.8, calibration: "pooled"}}}, "ttft", {}));
  check("a bound from above reads ≤ and up only", under.value === "≤ 400 ms" && under.band === "(may read up to 600 ms)", JSON.stringify(under));
  // A p50 priced at the p90's R_q (P90BoundedTPOTPercentile) is a bound:
  // shown "≤ 11.55 ms", not a median above the mean.
  const p50 = panelFigureText(panelProvenance({value: 0.01155, unit: "s", band: {lo: 0.00993, hi: 0.01343}, flags: ["P90BoundedTPOTPercentile"]}, "tpot", {}, "p50"));
  check("a TPOT percentile bounded by the p90's R_q reads ≤", p50.value === "≤ " + panelSec(0.01155) && p50.band === "(may read up to " + panelSec(0.01343) + ")", JSON.stringify(p50));

  // Every figure names its model and source, and never reads a bare "no result".
  const classic = panelProvenance({value: 0.02, unit: "s", band: {lo: 0.018, hi: 0.023}}, "tpot", {});
  check("a classic figure is classic", classic.model === "classic" && classic.source === "classic");
  check("its band is the bootstrap's", near(classic.band, 0.15, 1e-9) && /bootstrap/.test(classic.bandFrom), classic.band);
  check("why this model waits on the per-class table", /not yet available/.test(classic.why), classic.why);
  const v2 = panelProvenance({value: 0.8, flags: ["RankMixtureTTFT"]}, "ttft",
    {ttftModel: {model: "rank-mixture-nl-line"}, models: {ttft: {model: "rank-mixture-nl-line", reason: "validated for class R=pd"}}});
  check("a v2nl-line figure says so", v2.model === "v2nl-line", v2.model);
  check("and why it was chosen", v2.why === "validated for class R=pd", v2.why);
  check("a figure with no band says the band is not yet available", panelFigureText(v2).band === "band not yet available", panelFigureText(v2).band);
  const est = panelProvenance({value: 0.8, flags: ["RankMixtureTTFT"], estimate: {value: 0.8, source: "model", band: {lo: 0.6, hi: 1.0, spread: 0.25, coverage: 0.9, calibration: "class"}}}, "ttft", {});
  check("an estimate's band is the calibrated one", est.band === 0.25 && est.bandFrom === "class", JSON.stringify(est));
  check("printed as +-25 %", panelFigureText(est).band === "±25 %", panelFigureText(est).band);
  const fb = panelProvenance({refused: {reason: "Saturated", detail: "past the knee"},
    estimate: {value: 2.4, source: "trend", reason: "the model refused: Saturated; a line of the measured steps", band: {lo: 1.2, spread: 0.6, coverage: 0.9, calibration: "own-fit"}}}, "ttft", {});
  const fbt = panelFigureText(fb);
  check("a refused figure shows the fallback value", fb.fallback && fb.value === 2.4 && fb.source === "trend", JSON.stringify(fb));
  check("with its reason and its wider band", /the fleet is saturated/.test(fbt.note) && fbt.band === "±60 %" && /fallback/.test(fbt.source), JSON.stringify(fbt));
  const bare = panelFigureText(panelProvenance({refused: {reason: "NoPrefillCapacity", detail: "V_P unknown"}}, "ttft", {}));
  check("a refusal with no fallback still says why", /no prefill capacity measured/.test(bare.note) && /not yet available/.test(bare.note), JSON.stringify(bare));
  check("never a bare no result", bare.note.length > 20);
  const abst = panelProvenance({value: 0.4}, "ttft", {ttftModel: {model: "rank-mixture-nl-line", abstained: "the window is short"}});
  check("a classic figure where v2 abstained says why", /abstained: the window is short/.test(abst.why), abst.why);
  const html = panelFigureHTML(panelProvenance({refused: {reason: "<script>x</script>", detail: ""}}, "ttft", {}));
  check("a reason is escaped", !html.includes("<script>") && html.includes("&lt;script&gt;"), html);

  // A provisional pick reads as a short chip, its reason on hover or in one
  // footnote per table, never repeated on every row.
  const provReason = "v2 for class cell R=pd,L=long (provisional: DEV evidence, not a scored verdict)";
  const provCtx = {models: {ttft: {model: "rank-mixture", provisional: true, reason: provReason},
    tpot: {model: "renewal-lognormal", provisional: true, reason: "TPOT v2 for class cell R=pd,L=long (provisional: DEV evidence)"}}};
  const pv = panelProvenance({value: 3.89, flags: ["RankMixtureTTFT"], estimate: {value: 3.89, source: "model", band: {spread: 0.49, calibration: "untested"}}},
    "ttft", provCtx, "p90");
  const pvt = panelFigureText(pv);
  check("a provisional v2 figure's chip is v2 · provisional", pvt.chip === "v2 · provisional", pvt.chip);
  check("its reason is the hover, not an inline note", pvt.why === provReason && pvt.note === "", JSON.stringify(pvt));
  const pvh = panelFigureHTML(pv);
  check("the chip carries the reason as its title", pvh.includes(`title="${provReason} · model v2`) && !pvh.includes("pwhy"), pvh);
  const foot = panelFoot();
  const rows = [1, 2, 3].map(() => panelFigureHTML(pv, foot)).join("");
  check("three rows, one footnote", foot.notes.length === 1 && foot.notes[0] === provReason, JSON.stringify(foot.notes));
  check("each row marks it", (rows.match(/<sup class="pfn">1<\/sup>/g) || []).length === 3, rows);
  check("the reason reads once in the table", foot.html().split(provReason).length === 2 && rows.indexOf(">" + provReason) < 0, foot.html());
  const fbRow = panelFigureHTML(fb, foot);
  check("a fallback's reason is a footnote of its own", foot.notes.length >= 2 && /the fleet is saturated/.test(foot.notes[1]) && /<sup class="pfn">2/.test(fbRow),
    JSON.stringify(foot.notes));
  const plain = panelFigureText(panelProvenance({value: 0.02, flags: ["TPOTDistribution"], estimate: {value: 0.02, source: "model", band: {spread: 0.3}}}, "tpot",
    {models: {tpot: {model: "renewal-lognormal", reason: "TPOT v2, validated for class R=pd"}}}, "p90"));
  check("a pick not provisional has no provisional chip", plain.chip === "TPOT v2", plain.chip);

  // A TPOT at a floor that does not move with the decode count says so
  // (AtTPOTFloor): flat across decode counts, it read as a pricing fault.
  const atFloor = panelFigureText(panelProvenance({value: 0.01471, unit: "s", flags: ["BelowFittedBand", "AtTPOTFloor"]}, "tpot", {}, "mean"));
  check("a TPOT at its floor says more decode pods do not lower it", atFloor.note === "at its floor: more decode pods do not lower TPOT at this load", atFloor.note);
  const offFloor = panelFigureText(panelProvenance({value: 0.0105, unit: "s", flags: ["BelowFittedBand"]}, "tpot", {}, "mean"));
  check("a TPOT off its floor says nothing of it", offFloor.note === "", offFloor.note);
  const ttftFloor = panelFigureText(panelProvenance({value: 2.5, unit: "s", flags: ["AtTPOTFloor"]}, "ttft", {}, "p90"));
  check("the floor words are TPOT's alone", ttftFloor.note === "", ttftFloor.note);

  // The TPOT mean where the class chose TPOT v2: the classic model priced
  // it, and the label and its reason say so.
  const mean = panelProvenance({value: 0.013, flags: ["AdaptedBandFloor"], estimate: {value: 0.013, source: "model", band: {spread: 0.61}}}, "tpot", provCtx, "mean");
  const mt = panelFigureText(mean);
  check("the mean's label is the classic mean beside TPOT v2", mt.chip === "classic mean (TPOT v2 prices percentiles)", mt.chip);
  check("and its reason is what priced, not the TPOT v2 pick", !/class cell/.test(mt.why) && /mean is the classic model/.test(mt.why), mt.why);
  check("not provisional: TPOT v2 did not price it", !mean.provisional);
  const p90 = panelFigureText(panelProvenance({value: 0.018, flags: ["TPOTDistribution"], estimate: {value: 0.018, source: "model", band: {spread: 0.35}}}, "tpot", provCtx, "p90"));
  check("a TPOT percentile is TPOT v2, provisional", p90.chip === "TPOT v2 · provisional", p90.chip);
  const meanNoPick = panelFigureText(panelProvenance({value: 0.013}, "tpot", {models: {tpot: {model: "", reason: "classic: no TPOT model validated for this class"}}}, "mean"));
  check("a classic pick's mean is plain classic", meanNoPick.chip === "classic" && /no TPOT model validated/.test(meanNoPick.why), JSON.stringify(meanNoPick));
  const gr = panelGridRow({fleet: {prefill: 5, decode: 11}, labels: []}, {ttft: {statistic: "p90", line: {atRate: {figure: pv && {value: 3.89, flags: ["RankMixtureTTFT"]}}}},
    tpot: {statistic: "mean", atRate: {figure: {value: 0.013}}}, limits: {fleet: {value: 24.4}}}, 13.3, provCtx);
  check("the candidate fleets read the plan's statistic", gr.tpot.meanOfClassic && gr.ttft.provisional, JSON.stringify({tpot: gr.tpot.model, ttft: gr.ttft.model}));

  // The tied boxes: the sticky note's example, then each rule and limit.
  const v = {lambda: 41.8, I: 5000, h: 0.84, O: 250};
  const t0 = panelTied(v);
  const u = panelTieMove(v, "U", 50240, {O: true}).v;
  check("U 33,440 -> 50,240 moves I to 5,401.9", near(u.I, 5401.9, 1e-4), u.I);
  check("and h to 0.7775", near(u.h, 0.7775, 1e-3), u.h);
  check("lambda, O and C held", u.lambda === 41.8 && u.O === 250 && near(panelTied(u).C, t0.C, 1e-9));
  const g = panelTieMove(v, "G", 2 * t0.G, {O: true}).v;
  check("G with O locked moves lambda", near(g.lambda, 83.6, 1e-9) && g.O === 250);
  check("and C and U scale with it", near(panelTied(g).C, 2 * t0.C, 1e-9));
  const g2 = panelTieMove(v, "G", 2 * t0.G, {lambda: true, O: false}).v;
  check("G with lambda locked moves O", near(g2.O, 500, 1e-9) && g2.lambda === 41.8);
  const g3 = panelTieMove(v, "G", 2 * t0.G, {lambda: true, O: true});
  check("G with both locked does not move, and says to unlock one", g3.v === null && /unlock/.test(g3.why), JSON.stringify(g3));
  const h = panelTieMove(v, "h", 1.5, {O: true});
  check("h stops at its limit", h.stopped && near(h.v.h, 0.99, 1e-6), JSON.stringify(h));
  const c = panelTieMove(v, "C", 1e9, {O: true});
  check("C stops where h reaches its limit", c.stopped && c.v.h <= 0.99 + 1e-9 && near(c.v.h, 0.99, 1e-3), JSON.stringify(c.v));
  const mix = panelTieMix({}, {v: u, touched: {h: true, I: true}});
  check("a moved prompt and hit go in the mix", mix.promptTokens === 5402 && near(mix.prefixHitRate, 0.7775, 1e-3), JSON.stringify(mix));
  const hOnly = panelTieMix({}, {v: u, touched: {h: true}});
  check("a moved hit sends the prompt it nets", hOnly.promptTokens === 5402 && hOnly.prefixHitRate != null, JSON.stringify(hOnly));
  check("an untouched one does not",JSON.stringify(panelTieMix({}, {v: u, touched: {}})) === "{}");

  // The What-if tab on a P/D fleet: I is the whole prompt the inputs observe,
  // netted by the hit once (C = lambda*I*h, U = lambda*I*(1-h)), as the Live
  // tab's I is; the prefill pods' computed prompt (the promptTokens term,
  // already net of their cache) is never I. A moved hit sends the whole
  // prompt, which the plan nets once.
  const pdInputs = {fleet: {prefill: {replicas: 5}, decode: {replicas: 11}},
    observed: {promptTokens: {value: 81730}, prefixHitRate: {value: 0.949}, outputTokens: {value: 400}},
    terms: [{name: "promptTokens", value: 2703}]};
  const pdLive = {traffic: [{lambda: 2, I: 81730, h: 0.949, O: 400, provided: {prefill: 5, decode: 11}}]};
  const wi0 = pvWiStart(pdLive, pdInputs), pdT = panelTied(wi0.v), at = pdLive.traffic[0];
  check("the What-if I on a P/D fleet is the whole prompt, not the computed one", wi0.v.I === 81730 && wi0.v.h === 0.949, JSON.stringify(wi0.v));
  check("its C and U are the Live tab's at the live point: the hit netted once",
    near(pdT.C, at.lambda * at.I * at.h, 1e-9) && near(pdT.U, at.lambda * at.I * (1 - at.h), 1e-9) && pdT.U > at.lambda * 2703, JSON.stringify(pdT));
  const pdMix = pvWiMix(Object.assign({}, wi0, {v: Object.assign({}, wi0.v, {h: 0.8}), touched: {h: true}}), pdInputs);
  check("a moved hit on a P/D fleet sends the whole prompt", pdMix.promptTokens === 81730 && pdMix.prefixHitRate === 0.8, JSON.stringify(pdMix));

  // The grid: each candidate once, the provided and suggested named.
  const same = panelGridFleets({prefill: 2, decode: 4}, {prefill: 2, decode: 4}, true);
  check("provided = suggested is one row with both names", same[0].labels.join(",") === "provided,suggested" && same.length === 9, JSON.stringify(same));
  const withPlanner = panelGridFleets({prefill: 5, decode: 11}, {prefill: 5, decode: 5}, true, {prefill: 5, decode: 6});
  check("the planner's fleet at the SLO is a row of its own beside the controller's", withPlanner.some(x => x.key === "5/6" && x.labels.includes("planner at this SLO")) &&
    withPlanner.some(x => x.key === "5/5" && x.labels.includes("suggested")), JSON.stringify(withPlanner));
  const agree = panelGridFleets({prefill: 5, decode: 11}, {prefill: 5, decode: 5}, true, {prefill: 5, decode: 5});
  check("where they agree it is one row with both names", agree.filter(x => x.key === "5/5").length === 1 && agree.find(x => x.key === "5/5").labels.join(",") === "suggested,planner at this SLO", JSON.stringify(agree));
  const one = panelGridFleets({prefill: 1, decode: 1}, {prefill: 1, decode: 1}, true);
  check("no fleet under one replica", one.every(x => x.fleet.prefill >= 1 && x.fleet.decode >= 1), JSON.stringify(one));
  // The matrix: every pair from one under the least of the named fleets to
  // one over the most, per role, so a rebalance is priced and a short
  // controller's decode count reaches the planner's.
  check("grid: a diagonal pair is priced (a prefill fewer, a decode more)", ["1/5", "3/3", "1/3", "3/5"].every(k => same.some(x => x.key === k)), JSON.stringify(same.map(x => x.key)));
  const shortCtl = panelGridFleets({prefill: 5, decode: 5}, {prefill: 5, decode: 5}, true, {prefill: 5, decode: 11});
  check("grid: decode reaches the planner's count, every count between", [4, 5, 6, 7, 8, 9, 10, 11, 12].every(d => shortCtl.some(x => x.key === "5/" + d)) && !(shortCtl.cut > 0),
    JSON.stringify(shortCtl.map(x => x.key)));
  const wide = panelGridFleets({prefill: 2, decode: 2}, {prefill: 2, decode: 2}, true, {prefill: 10, decode: 30});
  const cutWords = typeof ctx.panelGridCutWords === "function" ? ctx.panelGridCutWords(wide) : "";
  check("grid: a matrix past the budget is cut, the named fleets kept", wide.length === vm.runInContext("typeof PANEL_GRID_BUDGET === 'number' ? PANEL_GRID_BUDGET : -1", ctx) &&
    wide.cut === 11 * 31 - wide.length && ["2/2", "10/30"].every(k => wide.some(x => x.key === k)), `${wide.length} cut ${wide.cut}`);
  check("grid: and the page says how many pairs it left out", new RegExp(`priced ${wide.length} of the ${11 * 31} pairs`).test(cutWords) && /farthest from the suggested fleet/.test(cutWords), cutWords);
  const gpw = typeof ctx.panelGridProgressWords === "function" ? ctx.panelGridProgressWords : () => "";
  check("grid: while it prices, the grid says how far it has come", gpw({rows: [1, 2, 3, 4], total: 50, cut: 14, done: false}) === "pricing pairs 4 of 36: the matrix fills in as each plan lands" &&
    gpw({rows: [1], total: 50, cut: 14, done: true}) === "", gpw({rows: [1, 2, 3, 4], total: 50, cut: 14, done: false}));
  check("grid: a matrix within the budget says nothing", typeof ctx.panelGridCutWords === "function" && ctx.panelGridCutWords(shortCtl) === "");
  const mrow = (p, d, meets, labels) => ({cand: {key: p + "/" + d, fleet: {prefill: p, decode: d}, labels: labels || []}, meets, max: meets ? 12 : 4, maxText: meets ? "12" : "4.0",
    verdict: meets ? "meets" : "misses", limit: {value: meets ? 12 : 4, text: meets ? "12" : "4.0"}});
  const mgrid = {rate: 10, rows: [mrow(2, 4, true, ["suggested"]), mrow(1, 6, true), mrow(1, 4, false), mrow(2, 6, true)]};
  const gpm = typeof ctx.pvGridMatrix === "function" ? ctx.pvGridMatrix : null;
  const mGPU = gpm ? gpm(mgrid, {fleet: {prefill: {gpusPerReplica: 4}, decode: {gpusPerReplica: 1}}}) : "";
  check("grid: the matrix marks the cheapest pair that meets, by GPUs", /data-fleet="1\/6"[^>]*>★/.test(mGPU) && !/data-fleet="2\/4"[^>]*>★/.test(mGPU) && /\(1\/6, 10 GPUs\)/.test(mGPU), mGPU.slice(0, 400));
  const mRep = gpm ? gpm(mgrid, {}) : "";
  check("grid: by replicas where the GPUs per replica are not known", /data-fleet="2\/4"[^>]*>★/.test(mRep) && /\(2\/4, 6 replicas\)/.test(mRep), mRep.slice(0, 400));
  check("grid: each cell says meets or misses and the most it serves; an unpriced pair is a dot", /data-fleet="1\/4"[^>]*>✗ 4\.0/.test(mGPU) && /data-fleet="2\/6"[^>]*>✓ 12/.test(mGPU) && /title="2 \/ 5: not priced">·</.test(mGPU), mGPU);
  const row = panelGridRow(same[0], {ttft: {line: {atRate: {figure: {value: 0.5}}}}, tpot: {atRate: {figure: {value: 0.02}}}, limits: {fleet: {value: 3}}}, 4, {});
  check("a fleet short of the rate misses", !row.meets && /misses/.test(row.verdict), row.verdict);
  const refusedRow = panelGridRow(same[0], {ttft: {line: {atRate: {figure: {refused: {reason: "Saturated"}}}}}, limits: {fleet: {refused: {reason: "NoPrefillCapacity"}}}}, 4, {});
  check("a fleet with no figure at all says why, and is no dash", /no figure: the model refused it \(no prefill capacity measured\)/.test(refusedRow.verdict) &&
    refusedRow.maxText === "no figure", JSON.stringify(refusedRow));

  // A limit the model refused (PinnedDefaultB at 22:49 on the client day)
  // reads its estimate, the planner's fallback: the value, its band and
  // source, and why the model refused, never a dash; Headroom with it.
  const pinned = {refused: {reason: "PinnedDefaultB"}, binding: ["decode"], estimate: {value: 18.8, unit: "r/s", source: "model",
    reason: "the model refused it (PinnedDefaultB); the lower of the roles' limits: the prefill limit binds", modelRefused: "PinnedDefaultB",
    band: {lo: 13.06, hi: 27.06, factor: 1.44, spread: 0.44, coverage: 0.8, calibration: "span"}}};
  const plim = panelLimit(pinned);
  check("a refused limit reads its fallback figure", plim.value === 18.8 && plim.fallback && plim.text === "≈ 18.8" && plim.band === "±44 %" &&
    /PinnedDefaultB/.test(plim.note), JSON.stringify(plim));
  const atLeast = panelLimit({refused: {reason: "PinnedDefaultB"}, estimate: {value: 40, source: "bound", bound: "atLeast", band: {lo: 30, factor: 1.33, coverage: 0.8, calibration: "class"}}});
  check("a bound reads as a bound, its band one side", atLeast.text === "≥ 40.0" && atLeast.band === "may read down to 30.0 r/s", JSON.stringify(atLeast));
  check("a wide band says so", panelLimit({refused: {reason: "X"}, estimate: {value: 40, source: "trend", band: {lo: 0.04, hi: 40000, factor: 1000, spread: 999, wide: true}}}).band === "band too wide to plan on");
  check("a priced limit reads as before", panelLimit({value: 24.4}).text === "24.4" && !panelLimit({value: 24.4}).fallback);
  const onFallback = panelLimit({value: 16.5, flags: ["DecodeFallbackLine"], estimate: {value: 16.5, unit: "r/s", source: "decode-fallback-line",
    reason: "priced on the decode fallback line", band: {lo: 6.42, hi: 42.4, factor: 2.57, spread: 1.57, coverage: 0.9, calibration: "pooled"}}});
  check("a limit priced on the decode fallback line reads with its band and source", onFallback.value === 16.5 && onFallback.fallback &&
    onFallback.text === "≈ 16.5" && onFallback.band === "±157 %" && /decode trend estimate \(provisional\)/.test(onFallback.source) && onFallback.code === "decode-fallback-line",
    JSON.stringify(onFallback));
  const pinRow = panelGridRow(same[0], {ttft: {line: {atRate: {figure: {value: 0.5}}}}, limits: {fleet: pinned}}, 16.6, {});
  check("a fleet on the fallback figure meets the rate it serves, and says so", pinRow.meets && pinRow.max === 18.8 &&
    pinRow.maxText === "≈ 18.8 ±44 %" && /on the fallback figure/.test(pinRow.verdict), JSON.stringify(pinRow));
  const kpis = pvKpis({traffic: [{lambda: 16.6, provided: {prefill: 5, decode: 11}, suggested: {prefill: 5, decode: 8}}], latency: []},
    {ttftStat: "p90", ttftT: 8, tpotStat: "mean", tpotT: 0.05}, {}, {rows: [{cand: {labels: ["provided"]}, plan: {limits: {fleet: pinned}}}]}, true);
  const head = kpis.find(c => c.label === "Headroom");
  check("the Headroom card reads the fallback figure, not a dash", head && head.value === "≈ +13" && /18\.8 r\/s \(±44 %, model \(fallback\)\)/.test(head.note) &&
    /PinnedDefaultB/.test(head.note), JSON.stringify(head));
  check("on the fallback figure the role that binds is the estimate's, not the refused one", /bound by prefill/.test(head.note) && !/bound by decode/.test(head.note), head.note);
  check("and no card on the row is a bare dash", kpis.filter(c => c.label === "Headroom" || /replicas/.test(c.label)).every(c => c.value !== "-"), JSON.stringify(kpis));

  // The suggested replicas: the planner's, labelled as the planner's, on a
  // source with no controller (the golden carries none); the controller's,
  // with the planner's as a faint comparison line, on one that has it.
  check("the golden carries no controller figure", !live.controller && live.traffic.every(r => r.controller == null));
  check("no controller: suggested is the planner's", live.traffic.every(r => r.suggested === r.planner));
  check("no controller: the line says it is the planner's", panelSuggestedLabel(live) === "planner (controller not on this source)", panelSuggestedLabel(live));
  check("no controller: no separate planner line", !series(panelReplicaChart(live, "decode")).includes("decode-planner"));
  check("no controller: the why names the planner", /by the planner/.test(panelWhy(live, "decode")), panelWhy(live, "decode"));
  check("no controller: the note says the controller's are not on this source", /not available on this source/.test(panelControllerReplicasNote(live)));
  // The controller's X and Y as Needed and Planned: on a recording that
  // carries them, labelled "controller (recorded)", live "controller"; the
  // planner's figure is offered beside them.
  const ctl = JSON.parse(JSON.stringify(hit));
  let carried = 0;
  for (const b of ctl.buckets) {
    if (!b.actual) continue;
    const planned = {prefill: b.actual.prefill + 1, decode: b.actual.decode + 2};
    b.controller = {planned, needed: {prefill: planned.prefill, decode: planned.decode + 1}, short: {decode: ["share-lent"]}};
    carried++;
  }
  check("buckets to carry the controller's figure", carried > 3, carried);
  const cl = panelLive(ctl, bt, {I: 900, O: 300, h: 0.2});
  check("controller: the source has it", cl.controller === true);
  check("controller: Planned is the controller's Y", cl.traffic.every(r => r.planned === r.controller && r.suggested === r.planned));
  check("controller: Needed is the controller's X", cl.traffic.filter(r => r.needed).every(r => r.needed.decode === r.planned.decode + 1));
  check("controller: the planner's is kept beside it", cl.traffic.some(r => r.planner && r.planner !== r.planned));
  check("controller: a recording says recorded", panelLineLabel("planned", cl, "recording") === "Planned · controller (recorded)", panelLineLabel("planned", cl, "recording"));
  check("controller: live says controller", panelLineLabel("needed", cl, "prometheus") === "Needed · controller", panelLineLabel("needed", cl, "prometheus"));
  check("controller: the planner's figure is offered", panelLinesOffered(cl, "rep").some(l => l.key === "planner"));
  check("controller: never plain suggested", panelSuggestedLabel(cl) !== "suggested" && panelSuggestedLabel(live) !== "suggested");
  // What sized the controller's X: the composite's contributors and path
  // (DayController.sizedBy, paths), named in the why; nothing where the
  // bucket does not say.
  check("controller: the why names no sizer the source does not carry", !/sized by/.test(panelWhy(cl, "decode")), panelWhy(cl, "decode"));
  const sized = JSON.parse(JSON.stringify(ctl));
  for (const b of sized.buckets) if (b.controller) Object.assign(b.controller, {sizedBy: {decode: ["saturation"]}, paths: {decode: ["C1-single"]}});
  const sl = panelLive(sized, bt, {I: 900, O: 300, h: 0.2});
  check("controller: the why names the analyzers that sized it", /sized by saturation alone \(C1-single\)/.test(panelWhy(sl, "decode")), panelWhy(sl, "decode"));
  check("controller: and only for the role they sized", !/sized by/.test(panelWhy(sl, "prefill")), panelWhy(sl, "prefill"));
  check("no controller: Needed and Planned are the planner's, and say so", live.traffic.every(r => r.planned === r.planner && r.needed === r.planner) &&
    panelLineLabel("planned", live, "recording") === "Planned · planner (controller not on this source)", panelLineLabel("planned", live, "recording"));
  check("no controller: no separate planner line", !panelLinesOffered(live, "rep").some(l => l.key === "planner"));
  check("no controller latency: no controller predicted line", !panelLinesOffered(cl, "lat").some(l => l.key === "controllerLat") && !cl.controllerLatency);
  const ctlLat = JSON.parse(JSON.stringify(ctl));
  for (const b of ctlLat.buckets) if (b.controller) b.controller.tpot = {mean: 0.02, p90: 0.03};
  const cll = panelLive(ctlLat, bt, {});
  check("controller latency: offered where the source carries it", cll.controllerLatency && panelLinesOffered(cll, "lat").some(l => l.key === "controllerLat"));
  const ctlLine = panelLatLines(cll, "tpot", "p90", panelLineState(panelChoosePreset("all")), {}).find(l => l.key === "controllerLat");
  check("controller latency: drawn at its statistic", ctlLine && ctlLine.pts.some(p => p[1] === 0.03), ctlLine && JSON.stringify(ctlLine.pts.slice(0, 3)));
  check("controller latency: the label says at Serving", /at Serving/.test(panelLineLabel("controllerLat", cll, "recording")));
  // The planner priced nothing (no step judged, no figure of its own in any
  // bucket): the controller's recorded prediction is still drawn, on the
  // default preset, and its chip says it is the controller's, recorded.
  const noPlan = JSON.parse(JSON.stringify(ctlLat));
  for (const b of noPlan.buckets) delete b.needed;
  const cln = panelLive(noPlan, {steps: []}, {});
  check("no planner figure: the source has none", cln.latency.length === 0 && cln.traffic.every(r => r.planner == null));
  const dflt = panelLatLines(cln, "tpot", "p90", panelLineState(null), {});
  check("no planner figure: the controller's recorded prediction is drawn on the default preset",
    dflt.some(l => l.key === "controllerLat" && l.pts.some(p => p[1] === 0.03)), JSON.stringify(dflt.map(l => l.key)));
  check("no planner figure: its chip says controller (recorded)", /controller \(recorded\)/.test(panelLineLabel("controllerLat", cln, "recording")),
    panelLineLabel("controllerLat", cln, "recording"));
  check("every preset shows the controller's prediction where it is recorded",
    Object.keys(PANEL_PRESETS).every(k => panelLineState(panelChoosePreset(k)).controllerLat === "on"));

  // The presets and the toggles.
  const act = panelLineState(panelChoosePreset("act"));
  check("act: Serving, Planned, measured, at Serving, at Planned and the target on",
    ["running", "planned", "measured", "atRunning", "atPlanned", "target"].every(k => act[k] === "on"), JSON.stringify(act));
  check("act: Needed and at Needed on auto", act.needed === "auto" && act.atNeeded === "auto");
  check("act: the band off, the controller's latency on", act.band === "off" && act.controllerLat === "on");
  check("act: the planner's figure on auto", act.planner === "auto");
  const chk = panelLineState(panelChoosePreset("check"));
  check("check: measured and predicted at Serving at the measured load, no Planned", chk.measured === "on" && chk.atMeasured === "on" && chk.planned === "off" && chk.atPlanned === "off");
  check("check: the planner's check drawn beside measured; act leaves it off", chk.check === "on" && act.check === "off", JSON.stringify({chk: chk.check, act: act.check}));
  check("every preset shows the prediction at Serving at the measured load", Object.keys(PANEL_PRESETS).every(k => panelLineState(panelChoosePreset(k)).atMeasured === "on"));
  const every = panelLineState(panelChoosePreset("all"));
  check("everything: every line on", Object.values(every).every(v => v === "on"), JSON.stringify(every));
  check("the default preset is act", panelLineState(null).planned === "on" && panelLineState(null).needed === "auto");
  const offNeeded = panelToggleLine(panelChoosePreset("act"), "needed");
  check("a toggle turns an auto line off, and wins over auto", panelLineState(offNeeded).needed === "off");
  check("toggling it again turns it on, not back to auto", panelLineState(panelToggleLine(offNeeded, "needed")).needed === "on");
  check("a toggle keeps the preset", offNeeded.preset === "act");
  check("a preset clears the toggles", Object.keys(panelChoosePreset("check").set).length === 0);

  // The tab list by keyboard: the arrows wrap, Home and End go to the ends.
  const tabKey = vm.runInContext("typeof panelTabKey === \"function\" ? panelTabKey : () => undefined", ctx);
  check("tabs: ArrowRight from Live is What if", tabKey("live", "ArrowRight") === "whatif");
  check("tabs: ArrowRight from What if wraps to Live", tabKey("whatif", "ArrowRight") === "live");
  check("tabs: ArrowLeft from Live wraps to What if", tabKey("live", "ArrowLeft") === "whatif");
  check("tabs: Home and End", tabKey("whatif", "Home") === "live" && tabKey("live", "End") === "whatif");
  check("tabs: any other key moves nowhere", tabKey("live", "a") === null && tabKey("live", "Enter") === null);

  // Auto: Needed is drawn only where it is above Planned.
  const drawn = (lines, key) => { const l = lines.find(x => x.key === key); return l ? l.pts.filter(p => p[1] != null).length : 0; };
  const eqDay = JSON.parse(JSON.stringify(ctl));
  for (const b of eqDay.buckets) if (b.controller) b.controller.needed = b.controller.planned;
  const eq = panelLive(eqDay, bt, {});
  check("auto: Needed = Planned draws no Needed", drawn(panelRepLines(eq, "decode", act), "needed") === 0, drawn(panelRepLines(eq, "decode", act), "needed"));
  check("auto: Needed > Planned draws Needed", drawn(panelRepLines(cl, "decode", act), "needed") === carried, drawn(panelRepLines(cl, "decode", act), "needed"));
  check("auto: Needed > Planned on decode only leaves prefill's off", drawn(panelRepLines(cl, "prefill", act), "needed") === 0);
  check("on: Needed drawn where it equals Planned", drawn(panelRepLines(eq, "decode", every), "needed") === carried);
  check("a saved off wins over the auto rule", drawn(panelRepLines(cl, "decode", panelLineState(offNeeded)), "needed") === 0);
  // The planner's figure beside the controller's, once the viewer sets an
  // SLO the controller is not configured for.
  const plannerDrawn = drawn(panelRepLines(cl, "decode", act), "planner");
  const clSet = Object.assign({}, cl, {sloSet: true});
  const plannerAtSet = drawn(panelRepLines(clSet, "decode", act), "planner");
  check("auto: at the configured SLO the planner's figure is not drawn", plannerDrawn === 0, plannerDrawn);
  check("auto: at a viewer's SLO the planner's figure is drawn beside the controller's",
    plannerAtSet > 0 && drawn(panelRepLines(clSet, "decode", act), "planned") > 0, plannerAtSet);
  check("a saved off wins over the planner's auto rule",
    drawn(panelRepLines(clSet, "decode", panelLineState(panelToggleLine(panelChoosePreset("act"), "planner"))), "planner") === 0);
  const marks = panelRepMarks(cl, "decode");
  check("a marker names the cause where Needed is not Planned", marks.length > 0 && marks.every(m => m.cause === "share"), JSON.stringify(marks.slice(0, 2)));
  check("no marker where they agree", panelRepMarks(eq, "decode").length === 0);
  const capDay = JSON.parse(JSON.stringify(ctl));
  for (const b of capDay.buckets) if (b.controller) b.controller.short = {decode: ["max-replicas", "quota"]};
  check("the ceiling and the limits named", panelRepMarks(panelLive(capDay, bt, {}), "decode")[0].cause === "ceiling + limits", panelRepMarks(panelLive(capDay, bt, {}), "decode")[0].cause);
  const noCause = JSON.parse(JSON.stringify(ctl));
  for (const b of noCause.buckets) if (b.controller) delete b.controller.short;
  check("no cause given: after share/limits", panelRepMarks(panelLive(noCause, bt, {}), "decode")[0].cause === "after share/limits");
  const shade = panelRepShade(cl, "decode");
  check("the gap between Serving and Planned is shaded short", shade.length === carried && shade.every(s => s.kind === "short" && s.n === 2), JSON.stringify(shade[0]));
  check("short reads short by n", panelShadeText(shade[0]) === "short by 2" && panelShadeText({kind: "spare", n: 1}) === "1 to spare");

  // The latency at Running, Planned and Needed: Running priced at every
  // bucket with traffic, Planned and Needed only where the count is not
  // Running's (or Planned's), all on one path, and collapsed where two
  // counts agree.
  const jobs = panelAtCountJobs(cl, true);
  const uses = jobs.flatMap(j => j.uses);
  check("at-count jobs price Planned and Needed where they differ", uses.filter(u => u.which === "planned").length === cl.traffic.filter(r => r.planned && r.lambda > 0).length &&
    uses.some(u => u.which === "needed"), JSON.stringify(uses.slice(0, 3)));
  check("at-count jobs are one per fleet, rate and shape", new Set(jobs.map(j => j.key)).size === jobs.length);
  const runDay = JSON.parse(JSON.stringify(eqDay));
  for (const b of runDay.buckets) if (b.controller) b.controller.planned = b.controller.needed = b.actual;
  const run = panelLive(runDay, bt, {});
  const runUses = panelAtCountJobs(run, true).flatMap(j => j.uses);
  const runOnly = runUses.filter(u => u.which !== "atMeasured");
  check("only Running is priced where Planned and Needed are Running", runOnly.length === run.traffic.filter(r => r.running && r.lambda > 0).length &&
    runOnly.every(u => u.which === "running"), JSON.stringify(runUses.slice(0, 3)));
  check("at-count jobs price Running at every bucket with traffic", uses.filter(u => u.which === "running").length === cl.traffic.filter(r => r.running && r.lambda > 0).length,
    uses.filter(u => u.which === "running").length);
  const fakeAt = {};
  for (const r of cl.traffic) fakeAt[r.t] = {running: {ttft: {value: 0.35}, tpot: {value: 0.022}}, planned: {ttft: {value: 0.3}, tpot: {value: 0.02}},
    needed: {ttft: {value: 0.25}, tpot: {value: 0.018}}};
  const lat = panelLatLines(cl, "tpot", "p90", act, fakeAt);
  check("at Running always drawn beside measured", drawn(lat, "atRunning") > 0 && drawn(lat, "measured") > 0);
  const atRun = (lat.find(l => l.key === "atRunning") || {pts: []}).pts.filter(q => q[1] != null);
  check("at Running is the plan at the running count, not the check", atRun.length > 0 && atRun.every(q => q[1] === 0.022),
    JSON.stringify(atRun.slice(0, 3)));
  check("Planned is not Running: at Planned drawn", drawn(lat, "atPlanned") === carried, drawn(lat, "atPlanned"));
  check("Needed > Planned: at Needed drawn (auto)", drawn(lat, "atNeeded") === carried, drawn(lat, "atNeeded"));
  check("Needed = Planned: one line, at Planned, no at Needed", drawn(panelLatLines(eq, "tpot", "p90", every, fakeAt), "atNeeded") === 0 &&
    drawn(panelLatLines(eq, "tpot", "p90", every, fakeAt), "atPlanned") === carried);
  check("Serving = Planned: only at Serving", drawn(panelLatLines(run, "tpot", "p90", every, fakeAt), "atPlanned") === 0 &&
    drawn(panelLatLines(run, "tpot", "p90", every, fakeAt), "atNeeded") === 0 && drawn(panelLatLines(run, "tpot", "p90", every, fakeAt), "atRunning") > 0);
  const lowDay = JSON.parse(JSON.stringify(ctl));
  for (const b of lowDay.buckets) if (b.controller) b.controller.needed = {prefill: b.controller.planned.prefill, decode: b.controller.planned.decode - 1};
  const low = panelLive(lowDay, bt, {});
  check("auto: Needed below Planned draws no line at Needed", drawn(panelLatLines(low, "tpot", "p90", act, fakeAt), "atNeeded") === 0 &&
    drawn(panelLatLines(low, "tpot", "p90", every, fakeAt), "atNeeded") === carried, drawn(panelLatLines(low, "tpot", "p90", act, fakeAt), "atNeeded"));
  check("the band is off on act, on on everything", drawn(lat, "band") === 0 && lat.every(l => l.key !== "band") && panelLatLines(cl, "tpot", "p90", every, fakeAt).some(l => l.key === "band"));

  // The tooltip lists every line, hidden ones too, and the equal counts.
  const tRow = cl.traffic.find(r => r.planned && r.lambda > 0);
  const tip = panelTooltip(cl, tRow.t, {chart: "rep", role: "decode", state: act, sourceKind: "recording"});
  const planner = tip.items.find(i => i.key === "planner");
  check("tooltip: a hidden line is listed, with its value", planner && planner.hidden && planner.value !== "-", JSON.stringify(planner));
  check("tooltip: every offered line is listed", tip.items.length === panelLinesOffered(cl, "rep").length);
  const eqTip = panelTooltip(eq, tRow.t, {chart: "rep", role: "decode", state: act, sourceKind: "recording"});
  check("tooltip: Needed = Planned is said, Needed hidden", eqTip.notes.includes("Needed = Planned") && eqTip.items.find(i => i.key === "needed").hidden, JSON.stringify(eqTip));
  const latTip = panelTooltip(run, tRow.t, {chart: "lat", kind: "tpot", stat: "p90", state: act, at: fakeAt, target: 0.03, sourceKind: "recording"});
  check("tooltip: Serving = Planned on the latency chart", latTip.notes.includes("Serving = Planned") &&
    /Serving = Planned/.test(latTip.items.find(i => i.key === "atPlanned").value), JSON.stringify(latTip.items.find(i => i.key === "atPlanned")));
  const latTip2 = panelTooltip(cl, tRow.t, {chart: "lat", kind: "tpot", stat: "p90", state: chk, at: fakeAt, target: 0.03, sourceKind: "recording"});
  const hiddenPlanned = latTip2.items.find(i => i.key === "atPlanned");
  check("tooltip: at Planned listed while hidden, with its value", hiddenPlanned.hidden && hiddenPlanned.value === panelSec(0.02), JSON.stringify(hiddenPlanned));
  check("tooltip: both at Needed and at Planned named where they differ", latTip2.items.find(i => i.key === "atNeeded").value === panelSec(0.018));

  // The controller replayed over a recording that carries none of its own
  // figures (dayplan buckets[].controllerReplayed): Needed and Planned are
  // its X and Y, labelled replayed with the switch set, its warm-up marked;
  // the controller's own figures win where a bucket has both.
  const repDay = JSON.parse(JSON.stringify(hit));
  const repBuckets = repDay.buckets.filter(b => b.actual);
  const reached = repBuckets.slice(0, repBuckets.length - 2);
  reached.forEach((b, i) => {
    const planned = {prefill: b.actual.prefill, decode: b.actual.decode + 1};
    b.controllerReplayed = {planned, needed: {prefill: planned.prefill, decode: planned.decode + (i % 2)}};
    if (i < 3) b.controllerReplayedWarmUp = true;
  });
  repDay.controllerReplay = {label: "controller (replayed, no quota/inventory)", set: "planner", setLabel: "controller with the planner's recipe",
    status: "replaying", cycles: 40, through: reached[reached.length - 1].start, warmUpCycles: 3};
  check("buckets for the replay to reach, and some it has not", reached.length > 4 && repBuckets.length - reached.length === 2, reached.length);
  const rl = panelLive(repDay, bt, {});
  check("replayed: the controller's figures are drawn, as replayed", rl.controller === true && rl.replayed === true && rl.replay.set === "planner");
  check("replayed: Planned is the replayed Y", rl.traffic.filter(r => r.ctlFrom === "replayed").length === reached.length &&
    rl.traffic.filter(r => r.ctlFrom === "replayed").every(r => r.planned === r.controller && r.planned.decode === r.provided.decode + 1));
  check("replayed: the label names the replay and the set", panelControllerSource(rl, "recording") === PANEL_REPLAYED + " · controller with the planner's recipe",
    panelControllerSource(rl, "recording"));
  check("replayed: the chip names it", panelLineLabel("needed", rl, "recording") === "Needed · controller (replayed, no quota/inventory) · controller with the planner's recipe",
    panelLineLabel("needed", rl, "recording"));
  check("replayed: a state with no words takes the page's", panelControllerSetLabel({set: "shipped"}) === "controller as shipped" &&
    panelControllerSetLabel(null) === "controller as shipped" && panelControllerSetLabel({set: "planner"}) === "controller with the planner's recipe");
  const repNote = panelControllerReplicasNote(rl);
  check("replayed: the note says what the replay lacks", /no quota, node inventory, scale targets or router source/.test(repNote) && /default variant cost/.test(repNote) &&
    /Replaying: 40 cycles so far/.test(repNote), repNote);
  check("replayed: no bounds note where the replay ran with them", !/no ScaledObject floor or ceiling/.test(repNote), repNote);
  const unb = JSON.parse(JSON.stringify(repDay));
  unb.controllerReplay.detail = "it ran with no ScaledObject floor or ceiling at 40 of the 40 cycles replayed, where the recording carries none (no HPA in the capture)";
  const unbNote = panelControllerReplicasNote(panelLive(unb, bt, {}));
  check("replayed: the note says the replay ran unbounded", /The controller replay: it ran with no ScaledObject floor or ceiling at 40 of the 40 cycles/.test(unbNote), unbNote);
  check("replayed: no predicted latency of its own", !rl.controllerLatency && !panelLinesOffered(rl, "lat").some(l => l.key === "controllerLat"));
  check("replayed: the planner's figure is offered beside it", panelLinesOffered(rl, "rep").some(l => l.key === "planner"));

  // serve with no --policy (the client runs no autoscaler of ours): the
  // replay ran at the default policy, so Planned and Needed are the
  // planner's, sized to the SLO, and the replay is its own dashed line, off
  // by default, marked where it misses the SLO at the planner's price. With
  // --policy, Planned stays the controller's, and a miss is still marked.
  {
    const sloCB = {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.011};
    const defDay = JSON.parse(JSON.stringify(repDay));
    defDay.controllerReplay.status = "done";
    defDay.controllerReplay.caughtUp = true;
    defDay.controllerReplay.policy = {scaleUpThreshold: 0.85, scaleDownBoundary: 0.7, source: "defaults",
      words: "scaling policy: defaults 0.85 / 0.70 (scale-up threshold / scale-down boundary, both roles), not read from the cluster; give serve --policy FILE to replay the deployed one"};
    const dl = panelLive(defDay, bt, {});
    const sized = dl.traffic.filter(r => r.planner);
    check("no --policy: buckets the planner sized", sized.length > 4, sized.length);
    check("no --policy: Planned and Needed are the planner's, not the replay's", dl.controller === false &&
      dl.traffic.every(r => r.planned === r.planner && r.needed === r.planner), JSON.stringify(dl.traffic.slice(0, 2).map(r => [r.planned, r.controller])));
    check("no --policy: Planned is labelled sized to your SLO", panelLineLabel("planned", dl, "prometheus") === "Planned · planner, sized to your SLO" &&
      panelLineLabel("needed", dl, "prometheus") === "Needed · planner, sized to your SLO", panelLineLabel("planned", dl, "prometheus"));
    const ctlLabel = panelLineLabel("ctlReplay", dl, "prometheus");
    check("no --policy: the replay is its own line, labelled as the default policy, not sized to the SLO",
      panelLinesOffered(dl, "rep").some(l => l.key === "ctlReplay") &&
      ctlLabel === "our controller, default policy 0.85/0.70 (your cluster has no autoscaler): not sized to your SLO", ctlLabel);
    const actState = panelLineState(panelChoosePreset("act"));
    check("no --policy: the replay line is off by default", actState.ctlReplay === "off" &&
      !panelRepLines(dl, "decode", actState).some(l => l.key === "ctlReplay"), actState.ctlReplay);
    const onState = panelLineState(panelToggleLine(panelChoosePreset("act"), "ctlReplay"));
    const onLine = panelRepLines(dl, "decode", onState).find(l => l.key === "ctlReplay");
    check("no --policy: turned on, the replay line draws the replayed counts", onLine && onLine.pts.filter(p => p[1] != null).length === reached.length,
      onLine && onLine.pts.filter(p => p[1] != null).length);
    check("no --policy: the replay is not offered under a policy given to serve", !panelLinesOffered(rl, "rep").some(l => l.key === "ctlReplay"));
    const jobsDef = panelAtCountJobs(dl, true);
    check("no --policy: the replay's count is priced", jobsDef.some(j => j.uses.some(u => u.which === "ctlReplay")),
      JSON.stringify(jobsDef.map(j => j.uses.map(u => u.which))));
    // The planner prices the replay's count at 14.9 ms, over 11 ms.
    const atDef = {};
    for (const r of dl.traffic) atDef[r.t] = {running: {ttft: {value: 2.1}, tpot: {value: 0.0099}}, planned: {ttft: {value: 2.2}, tpot: {value: 0.0105}},
      ctlReplay: {ttft: {value: 7.15}, tpot: {value: 0.0149}}};
    const rr = dl.traffic.find(r => r.ctlReplay && r.planner);
    const tipDef = panelTooltip(dl, rr.t, {chart: "rep", role: "decode", state: onState, sourceKind: "prometheus", at: atDef, slo: sloCB});
    const missWords = tipDef.notes.find(n => /our controller's/.test(n)) || "";
    check("no --policy: the tooltip marks the replay's SLO miss at the planner's price",
      /misses TTFT p90 3\.00 s: 7\.15 s/.test(missWords) && /misses TPOT mean 11(\.0)? ms: 14\.9 ms/.test(missWords), JSON.stringify(tipDef.notes));
    const okAt = {};
    for (const r of dl.traffic) okAt[r.t] = {ctlReplay: {ttft: {value: 2}, tpot: {value: 0.0102}}};
    check("no --policy: no mark where the replay meets the SLO",
      !panelTooltip(dl, rr.t, {chart: "rep", role: "decode", state: onState, sourceKind: "prometheus", at: okAt, slo: sloCB}).notes.some(n => /misses/.test(n)));
    const satAt = {};
    for (const r of dl.traffic) satAt[r.t] = {ctlReplay: {ttft: {value: 2}, tpot: {refused: {reason: "RefusedSaturated"}}}};
    check("no --policy: a saturated price is a miss, said as saturated",
      panelTooltip(dl, rr.t, {chart: "rep", role: "decode", state: onState, sourceKind: "prometheus", at: satAt, slo: sloCB}).notes.some(n => /TPOT mean .*: saturated/.test(n)));
    pvState.at = atDef;
    pvState.slo = sloCB;
    const chartDef = pvRepChart(dl, "decode", onState, "prometheus").markup;
    check("no --policy: the chart draws the replay dashed and marks its misses", /data-series="decode-ctlReplay"/.test(chartDef) && /class="ln-ctlreplay"/.test(chartDef) &&
      /data-slomiss="decode"/.test(chartDef), chartDef.slice(0, 200));
    check("no --policy: the replay's note says Planned is the planner's, sized to your SLO", /sized to your SLO/.test(panelControllerReplicasNote(dl)) &&
      /default policy/.test(panelControllerReplicasNote(dl)), panelControllerReplicasNote(dl));
    // The decode card at the live point: the replay's count said as not
    // sized to the SLO, and its miss.
    const fullDef = JSON.parse(JSON.stringify(defDay));
    for (const b of fullDef.buckets) if (b.actual && !b.controllerReplayed) b.controllerReplayed = {planned: {prefill: b.actual.prefill, decode: b.actual.decode + 1}};
    const fdl = panelLive(fullDef, bt, {});
    const atFull = {};
    for (const r of fdl.traffic) atFull[r.t] = {ctlReplay: {ttft: {value: 2}, tpot: {value: 0.0149}}};
    const decCard = pvKpis(fdl, sloCB, {}, null, true, atFull).find(c => /^Decode replicas/.test(c.label)) || {};
    check("no --policy: the decode card names the replay as not sized to the SLO, and its miss",
      /our controller at the default policy would run \d+ \(not sized to your SLO\)/.test(decCard.note || "") && /misses TPOT mean 11(\.0)? ms: 14\.9 ms/.test(decCard.note || "") &&
      /planner, sized to your SLO/.test(decCard.note || ""), decCard.note);
    // With --policy: Planned is the controller's; an SLO miss is still marked.
    const fileDay = JSON.parse(JSON.stringify(defDay));
    fileDay.controllerReplay.policy.source = "file";
    const fl = panelLive(fileDay, bt, {});
    check("--policy: Planned stays the controller's replay", fl.controller === true && fl.traffic.filter(r => r.ctlFrom === "replayed").every(r => r.planned === r.controller) &&
      !panelLinesOffered(fl, "rep").some(l => l.key === "ctlReplay"));
    const fr = fl.traffic.find(r => r.ctlFrom === "replayed" && !ctx.panelSameCount(r.planned, r.running, "fleet"));
    const atFile = {[fr.t]: {planned: {ttft: {value: 2.2}, tpot: {value: 0.0149}}}};
    const tipFile = panelTooltip(fl, fr.t, {chart: "rep", role: "decode", state: actState, sourceKind: "prometheus", at: atFile, slo: sloCB});
    check("--policy: the tooltip marks Planned's SLO miss", tipFile.notes.some(n => /^Planned .*misses TPOT mean 11(\.0)? ms: 14\.9 ms/.test(n)), JSON.stringify(tipFile.notes));
    pvState.at = atFile;
    check("--policy: the chart marks Planned's miss", /data-slomiss="decode"/.test(pvRepChart(fl, "decode", actState, "prometheus").markup));
    pvState.at = null;
    pvState.slo = null;
  }
  const both = JSON.parse(JSON.stringify(repDay));
  for (const b of both.buckets) if (b.controllerReplayed) b.controller = {planned: b.actual, needed: b.actual};
  const bl = panelLive(both, bt, {});
  check("own figures win over the replay, and say recorded", !bl.replayed && bl.traffic.every(r => r.ctlFrom !== "replayed") && !bl.traffic.some(r => r.warmUp) &&
    panelControllerSource(bl, "recording") === "controller (recorded)", panelControllerSource(bl, "recording"));
  // Own figures on part of the window only: the other buckets draw no
  // controller figure, never the replayed one under the controller's name.
  const part = JSON.parse(JSON.stringify(repDay));
  let ownOn = 0;
  part.buckets.forEach((b, i) => { if (b.controllerReplayed && i % 2 === 0) { b.controller = {planned: b.actual, needed: b.actual}; ownOn++; } });
  const pl = panelLive(part, bt, {});
  check("own figures on part of the window: no bucket falls back to the replay", ownOn > 0 && !pl.replayed &&
    pl.traffic.every(r => r.ctlFrom !== "replayed") && pl.traffic.filter(r => r.ctlFrom === "own").length === ownOn,
    JSON.stringify(pl.traffic.map(r => r.ctlFrom)));

  // The existing rules hold on the replay: Needed only where it is above
  // Planned on act, the prediction at Serving on in every preset.
  const above = rl.traffic.filter(r => r.needed && r.planned && r.needed.decode > r.planned.decode).length;
  check("replayed: auto Needed only where it is above Planned", above > 0 && drawn(panelRepLines(rl, "decode", act), "needed") === above,
    `${drawn(panelRepLines(rl, "decode", act), "needed")} vs ${above}`);

  // The chooser: offered on a recording the server replays, and asked for
  // in the day plan; remembered where the store works.
  const recIn = {inputsId: "i1", source: {kind: "recording", name: "r.jsonl.gz"}, fleet: {decode: {}}};
  const promIn = {inputsId: "i2", source: {kind: "prometheus", namespace: "ns"}, fleet: {decode: {}}};
  // Coordinator MUST-FIX 1: with serve --policy the replay is asked by
  // default; without it (defaults) only once the viewer turns its line on.
  const pfile = {source: "file"}, pdflt = {source: "defaults"};
  check("chooser: a recording and a live window ask for the replay with --policy, unless they carry the controller's own", panelWantsReplay(recIn, false, pfile) && panelWantsReplay(promIn, false, pfile) &&
    !panelWantsReplay(recIn, true, pfile) && !panelWantsReplay(promIn, true, pfile));
  check("chooser: without --policy the replay is not asked until its line is on", !panelWantsReplay(recIn, false, pdflt) && !panelWantsReplay(promIn, false, pdflt) &&
    !panelWantsReplay(promIn, false, null) && panelWantsReplay(promIn, false, pdflt, true) && !panelWantsReplay(promIn, true, pdflt, true));
  check("chooser: without --policy its line is offered before the replay is read", (ctx.panelReplayLineOffered || (() => null))(promIn, false, pdflt) === true &&
    (ctx.panelReplayLineOffered || (() => null))(promIn, false, pfile) === false && (ctx.panelReplayLineOffered || (() => null))(promIn, true, pdflt) === false);
  check("chooser: the day plan carries the set", pvDayRequest(recIn, {ttftStat: "p90", ttftT: 1, tpotStat: "p90", tpotT: 0.05}, "planner").controllerReplay === "planner" &&
    !("controllerReplay" in pvDayRequest(recIn, {ttftStat: "p90", ttftT: 1, tpotStat: "p90", tpotT: 0.05}, "")));
  {
    // The replayed controller runs at the page's SLO: the sliders' targets
    // and where they came from ride on the day plan that asks for it.
    const edited = {ttftStat: "p95", ttftT: 2.5, tpotStat: "mean", tpotT: 0.012, from: "edited on the page"};
    const req = pvDayRequest(recIn, edited, "shipped");
    check("chooser: the replayed controller is asked at the page's SLO, and says it was edited",
      req.slo.ttft.target === 2.5 && req.slo.ttft.statistic === "p95" && req.slo.tpot.target === 0.012 &&
      req.controllerReplaySLOSource === "edited" && !("controllerReplaySLOSource" in pvDayRequest(recIn, edited, "")), JSON.stringify(req));
  }
  pvState.ctlSet = "planner";
  pvState.sources = {controllerPolicy: {source: "file"}};
  const askedSet = pvCtlSet(recIn);
  pvState.ctlOwn["r.jsonl.gz"] = panelDayOwnController(both);
  check("chooser: the panel asks the set chosen, and stops where the recording has its own", askedSet === "planner" && pvCtlSet(recIn) === "" && pvCtlSet(promIn) === "planner",
    `${askedSet} ${pvCtlSet(recIn)} ${pvCtlSet(promIn)}`);
  pvState.ctlOwn[panelSourceKey(promIn)] = true;
  check("chooser: a live window with the controller's own stops asking", pvCtlSet(promIn) === "" && panelSourceKey(promIn) === "prometheus:ns", panelSourceKey(promIn));
  // The live window replayed: the same label as a recording's, the note
  // names the window, and a failed replay falls back to the planner's
  // figure with the reason.
  const liveRl = Object.assign({}, rl, {sourceKind: "prometheus"});
  check("live replay: labelled as replayed, the note names the window", panelControllerSource(liveRl, "prometheus") === PANEL_REPLAYED + " · controller with the planner's recipe" &&
    /replayed over this window/.test(panelControllerReplicasNote(liveRl)), panelControllerReplicasNote(liveRl));
  const liveFail = JSON.parse(JSON.stringify(hit));
  liveFail.controllerReplay = {label: "controller (replayed, no quota/inventory)", set: "shipped", status: "failed", detail: "the controller decided nothing at any of the window's 4 cycles", cycles: 4, warmUpCycles: 0, caughtUp: true};
  const lf = Object.assign(panelLive(liveFail, bt, {}), {sourceKind: "prometheus"});
  check("live replay: a failed replay keeps the planner's figure and says why", !lf.controller && panelControllerSource(lf, "prometheus") === "planner (controller not on this source)" &&
    /The controller replay: the controller decided nothing/.test(panelControllerReplicasNote(lf)), panelControllerReplicasNote(lf));
  check("chooser: a day plan with none of the controller's own is told apart", !panelDayOwnController(repDay) && panelDayOwnController(both));
  const chooser = pvCtlChooser(rl);
  check("chooser: both sets offered, the one asked pressed", /data-ctlset="shipped" aria-pressed="false">controller as shipped</.test(chooser) &&
    /data-ctlset="planner" aria-pressed="true">controller with the planner&#39;s recipe</.test(chooser), chooser);
  check("chooser: offered while replaying", panelReplayOffered(rl));
  const unavail = JSON.parse(JSON.stringify(hit));
  unavail.controllerReplay = {label: "controller (replayed, no quota/inventory)", set: "shipped", status: "unavailable", detail: "the server replays the controller only in replay mode (--replay)", cycles: 0, warmUpCycles: 0};
  const ul = panelLive(unavail, bt, {});
  check("chooser: not offered where the server cannot replay, and the note says why", !panelReplayOffered(ul) && pvCtlChooser(ul) === "" &&
    /only in replay mode/.test(panelControllerReplicasNote(ul)), panelControllerReplicasNote(ul));
  check("chooser: not offered where the recording has its own", !panelReplayOffered(bl) && !panelReplayOffered(live));
  const setMem = {data: {}, getItem(k) { return this.data[k] ?? null; }, setItem(k, v) { this.data[k] = String(v); }};
  check("chooser: the set is saved and read back", panelSaveControllerSet(() => setMem, "planner") && panelLoadControllerSet(() => setMem) === "planner" &&
    setMem.data[PANEL_CONTROLLER_SET_KEY] === "planner");
  const setThrows = () => { throw new Error("SecurityError: storage disabled"); };
  check("chooser: a store that throws reads as shipped, and saving says it could not", panelLoadControllerSet(setThrows) === "shipped" && panelSaveControllerSet(setThrows, "planner") === false);
  check("chooser: no store, or a set no replay runs, reads as shipped", panelLoadControllerSet(() => null) === "shipped" &&
    panelLoadControllerSet(() => ({getItem() { return "bogus"; }})) === "shipped");

  // The warm-up: marked on the buckets whose cycles are, shaded and named.
  check("warm-up: the first replayed buckets, and only those", rl.traffic.filter(r => r.warmUp).length === 3 && rl.traffic.filter(r => r.warmUp).every(r => r.ctlFrom === "replayed"),
    rl.traffic.filter(r => r.warmUp).length);
  const warm = panelWarmUps(rl);
  const warmRows = rl.traffic.filter(r => r.warmUp);
  check("warm-up: one stretch over them", warm.length === 1 && warm[0].t0 === warmRows[0].t && warm[0].t1 === warmRows[2].t + rl.step, JSON.stringify(warm));
  const warmTip = panelTooltip(rl, warmRows[0].t, {chart: "rep", role: "decode", state: act, sourceKind: "recording"});
  const coldRow = rl.traffic.filter(r => r.ctlFrom === "replayed" && !r.warmUp)[0];
  const coldTip = panelTooltip(rl, coldRow.t, {chart: "rep", role: "decode", state: act, sourceKind: "recording"});
  check("warm-up: the tooltip names it there, and not after", warmTip.notes.includes(PANEL_WARMUP_NOTE) && !coldTip.notes.includes(PANEL_WARMUP_NOTE), JSON.stringify(warmTip.notes));
  check("warm-up: the latency tooltip names it too", panelTooltip(rl, warmRows[0].t, {chart: "lat", kind: "tpot", stat: "p90", state: act, at: {}, target: 0.03, sourceKind: "recording"}).notes.includes(PANEL_WARMUP_NOTE));
  const repChart = pvRepChart(rl, "decode", act, "recording").markup;
  check("warm-up: shaded on the replica chart", (repChart.match(/data-warmup="decode"/g) || []).length === 1 && /warm-up<\/text>/.test(repChart));
  check("warm-up: none drawn without a replay", !/data-warmup/.test(pvRepChart(cl, "decode", act, "recording").markup) && panelWarmUps(cl).length === 0);
  check("warm-up: the note says it", /warm-up are its cold start/.test(repNote), repNote);
  // A window past the warm-up (the cursor at 12:59) shades nothing, and the
  // note says where the warm-up was instead of saying nothing.
  const later = JSON.parse(JSON.stringify(repDay));
  for (const b of later.buckets) delete b.controllerReplayedWarmUp;
  later.controllerReplay.warmUpThrough = "2026-11-17T18:52:15Z";
  const laterNote = panelControllerReplicasNote(panelLive(later, bt, {}));
  check("warm-up: before the window, the note says where it was", /Its warm-up \(3 cycles, through 18:52 UTC\) is before this window/.test(laterNote) &&
    !/Grey-shaded/.test(laterNote), laterNote);

  // Absent fields read as absent, never 0: a bucket the replay has not
  // reached has no Planned; a replay with no X has no Needed.
  const unreached = rl.traffic.filter(r => r.provided && r.ctlFrom === "");
  check("absent: buckets past the replay have no Planned or Needed, not the planner's or 0", unreached.length === 2 && unreached.every(r => r.planned === null && r.needed === null),
    JSON.stringify(unreached.map(r => [r.planned, r.needed])));
  const noX = JSON.parse(JSON.stringify(repDay));
  for (const b of noX.buckets) if (b.controllerReplayed) delete b.controllerReplayed.needed;
  const nx = panelLive(noX, bt, {});
  check("absent: a replay with no X draws no Needed", nx.controller && nx.traffic.every(r => r.needed === null) &&
    drawn(panelRepLines(nx, "decode", every), "needed") === 0 && panelRepMarks(nx, "decode").length === 0);
  const notYet = JSON.parse(JSON.stringify(hit));
  notYet.controllerReplay = {label: "controller (replayed, no quota/inventory)", set: "shipped", setLabel: "controller as shipped", status: "replaying", cycles: 0, warmUpCycles: 0};
  const ny = panelLive(notYet, bt, {});
  check("absent: a replay that has reached nothing keeps the planner's, and says so", !ny.controller && !ny.replayed && panelReplayOffered(ny) &&
    panelControllerSource(ny, "recording") === "planner (controller not on this source)", panelControllerSource(ny, "recording"));
  const noState = JSON.parse(JSON.stringify(repDay));
  delete noState.controllerReplay;
  for (const b of noState.buckets) delete b.controllerReplayedWarmUp;
  const ns = panelLive(noState, bt, {});
  check("absent: no replay state still labels the replay, as shipped, and marks no warm-up", ns.replayed && ns.replay === null &&
    panelControllerSource(ns, "recording") === PANEL_REPLAYED + " · controller as shipped" && panelWarmUps(ns).length === 0, panelControllerSource(ns, "recording"));

  // The controller is replayed at the page's SLO: the note names it, says
  // where it took the place of the recording policy's own, and what a
  // controller's policy cannot state. A new SLO replays from the first
  // cycle: until the replay reaches the cursor the note says it is
  // re-pricing, and Needed and Planned are the replay's so far, never the
  // planner's under the controller's name.
  const atSLO = JSON.parse(JSON.stringify(repDay));
  atSLO.controllerReplay.slo = {ttft: {statistic: "p90", seconds: 2}, tpot: {statistic: "mean", seconds: 0.02}};
  atSLO.controllerReplay.caughtUp = true;
  const al = panelLive(atSLO, bt, {});
  al.policy = {ttft: {statistic: "p90", seconds: 1}, tpot: {statistic: "mean", seconds: 0.02, from: "server"}};
  const sloNote = panelControllerReplicasNote(al);
  check("SLO: the note names the SLO the controller was replayed at", /at this SLO \(TTFT p90 ≤ 2\.00 s, TPOT mean ≤ 20 ms\)/.test(sloNote), sloNote);
  check("SLO: and the recording policy's target it replaced, not the server's", /in place of the recording policy's TTFT p90 ≤ 1\.00 s/.test(sloNote) &&
    !/in place of[^.;]*TPOT/.test(sloNote), sloNote);
  check("SLO: a replay caught up is not re-pricing", !al.pending && !/Re-pricing/.test(sloNote), sloNote);
  al.policy = {ttft: {statistic: "p90", seconds: 2}};
  check("SLO: the policy's own SLO is not said to be replaced", !/in place of/.test(panelControllerReplicasNote(al)), panelControllerReplicasNote(al));
  const unst = JSON.parse(JSON.stringify(atSLO));
  unst.controllerReplay.slo = {ttft: {statistic: "p90", seconds: 2}, unstated: ["TPOT p90"]};
  const oddNote = panelControllerReplicasNote(panelLive(unst, bt, {}));
  check("SLO: a target no controller policy states is said to be left out", /TPOT p90 is not a target a controller's policy states/.test(oddNote), oddNote);
  const pend = JSON.parse(JSON.stringify(notYet));
  pend.controllerReplay.caughtUp = false;
  pend.controllerReplay.slo = {tpot: {statistic: "mean", seconds: 0.02}};
  const pl2 = panelLive(pend, bt, {});
  const pendNote = panelControllerReplicasNote(pl2);
  check("re-pricing: a replay behind the cursor at a new SLO is pending, drawn as the replay", pl2.pending && pl2.controller && pl2.replayed &&
    panelControllerSource(pl2, "recording") === PANEL_REPLAYED + " · controller as shipped", panelControllerSource(pl2, "recording"));
  check("re-pricing: Needed and Planned are not the planner's while it replays", pl2.traffic.every(r => r.planned === null && r.needed === null),
    JSON.stringify(pl2.traffic.map(r => r.planned)));
  check("re-pricing: the note says so", /^Re-pricing at the new SLO: the controller is replayed again from the recording's first cycle, 0 cycles so far/.test(pendNote) &&
    !/Replaying: /.test(pendNote), pendNote);
  const partial = JSON.parse(JSON.stringify(repDay));
  partial.controllerReplay.caughtUp = false;
  const pp = panelLive(partial, bt, {});
  check("re-pricing: the buckets it reached are drawn", pp.pending && pp.traffic.filter(r => r.ctlFrom === "replayed").length === reached.length);
  const done = JSON.parse(JSON.stringify(pend));
  done.controllerReplay.status = "done";
  check("re-pricing: a replay done is not pending", !panelLive(done, bt, {}).pending);

  // The choice is remembered where the store works, and the panel draws
  // the default where it does not.
  const mem = {data: {}, getItem(k) { return this.data[k] ?? null; }, setItem(k, v) { this.data[k] = String(v); }};
  check("the choice is saved", panelSaveChoice(() => mem, offNeeded));
  check("and read back", JSON.stringify(panelLoadChoice(() => mem)) === JSON.stringify(offNeeded), JSON.stringify(panelLoadChoice(() => mem)));
  const throws = () => { throw new Error("SecurityError: storage disabled"); };
  check("a store that throws reads the default", panelLoadChoice(throws).preset === "act" && Object.keys(panelLoadChoice(throws).set).length === 0);
  check("a store that throws does not save, and does not throw", panelSaveChoice(throws, offNeeded) === false);
  check("no store reads the default", panelLoadChoice(() => null).preset === "act");
  const junk = {getItem() { return "{not json"; }};
  check("a store with junk reads the default", panelLoadChoice(() => junk).preset === "act");
  const odd = {getItem() { return JSON.stringify({preset: "check", set: {needed: "yes", bogus: true, band: true}}); }};
  check("a stored choice keeps only real lines set to booleans", JSON.stringify(panelLoadChoice(() => odd)) === JSON.stringify({preset: "check", set: {band: true}}),
    JSON.stringify(panelLoadChoice(() => odd)));

  let asked = 0;
  const read = await panelAtCountRead({jobs: jobs.slice(0, 3), base: {inputsId: "x"}, width: 2, current: () => true,
    ask: async (m, path, body) => { asked++; if (asked === 2) throw new Error("busy"); return {ttft: {line: {atRate: {figure: {value: body.fleet.decode / 10}}}}, tpot: {atRate: {figure: {value: 0.01}}}}; }});
  check("at-count read: one plan a job, on v1/plan", asked === Math.min(3, jobs.length), asked);
  check("at-count read: each bucket of a job gets its figure, a failed plan none", read && Object.values(read).some(e => Object.values(e).some(f => f.error === "busy")) &&
    Object.values(read).some(e => Object.values(e).some(f => f.ttft && f.ttft.value > 0)), JSON.stringify(read).slice(0, 200));
  const stale = await panelAtCountRead({jobs: jobs.slice(0, 2), base: {}, current: () => false, ask: async () => ({})});
  check("at-count read: a stale reading returns nothing", stale === null);

  check("Server-Timing is read by stage", panelTiming(12.4, "resolve;dur=3.2, price;dur=7") === "priced in 12 ms (server: resolve 3 ms, price 7 ms)", panelTiming(12.4, "resolve;dur=3.2, price;dur=7"));
  check("without it the stages are not yet available", /not yet available/.test(panelTiming(12, "")));

  // Planner vs controller: each role at the latest bucket with both, and a
  // role the planner did not size says so in words, never "≥ -".
  const pvc = pvPlannerVsController({traffic: [
    {t: 1, controller: {prefill: 5, decode: 3}, planner: {prefill: 4, decode: 3}},
    {t: 2, controller: {prefill: 5, decode: 11}, planner: {decode: 3, atLeast: true}}]}, ["prefill", "decode"]);
  check("planner vs controller: no dash", !/-(;|$)|≥ -/.test(pvc), pvc);
  check("planner vs controller: prefill from the latest bucket with both", /^prefill: controller 5, planner 4;/.test(pvc), pvc);
  check("planner vs controller: decode at the latest bucket, the bound kept", /decode: controller 11, planner ≥ 3$/.test(pvc), pvc);
  // A bucket whose decode the planner sized at the lowest TPOT measured, the
  // target under it (the day plan's tpotFloor), says so on Live in words:
  // in the replicas and TPOT tooltips and beside the planner's decode.
  {
    const words = "The lowest TPOT this fleet has been measured at is 11.07 ms; adding decode will not lower it according to the data. The 10.70 ms target is within the measurement error of it, and not met as priced.";
    const fd = JSON.parse(JSON.stringify(dayPlan));
    const fb = fd.buckets.find(b => b.needed);
    fb.tpotFloor = {target: 0.0107, floor: 0.01107, words};
    const fl = panelLive(fd, bt, {I: 900, O: 300, h: 0.2});
    const frow = fl.traffic.find(r => r.tpotFloor);
    check("floor: the Live row carries the day plan's words", !!frow && frow.tpotFloor.words === words);
    const st = panelLineState(panelChoosePreset("all"));
    const rt = frow ? panelTooltip(fl, frow.t, {chart: "rep", role: "decode", state: st, sourceKind: "recording"}) : {notes: []};
    check("floor: the decode replicas tooltip says it", rt.notes.some(n => n.endsWith(words)), JSON.stringify(rt.notes));
    const pt = frow ? panelTooltip(fl, frow.t, {chart: "rep", role: "prefill", state: st, sourceKind: "recording"}) : {notes: []};
    check("floor: the prefill replicas tooltip does not", !!frow && !pt.notes.some(n => n.includes(words)), JSON.stringify(pt.notes));
    const lt = frow ? panelTooltip(fl, frow.t, {chart: "lat", kind: "tpot", stat: "mean", state: st, at: {}, target: 0.0107, sourceKind: "recording"}) : {notes: []};
    check("floor: the TPOT tooltip says it", lt.notes.includes(words), JSON.stringify(lt.notes));
    const pvf = pvPlannerVsController({traffic: [{t: 1, lambda: 6, controller: {prefill: 4, decode: 9}, planner: {prefill: 4, decode: 11}, tpotFloor: {words}}]}, ["prefill", "decode"]);
    check("floor: planner vs controller says it beside the planner's decode", pvf.endsWith(`decode: controller 9, planner 11 (${words})`) && !/prefill: [^;]*measured at is/.test(pvf), pvf);
  }
  // The Headroom card's fallback, with no planner need: the controller's
  // own need where it has one, else what it plans, said as a plan.
  {
    const hc = ctx.pvHeadroomContext;
    const own = hc({provided: {prefill: 4, decode: 8}, ctlNeeded: {prefill: 4, decode: 10}, suggested: {prefill: 4, decode: 9}}, null, 6, true);
    check("headroom: the controller's own need is named as a need", /the controller needs 2 more decode/.test(own.short), own.short);
    const plans = hc({provided: {prefill: 4, decode: 8}, suggested: {prefill: 4, decode: 9}}, null, 6, true);
    check("headroom: the controller's plan is never called a need", /the controller plans 1 more decode/.test(plans.short) && !/needs/.test(plans.short), plans.short);
  }
  const pvNone = pvPlannerVsController({traffic: [{t: 2, controller: {prefill: 17, decode: 11}, planner: {decode: 4, atLeast: true}}]}, ["prefill", "decode"]);
  check("planner vs controller: a role the planner did not size says why", /prefill: controller 17; the planner reads no prefill limit at this SLO/.test(pvNone) && !/≥ -/.test(pvNone), pvNone);

  // The starting SLO: the policy's, else the server's (serve --ttft-target),
  // else the page's, and the note says which.
  const srv = pvSLO({policy: {ttft: {statistic: "p90", seconds: 8, from: "server"}, tpot: {statistic: "mean", seconds: 0.05, from: "server"}}});
  check("the server's SLO is the start where the policy sets none", srv.ttftT === 8 && srv.ttftStat === "p90" && srv.tpotT === 0.05 && /^from the server/.test(srv.from), JSON.stringify(srv));
  check("the page's SLO without either", pvSLO({policy: {}}).ttftT === 1 && /^the page's default \(the policy sets none and the window measured none\)$/.test(pvSLO({policy: {}}).from),
    pvSLO({policy: {}}).from);
  const notCfg = vm.runInContext("typeof panelSLONotConfigured === \"function\" ? panelSLONotConfigured : () => undefined", ctx);
  check("the policy's SLO, not set by the viewer, is the controller's", notCfg({ttft: {seconds: 2}, tpot: {seconds: 0.05}}, false) === false);
  check("a server's or the page's objective is not the controller's", notCfg({ttft: {seconds: 2}, tpot: {seconds: 0.05, from: "server"}}, false) === true &&
    notCfg({ttft: {seconds: 2}}, false) === true && notCfg(null, false) === true);
  check("an SLO the viewer set is not the controller's", notCfg({ttft: {seconds: 2}, tpot: {seconds: 0.05}}, true) === true);
  check("a policy's objective reads as the policy's", panelSLOFrom({ttft: {seconds: 2}, tpot: {seconds: 0.05, from: "server"}}) === "TTFT the policy, TPOT the server",
    panelSLOFrom({ttft: {seconds: 2}, tpot: {seconds: 0.05, from: "server"}}));
  // The Why card's models: a model named for its family is not prefixed twice.
  const mods = pvModels({models: {ttft: {model: "rank-mixture", provisional: true}, tpot: {model: "renewal-lognormal", provisional: true}}});
  check("models: no family named twice", mods === "TTFT v2 · provisional · TPOT v2 · provisional", mods);
  check("models: classic on both", pvModels({}) === "TTFT classic · TPOT classic", pvModels({}));

  // A fleet with no prefill role: the day plan's planner count is the pods'
  // (needed.decode, no prefill), so the Needed line and the planner-vs-
  // controller card read it on the decode role alone, a lower bound kept;
  // the fleets table prices each pod count on the aggregated figures its
  // plan carries (plan.aggregated), provisional, and says a lower bound
  // where TTFT is not priced.
  const agg = JSON.parse(JSON.stringify(dayPlan));
  agg.aggregated = {role: "aggregated", provisional: true, ttft: "not priced", tpot: "the aggregated TPOT line", knee: "the line's", podLoad: ""};
  for (const b of agg.buckets) {
    if (b.needed) b.needed = {decode: b.needed.decode + (b.needed.prefill || 0), atLeast: true};
    if (b.actual) b.actual = {prefill: 0, decode: b.actual.decode + b.actual.prefill};
  }
  const aggLive = panelLive(agg, bt, {I: 900, O: 300, h: 0.2});
  const sizedAgg = aggLive.traffic.filter(r => r.planner && r.planner.decode != null);
  check("aggregated: the planner's count reaches the panel on every sized bucket", sizedAgg.length === agg.buckets.filter(b => b.needed).length && sizedAgg.length > 0,
    `${sizedAgg.length} of ${agg.buckets.filter(b => b.needed).length}`);
  check("aggregated: no prefill count is read", aggLive.traffic.every(r => !r.planner || r.planner.prefill == null));
  const pvAgg = pvPlannerVsController({traffic: [{t: 1, controller: {prefill: 0, decode: 9}, planner: {decode: 7, atLeast: true}}]}, ["decode"]);
  check("aggregated: planner vs controller on the pods, the bound kept", pvAgg === "decode: controller 9, planner ≥ 7", pvAgg);
  const aggFleets = panelGridFleets({prefill: 0, decode: 9}, {prefill: 0, decode: 9}, false, {decode: 7});
  check("aggregated: the fleets table holds the planner's pod count, no prefill", aggFleets.some(f => f.key === "0/7" && f.labels.includes(vm.runInContext("PANEL_GRID_PLANNER", ctx))) &&
    aggFleets.every(f => f.fleet.prefill === 0), JSON.stringify(aggFleets.map(f => f.key)));
  const aggPlan = {ttft: {statistic: "p90", line: {atRate: {figure: {refused: {reason: "NoPrefillReplicas"}}}}}, tpot: {statistic: "mean", atRate: {figure: {refused: {reason: "NoLine"}}}},
    limits: {fleet: {refused: {reason: "NoLine"}}},
    aggregated: {pods: 7, rate: 15, ttftAt: null, tpotAt: {value: 0.018, unit: "s", flags: ["AggregatedTPOTLine"]}, limit: {value: 16.4, unit: "r/s", binding: ["operating-point cap"]},
      flags: ["AggregatedFleet", "TTFTNotPriced"]}};
  const aggRow = panelGridRow(aggFleets.find(f => f.key === "0/7"), aggPlan, 15, {});
  check("aggregated: a pod count's row reads the aggregated limit, not the planner's refusal", aggRow.max === 16.4 && aggRow.meets, JSON.stringify({max: aggRow.max, v: aggRow.verdict}));
  check("aggregated: the row says provisional, and a lower bound with TTFT not priced", /provisional, aggregated: TTFT not priced, a lower bound/.test(aggRow.verdict), aggRow.verdict);
  check("aggregated: the row's TPOT is the aggregated line's", aggRow.tpot && aggRow.tpot.value === 0.018, JSON.stringify(aggRow.tpot));
  const short = panelGridRow(aggFleets[0], Object.assign({}, aggPlan, {aggregated: Object.assign({}, aggPlan.aggregated, {limit: {value: 12, unit: "r/s"}})}), 15, {});
  check("aggregated: a pod count short of the rate misses", !short.meets && /^misses/.test(short.verdict), short.verdict);
  // Negative control: the same plan without its aggregated block reads the
  // planner's refusal, as a P/D plan's row does.
  const noAgg = panelGridRow(aggFleets[0], Object.assign({}, aggPlan, {aggregated: undefined}), 15, {});
  check("aggregated: without the block, the planner's refusal stands", noAgg.max == null && !noAgg.meets, JSON.stringify({max: noAgg.max, v: noAgg.verdict}));
// ---- The review's findings: each section on its own, so a page without a
// function fails that section's checks, not the run. ----

// fn is a page function by name, or one that returns undefined.
const fn = (c, name) => typeof c[name] === "function" ? c[name] : () => undefined;
async function section(name, body) {
  try {
    await body();
  } catch (e) {
    failures.push(name + " threw: " + (e.stack || e).toString().split("\n").slice(0, 3).join(" | "));
  }
}

// fakeDocument is enough of a DOM for the page's drawing functions to run
// under node: every element by id, kept so a check can read what was drawn.
function fakeDocument() {
  const els = {};
  const mk = id => {
    const cls = new Set();
    return {id, innerHTML: "", textContent: "", value: "", title: "", hidden: false, disabled: false, dataset: {}, style: {}, options: [], className: "", tabIndex: 0,
      classList: {add: c => cls.add(c), remove: c => cls.delete(c), contains: c => cls.has(c),
        toggle: (c, on) => { if (on === undefined ? !cls.has(c) : on) cls.add(c); else cls.delete(c); }},
      setAttribute(k, v) { this["attr:" + k] = String(v); }, getAttribute(k) { return this["attr:" + k]; },
      querySelector: () => null, querySelectorAll: () => [], closest: () => null, insertAdjacentHTML() {}, addEventListener() {}, focus() {}};
  };
  return {els, getElementById: id => els[id] || (els[id] = mk(id)), querySelector: () => null, querySelectorAll: () => [], activeElement: null};
}

// domContext is the page's scripts loaded over a fake document, with the
// timers held (never fired unless a check runs them) and the API asked
// through ask.
function domContext(ask) {
  const timers = [];
  const doc = fakeDocument();
  const c = vm.createContext({URLSearchParams, AbortController, DOMException, console, document: doc, location: {search: "", hash: ""},
    performance: {now: () => Date.now()}, setTimeout: (f, ms) => { timers.push({f, ms}); return timers.length; }, clearTimeout: () => {},
    setInterval: () => 0, clearInterval: () => {}});
  for (const f of [scen, day, pan, view]) vm.runInContext(fs.readFileSync(f, "utf8"), c, {filename: f});
  c.__ask = ask || (async () => { throw new Error("no API in this check"); });
  vm.runInContext("api = (m, p, b, s) => __ask(m, p, b, s);", c);
  return {c, doc, timers, pv: vm.runInContext("pv", c)};
}

// A synthetic source: a live window of an hour with the router's TTFT and
// TPOT measured over its busiest hour, no policy SLO.
const measuredIn = {inputsId: "in-measured", model: "m", namespace: "ns", source: {kind: "prometheus", namespace: "ns"},
  fleet: {prefill: {replicas: 2}, decode: {replicas: 4}}, policy: {headroom: 0.85},
  measured: {from: "2026-01-05T10:00:00Z", to: "2026-01-05T11:00:00Z", rate: 3, requests: 10000,
    ttft: [{statistic: "mean", value: 0.91}, {statistic: "p90", value: 2.3831}, {statistic: "p95", value: 3.1}],
    tpot: [{statistic: "mean", value: 0.01361}, {statistic: "p90", bucket: {lo: 0.01, hi: 0.02}}, {statistic: "p95", why: "too few requests"}]}};

// 1. While the first inputs are read the page is never blank: the status
// ticks the time, says a read can take minutes, and every card waits.
await section("loading", async () => {
  const t = fn(ctx, "pvLoadingText")("prometheus", 125);
  check("loading: the status says a read can take a few minutes, and ticks m:ss", /few minutes/.test(t || "") && /2:05 elapsed/.test(t || ""), t);
  check("loading: a recording says recording", /^Reading the recording · 0:07 elapsed$/.test(fn(ctx, "pvLoadingText")("recording", 7.9) || ""));
  const d = domContext();
  check("loading: before any inputs the SLO is the page's p90 and mean, not blank", d.pv.slo && d.pv.slo.ttftStat === "p90" && d.pv.slo.tpotStat === "mean" &&
    d.pv.slo.ttftT === 1 && d.pv.slo.tpotT === 0.05, JSON.stringify(d.pv.slo));
  vm.runInContext("pvRenderSLO(); pvRenderWaiting();", d.c);
  check("loading: the TTFT statistic shows p90 while loading", /<option value="p90" selected>/.test(d.doc.els.pvttftstat.innerHTML), d.doc.els.pvttftstat.innerHTML);
  check("loading: the SLO bar is filled from the page's defaults", d.doc.els.pvttft.value === "1000" && d.doc.els.pvtpot.value === "50" &&
    /until the source loads/.test(d.doc.els.pvslonote.textContent), d.doc.els.pvslonote.textContent);
  check("loading: every card says it waits for the window", (d.doc.els.pvkpis.innerHTML.match(/waiting for the window/g) || []).length === 5, d.doc.els.pvkpis.innerHTML);
  check("loading: each traffic and latency chart waits too", (d.doc.els.pvtraffic.innerHTML.match(/waiting for the window/g) || []).length === 4 &&
    ["pvlat-ttft", "pvlat-tpot", "pvrep-prefill", "pvrep-decode", "pvgrid"].every(id => /waiting for the window/.test(d.doc.els[id].innerHTML)));
});

// The starting SLO: the policy's always; else the measured window's at
// the page's statistic, rounded up; else the page's default, with why.
await section("measured SLO seed", async () => {
  const seedUp = fn(ctx, "pvSeedUp");
  check("seed: 2.3831 s reads 2.4 s, never below it", seedUp("ttft", 2.3831) === 2.4 && seedUp("ttft", 2.4) === 2.4, seedUp("ttft", 2.3831));
  check("seed: 13.61 ms reads 14 ms", seedUp("tpot", 0.01361) === 0.014, seedUp("tpot", 0.01361));
  // A TPOT under 20 ms keeps 0.1 ms: 11.003 ms against 11 ms read "11 ms, target 11 ms" in red.
  check("panelSec: 0.1 ms under 20 ms", panelSec(0.011003) === "11.0 ms" && panelSec(0.0105) === "10.5 ms" && panelSec(0.0149) === "14.9 ms" &&
    panelSec(0.011) === "11.0 ms" && panelSec(0.025) === "25 ms" && panelSec(0.0095) === "9.50 ms", [panelSec(0.011003), panelSec(0.0105), panelSec(0.025)].join(" "));
  check("seed: a figure at the resolution is kept", seedUp("tpot", 0.0094) === 0.0094 && seedUp("ttft", 0.123) === 0.13, seedUp("tpot", 0.0094));
  const m = fn(ctx, "pvSLO")(measuredIn) || {};
  check("seed: no policy, measured: the TTFT target is the measured p90, rounded up", m.ttftStat === "p90" && m.ttftT === 2.4 && m.src && m.src.ttft === "measured", JSON.stringify(m));
  check("seed: and the TPOT target the measured mean", m.tpotStat === "mean" && m.tpotT === 0.014 && m.src.tpot === "measured", JSON.stringify(m));
  check("seed: labelled from the measured window", m.from === "from the measured window (the policy sets none)", m.from);
  const pol = fn(ctx, "pvSLO")(Object.assign({}, measuredIn, {policy: {ttft: {statistic: "p95", seconds: 5}, tpot: {statistic: "mean", seconds: 0.03}}})) || {};
  check("seed: a policy SLO wins over the measured one", pol.ttftT === 5 && pol.ttftStat === "p95" && pol.tpotT === 0.03 && pol.from === "from the policy", JSON.stringify(pol));
  const half = fn(ctx, "pvSLO")(Object.assign({}, measuredIn, {policy: {tpot: {statistic: "mean", seconds: 0.03}}})) || {};
  check("seed: objective by objective", half.ttftT === 2.4 && half.tpotT === 0.03 && /TTFT from the measured window.*TPOT from the policy/.test(half.from), half.from);
  const none = fn(ctx, "pvSLO")({policy: {}}) || {};
  check("seed: no measurement: the page's default, and the note says why", none.ttftT === 1 && none.tpotT === 0.05 && none.src && none.src.ttft === "page" &&
    (none.notes || []).some(n => /page's default, not the policy's: the policy sets none and the source has no router histogram/.test(n)), JSON.stringify(none));
  const p50 = fn(ctx, "pvMeasuredSeed")(measuredIn, "ttft", "p50") || {};
  check("seed: a statistic not measured is said so", p50.seed === null && /measures no TTFT p50/.test(p50.why), JSON.stringify(p50));
  const br = fn(ctx, "pvMeasuredSeed")(measuredIn, "tpot", "p90") || {};
  check("seed: a bracketed statistic is set just above its bucket's top edge (20 ms -> 21 ms)", br.seed === 0.021 && br.bracket && br.measured === 0.02, JSON.stringify(br));
  // An edit on the page survives new inputs and every day-plan update.
  const d = domContext();
  vm.runInContext("pvSetInputs(__in);", Object.assign(d.c, {__in: measuredIn}));
  check("seed: the page takes the measured seed", d.pv.slo.ttftT === 2.4 && /measured window/.test(d.doc.els.pvslonote.textContent), d.doc.els.pvslonote.textContent);
  vm.runInContext("pvSetSLO({ttftT: 3.5});", d.c);
  check("seed: an edit is labelled edited on the page", /edited on the page/.test(d.doc.els.pvslonote.textContent), d.doc.els.pvslonote.textContent);
  d.c.__day = JSON.parse(JSON.stringify(dayPlan));
  vm.runInContext("pvTakeDay(__day, __in); pvTakeDay(__day, __in); pvSetInputs(__in);", d.c);
  check("seed: the edit survives a day-plan refresh and new inputs", d.pv.slo.ttftT === 3.5 && d.pv.slo.tpotT === 0.014 && /edited on the page/.test(d.doc.els.pvslonote.textContent),
    JSON.stringify({ttft: d.pv.slo.ttftT, note: d.doc.els.pvslonote.textContent}));
});

// 2. The day plan's refusals are on screen with their hint and effect, and
// a target that is the page's default says it is not the policy's.
await section("refusal banner", async () => {
  const refusedDay = {refused: [{role: "prefill", term: "ttft", reason: "TargetBelowFloor", detail: "target 0.5 s at or below the TTFT floor 1.2 s",
    hint: "Raise the TTFT target above the floor in the detail.", effect: "Prefill is not sized: decode is sized alone.", buckets: 12}]};
  const items = fn(ctx, "pvBanner")(refusedDay, fn(ctx, "pvSLO")({policy: {}})) || [];
  const r = items.find(i => i.kind === "refused");
  check("banner: a refusal reads its role, buckets and reason", r && r.head === "Prefill not sized in 12 buckets (the target is below the zero-load latency)", JSON.stringify(r));
  check("banner: with its hint and its effect", r && /Raise the TTFT target/.test(r.hint) && /decode is sized alone/.test(r.effect), JSON.stringify(r));
  check("banner: the page's default SLO is said not to be the policy's", items.some(i => i.kind === "slo" && i.tone === "warn" && /page's default, not the policy's/.test(i.head)),
    JSON.stringify(items));
  check("banner: a policy SLO and no refusal say nothing", (fn(ctx, "pvBanner")({refused: []}, fn(ctx, "pvSLO")({policy: {ttft: {statistic: "p90", seconds: 2}, tpot: {statistic: "mean", seconds: 0.05}}})) || [1]).length === 0);
  const d = domContext();
  d.c.__in = measuredIn;
  d.c.__day = Object.assign(JSON.parse(JSON.stringify(dayPlan)), refusedDay);
  vm.runInContext("pvSetInputs(__in); pvTakeDay(__day, __in);", d.c);
  const b = d.doc.els.pvbanner;
  check("banner: drawn on the page, hint and effect escaped in", !b.hidden && /Raise the TTFT target above the floor/.test(b.innerHTML) && /data-banner="refused"/.test(b.innerHTML) &&
    /measured window|measured/.test(b.innerHTML), b.innerHTML.slice(0, 300));
  const x = fn(ctx, "pvBannerHTML")([{tone: "bad", kind: "refused", head: "<b>x</b>", hint: "<script>", effect: "", detail: ""}]) || "";
  check("banner: escaped", !/<script>/.test(x) && /&lt;script&gt;/.test(x), x);
});

// 3. The candidate fleets are priced at the newest day plan: the replayed
// controller's suggestion once it reached the latest bucket, not the
// provided fleet it fell back to at 0 cycles.
await section("grid rebuild", async () => {
  const doneDay = JSON.parse(JSON.stringify(repDay));
  for (const b of doneDay.buckets) if (b.actual && !b.controllerReplayed) b.controllerReplayed = {planned: {prefill: b.actual.prefill, decode: b.actual.decode + 1}, needed: {prefill: b.actual.prefill, decode: b.actual.decode + 1}};
  Object.assign(doneDay.controllerReplay, {status: "done", caughtUp: true});
  const pendDay = JSON.parse(JSON.stringify(pend));
  const lp = panelLive(pendDay, bt, {}), ld = panelLive(doneDay, bt, {});
  const key = fn(ctx, "panelGridKey");
  check("grid: a replay at 0 cycles and one done name other fleets", key(lp, true) && key(ld, true) && key(lp, true) !== key(ld, true), key(lp, true) + " vs " + key(ld, true));
  const stale = fn(ctx, "pvGridStale");
  const g = {done: true, key: key(lp, true)};
  check("grid: a done grid of the 0-cycle plan is stale once the replay is done", stale(g, ld, true, false) === true);
  check("grid: not while the replay runs, nor before the grid is done", stale(g, ld, true, true) === false && stale({key: g.key}, ld, true, false) === false);
  check("grid: not where the fleets are the same", stale({done: true, key: key(ld, true)}, ld, true, false) === false);
  const asks = [];
  const ask = async (m, path, body) => {
    asks.push(path);
    if (path === "v1/dayplan") return pendDay;
    if (path === "v1/backtest") return bt;
    return {ttft: {statistic: "p90", line: {atRate: {figure: {value: 0.5}}}}, tpot: {statistic: "mean", atRate: {figure: {value: 0.02}}}, limits: {fleet: {value: 99}}};
  };
  const last = ld.traffic.filter(r => r.lambda > 0 && r.provided).pop();
  const run = async dayNow => {
    let grid = null;
    await fn(ctx, "panelReadLive")({ask, dayReq: {}, btReq: {}, planBase: {}, hasPrefill: true, win: {}, ctx: {}, clip: null, current: () => true,
      day: () => {}, bt: () => {}, grid: x => { grid = x; }, dayNow});
    return grid;
  };
  const withNow = await run(() => doneDay);
  const sug = withNow && withNow.rows.find(r => r.cand.labels.includes("suggested"));
  check("grid: priced at the newest day plan, its suggested row the replayed controller's", sug && sug.cand.fleet.decode === last.planned.decode &&
    !sug.cand.labels.includes("provided") && withNow.done, JSON.stringify(sug && sug.cand));
  const without = await run(undefined);
  check("grid: (control) at the first plan the suggested row is the provided fleet", without && without.rows[0].cand.labels.join(",") === "provided,suggested",
    JSON.stringify(without && without.rows[0].cand));
});

// 4. The models line names the model that prices: classic where the
// experimental one abstained.
await section("models line", async () => {
  const abst = {models: {ttft: {model: "", reason: "classic: v2nl-line abstained"}, tpot: {model: ""}}, ttftModel: {model: "rank-mixture-nl-line", abstained: "the window is short"}};
  check("models: an abstained v2nl-line reads classic", pvModels(abst) === "TTFT classic · TPOT classic", pvModels(abst));
  check("models: abstained with no selection reads classic", pvModels({ttftModel: {model: "rank-mixture-nl-line", abstained: "short"}}) === "TTFT classic · TPOT classic",
    pvModels({ttftModel: {model: "rank-mixture-nl-line", abstained: "short"}}));
  check("models: fitted and not abstained names it", pvModels({ttftModel: {model: "rank-mixture-nl-line"}}) === "TTFT v2nl-line · TPOT classic",
    pvModels({ttftModel: {model: "rank-mixture-nl-line"}}));
});

// 6. The latency chart's scale follows the measured values and the target,
// not a wide band or a prediction far over them; what is over the scale is
// marked off scale, never drawn as a flat line along the top edge.
await section("latency scale", async () => {
  const lat = JSON.parse(JSON.stringify(live));
  lat.latency = lat.latency.map((r, i) => Object.assign({}, r, {excluded: "", ttft: {p90: {measured: 0.8 + 0.01 * i,
    predicted: {value: i === 3 ? 40 : 1.2, estimate: {value: i === 3 ? 40 : 1.2, source: "model", band: {spread: 9, calibration: "pooled"}}}}}}));
  const pvLat = fn(ctx, "pvLatChart");
  const st = panelLineState(panelChoosePreset("all"));
  const c = pvLat(lat, "ttft", {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05}, {}, null, st, {}) || {};
  const maxMeasured = Math.max(...lat.latency.map(r => r.ttft.p90.measured));
  check("scale: capped near the measured and the target, not the 40 s prediction or the band", c.yMax > 0 && c.yMax <= Math.max(maxMeasured * 1.5, 3) * 1.5, c.yMax);
  check("scale: the target and the measured line stay on it", c.yMax >= 1.25 && c.yMax >= maxMeasured, c.yMax);
  check("scale: the 40 s point is marked off scale", c.offScale >= 1 && /data-offscale="ttft-check"/.test(c.markup || "") && /40\.00 s, off this scale/.test(c.markup || ""),
    JSON.stringify({off: c.offScale}));
  const yTop = 20;
  const pathOf = key => ((c.markup || "").match(new RegExp(`data-series="ttft-${key}" d="([^"]*)"`)) || [])[1] || "";
  const flat = [...pathOf("check").matchAll(/[ML][0-9.]+,([0-9.]+)/g)].filter(m => Math.abs(+m[1] - yTop) < 0.05).length;
  check("scale: no point of a line is drawn on the top edge", flat === 0, pathOf("check").slice(0, 200));
  const plain = pvLat(live, "ttft", {ttftStat: "p90", ttftT: 0.5, tpotStat: "mean", tpotT: 0.05}, {}, null, st, {}) || {};
  check("scale: a window within the scale marks nothing", plain.offScale === 0, plain.offScale);
  // PAGE-AUDIT-9q dev 6: a judged step with no measured p90 is not "has
  // not judged a step", beside the check's figure at it.
  const unm = JSON.parse(JSON.stringify(lat));
  unm.latency.forEach(r => { r.ttft.p90.measured = null; });
  const u = pvLat(unm, "ttft", {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05}, {}, null, st, {}) || {};
  check("dev 6: a judged step with no measured figure is not said to be no judged step", u.now && !/has not judged a step/.test(u.verdict || "") &&
    /measured no p90 at the check's last judged step/.test(u.verdict || ""), u.verdict);
});

// 7. The "now" figure at Serving is the plan at the running count (POST
// /v1/plan, the fit of Planned and Needed), never the check of the planner,
// which is fitted on part of the window: the card read the backtest's 1.2 s
// as "predicted" beside lines at Planned and Needed priced on another fit.
await section("latency card", async () => {
  const one = {traffic: [{t: 0, lambda: 2, samples: 20, provided: {prefill: 1, decode: 2}, running: {prefill: 1, decode: 2}, suggested: {prefill: 1, decode: 2}}],
    latency: [{t: 0, excluded: "", ttft: {p90: {measured: 0.8, predicted: {value: 1.2}}}, tpot: {mean: {measured: 0.011, predicted: {value: 0.02}}}}]};
  const slo = {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05};
  const fig = {ttft: {value: 0.7, unit: "s"}, tpot: {value: 0.0105, unit: "s"}};
  const at = {0: {running: fig, atMeasured: fig}};
  const cards = pvKpis(one, slo, {}, null, true, at);
  const t = cards.find(x => /^TTFT/.test(x.label)) || {}, p = cards.find(x => /^TPOT/.test(x.label)) || {};
  check("card: labelled measured", /TTFT p90 · measured/.test(t.label || ""), t.label);
  check("card: the TTFT prediction is the plan at Serving, not the check", /predicted at Serving/.test(t.noteHTML || "") && /<b>700 ms<\/b>/.test(t.noteHTML || "") &&
    !/1\.2/.test(t.noteHTML || ""), t.noteHTML);
  check("card: the TPOT prediction is the plan at Serving, not the check", /predicted at Serving/.test(p.noteHTML || "") && /<b>10\.5 ms<\/b>/.test(p.noteHTML || "") &&
    !/<b>20 ms<\/b>/.test(p.noteHTML || ""), p.noteHTML);
  check("card: never names the check as the prediction", !/check/.test((t.noteHTML || "") + (p.noteHTML || "")), (t.noteHTML || "") + " | " + (p.noteHTML || ""));
  const pending = pvKpis(one, slo, {}, null, true, {});
  const tp = pending.find(x => /^TTFT/.test(x.label)) || {};
  check("card: while the plan at Serving is priced, it says so and shows no check figure", /pricing the plan at the running count/.test(tp.noteHTML || "") &&
    !/1\.2/.test(tp.noteHTML || ""), tp.noteHTML);
  const now = fn(ctx, "panelPredictedNow")(one, at, "tpot", {}, "mean");
  check("now: panelPredictedNow reads the live point's plan at Running", !!now && now.t === 0 && now.prov && now.prov.value === 0.0105, JSON.stringify(now));
});

// 7b. "Check the model" sets the line at Running beside what was measured,
// so it is priced at the bucket's measured mean: priced at the rate the day
// plan sized the bucket for (the P95-modulated sizedRate), it compared the
// measurement with a prediction at another load.
await section("check the model prices at the measured rate", async () => {
  const day = {step: 300, buckets: [{start: "2026-12-12T16:20:00Z", samples: 20, requests: 1800, rate: {mean: 6.0222}, sizedFor: "p95-modulation", sizedRate: 6.8384,
    status: "sized", shape: {source: "bucket", promptTokens: 97335, outputTokens: 887, prefixHitRate: 0.91}, needed: {prefill: 4, decode: 3}, actual: {prefill: 5, decode: 10}}]};
  const lv = panelLive(day, {steps: []}, {I: 97335, O: 887, h: 0.91});
  const jobs = panelAtCountJobs(lv, true);
  const of = which => jobs.filter(j => j.uses.some(u => u.which === which)).map(j => [j.rate, j.rateFrom]);
  // The counts share the rate the day plan sized the bucket for, in every
  // preset; the figure beside what was measured is its own job at the mean.
  check("rate: Running at the sized rate, as Planned and Needed", JSON.stringify(of("running")) === JSON.stringify([[6.8384, "sized"]]), JSON.stringify(of("running")));
  check("rate: Planned (here the planner's Needed) at the sized rate", JSON.stringify(of("planned")) === JSON.stringify([[6.8384, "sized"]]), JSON.stringify(of("planned")));
  check("rate: the figure at Serving at the measured load is the running fleet at the mean", JSON.stringify(of("atMeasured")) === JSON.stringify([[6.0222, "mean"]]) &&
    jobs.filter(j => j.uses.some(u => u.which === "atMeasured")).every(j => j.fleet.prefill === 5 && j.fleet.decode === 10), JSON.stringify(of("atMeasured")));
  const t = lv.traffic[0].t;
  const at = {[t]: {running: {ttft: {value: 0.75}, tpot: {value: 0.0112}, rate: 6.8384, rateFrom: "sized", mean: 6.0222},
    atMeasured: {ttft: {value: 0.7}, tpot: {value: 0.0105}, rate: 6.0222, rateFrom: "mean", mean: 6.0222}}};
  const cards = pvKpis(Object.assign({}, lv, {latency: [{t, excluded: "", ttft: {p90: {measured: 0.8, predicted: {value: 1.2}}}, tpot: {}}]}),
    {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05}, {}, null, true, at);
  const tc = cards.find(x => /^TTFT/.test(x.label)) || {};
  check("rate: the card's figure beside Measured names the measured rate", /predicted at Serving at the measured 6\.02 r\/s <span[^>]*><b>700 ms<\/b>/.test(tc.noteHTML || ""), tc.noteHTML);
  check("rate: and the count comparison's figure names the sized rate", /at Serving at the sized 6\.84 r\/s, as Planned and Needed are priced: <span[^>]*><b>750 ms<\/b>/.test(tc.noteHTML || ""), tc.noteHTML);
  for (const k of Object.keys(PANEL_PRESETS)) {
    const st = panelLineState(panelChoosePreset(k));
    check("rate: " + k + " draws the figure at the measured load", st.atMeasured === "on", JSON.stringify(st));
  }
  const lines = panelLatLines(lv, "tpot", "mean", panelLineState(panelChoosePreset("act")), at);
  const line = key => ((lines.find(l => l.key === key) || {}).pts || []).map(q => q[1]);
  check("rate: the measured-load line and the line at Serving are drawn apart", line("atMeasured")[0] === 0.0105 && line("atRunning")[0] === 0.0112,
    JSON.stringify({m: line("atMeasured"), r: line("atRunning")}));
});

// 7c. The count invariant: at one rate, more pods never read a higher
// latency, so the lines at Serving, Planned and Needed follow their counts.
// 804c75477 priced Serving at the measured mean and Planned and Needed at
// the sized rate, so a Needed above Serving could read slower than Serving.
// Over the day plan goldens, a bucket built to show it, and the grid: the
// plan stub is monotone (TTFT rate/prefill, TPOT rate/decode), so any
// inversion is the panel's pricing, not the model's.
await section("count invariant: more pods never read slower", async () => {
  const stub = async (m, path, body) => {
    const rate = body.traffic.classes.critical.rate, f = body.fleet;
    return {ttft: {line: {atRate: {figure: {value: rate / (f.prefill || 1)}}}}, tpot: {atRate: {figure: {value: rate / f.decode}}}};
  };
  const built = {step: 300, buckets: [{start: "2026-12-12T16:20:00Z", samples: 20, requests: 1800, rate: {mean: 6.0}, sizedFor: "p95-modulation", sizedRate: 7.0,
    status: "sized", shape: {source: "bucket", promptTokens: 97335, outputTokens: 887, prefixHitRate: 0.91}, needed: {prefill: 5, decode: 11}, actual: {prefill: 5, decode: 10}}]};
  const golden = name => JSON.parse(fs.readFileSync("cmd/capacity-planner/testdata/" + name, "utf8"));
  const days = [["built", built], ["ols-sweep", dayPlan], ["staircase-b-on", golden("day-plan-staircase-b-on-json.golden")],
    ["staircase-b-on-v2", golden("day-plan-staircase-b-on-v2-json.golden")]];
  const ge = (a, b) => a && b && (a.prefill || 0) >= (b.prefill || 0) && a.decode >= b.decode;
  for (const [name, day] of days) {
    const lv = panelLive(day, {steps: []}, {I: 1000, O: 300, h: 0.5});
    const hasPrefill = lv.traffic.some(r => r.running && r.running.prefill > 0);
    const jobs = panelAtCountJobs(lv, hasPrefill);
    const at = await panelAtCountRead({jobs, base: {}, width: 4, current: () => true, ask: stub});
    let pairs = 0;
    const bad = [];
    const sameRate = [];
    for (const r of lv.traffic) {
      const figs = at[r.t];
      if (!figs) continue;
      const counted = ["running", "planned", "needed"].filter(w => figs[w] && r[w]);
      if (new Set(counted.map(w => figs[w].rate)).size > 1) sameRate.push([r.t, counted.map(w => [w, figs[w].rate])]);
      for (const a of counted) {
        for (const b of counted) {
          if (a === b || !ge(r[a], r[b])) continue;
          pairs++;
          for (const kind of ["ttft", "tpot"]) {
            const va = fn(ctx, "panelFigValue")(figs[a][kind]), vb = fn(ctx, "panelFigValue")(figs[b][kind]);
            if (va != null && vb != null && va > vb + 1e-12) bad.push([r.t, kind, a, JSON.stringify(r[a]), va, b, JSON.stringify(r[b]), vb]);
          }
        }
      }
    }
    check("invariant " + name + ": Running, Planned and Needed share one rate at every bucket", sameRate.length === 0, JSON.stringify(sameRate.slice(0, 2)));
    check("invariant " + name + ": a fleet with no fewer pods never reads slower (" + pairs + " pairs)", bad.length === 0, JSON.stringify(bad.slice(0, 2)));
    if (name === "built") check("invariant built: the bucket compares Needed above Serving", pairs > 0, pairs);
    // The What-if grid at the live point is priced at the rate the lines at
    // the counts are, so its row at the provided fleet is the line at Serving.
    const asked = [];
    await fn(ctx, "panelReadGrid")({ask: async (m, path, body) => { asked.push(body); return stub(m, path, body); },
      planBase: {inputsId: "x"}, hasPrefill, ctx: {}, current: () => true, grid: () => {}}, lv);
    const last = fn(ctx, "panelGridLast")(lv);
    const runJob = last ? jobs.find(j => j.uses.some(u => u.t === last.t && u.which === "running")) : null;
    const gridRates = [...new Set(asked.map(x => x.traffic.classes.critical.rate))];
    check("invariant " + name + ": the grid prices every fleet at one rate, the rate of the line at Serving", !last || (gridRates.length === 1 && runJob && gridRates[0] === runJob.rate),
      JSON.stringify({grid: gridRates, running: runJob && runJob.rate}));
  }
});

// 10b. One fit for every count. The check of the planner (the backtest,
// fitted on part of the window) reads 1 s here, the plan 0.1 s / decode:
// the line at Running must be the plan's, so where Planned is below
// Running the prediction at Planned is never under the one at Running.
await section("same fit at every count", async () => {
  const fewer = JSON.parse(JSON.stringify(ctl));
  for (const b of fewer.buckets) {
    if (!b.controller || !b.actual) continue;
    b.controller.planned = {prefill: b.actual.prefill, decode: b.actual.decode};
    b.actual = {prefill: b.actual.prefill, decode: b.actual.decode + 3};
  }
  const slowBt = JSON.parse(JSON.stringify(bt));
  for (const s of slowBt.steps || []) for (const p of s.tpot || []) p.predicted = {value: 1};
  const lv = panelLive(fewer, slowBt, {I: 900, O: 300, h: 0.2});
  const js = panelAtCountJobs(lv, true);
  const at = await panelAtCountRead({jobs: js, base: {}, width: 4, current: () => true,
    ask: async (m, path, body) => ({ttft: {line: {atRate: {figure: {value: 0.5}}}}, tpot: {atRate: {figure: {value: 0.1 / body.fleet.decode}}}})});
  const st = panelLineState(panelChoosePreset("all"));
  const lines = panelLatLines(lv, "tpot", "mean", st, at);
  const pts = key => new Map(((lines.find(l => l.key === key) || {}).pts || []).filter(q => q[1] != null).map(q => [q[0], q[1]]));
  const run = pts("atRunning"), plan = pts("atPlanned");
  const below = lv.traffic.filter(r => r.planned && r.running && r.planned.decode < r.running.decode && r.lambda > 0);
  check("same fit: some bucket has Planned below Running", below.length > 0, below.length);
  check("same fit: at Running is drawn at each such bucket", below.every(r => run.has(r.t)), JSON.stringify([...run].slice(0, 3)));
  check("same fit: at Running is the plan at the running count", below.every(r => run.get(r.t) === 0.1 / r.running.decode),
    JSON.stringify(below.slice(0, 2).map(r => [r.running.decode, run.get(r.t)])));
  check("same fit: fewer pods never predict a lower TPOT", below.every(r => plan.has(r.t) && run.has(r.t) && plan.get(r.t) >= run.get(r.t)),
    JSON.stringify(below.slice(0, 2).map(r => [r.planned.decode, plan.get(r.t), r.running.decode, run.get(r.t)])));
  check("same fit: the check stays its own line, at the backtest's value", [...pts("check").values()].every(v => v === 1) && pts("check").size > 0,
    pts("check").size);
});

// 10c. A bucket priced as the day plan prices it. The day plan sizes each
// bucket at the rate it was sized for (sizedRate), at its own shape, held
// to what it measured there; the lines at Running, Planned and Needed, the
// candidate grid, the Headroom card and the What-if start priced it at the
// bucket's mean, at stated lengths netted by the decode rows' hit, and held
// to none of it. On a live window the day plan said Needed 4/3 carried 7.84
// r/s at 16:20, sized for 6.84; the plan of 4/3 at the mean 6.02 and the
// stated lengths said 0.72. Each now asks the bucket itself ({bucket:
// start}) at the sized rate, and says the rate.
await section("a bucket priced as the day plan prices it", async () => {
  const b = (start, mean, sized, needed, actual, I, O, h) => ({start, samples: 20, requests: 1800, rate: {mean}, sizedFor: "p95-modulation", sizedRate: sized,
    status: "sized", shape: {source: "bucket", promptTokens: I, outputTokens: O, prefixHitRate: h}, needed, actual, limit: {value: 7.84}, hadLimit: {value: 6.51}});
  const day = {step: 300, buckets: [
    b("2026-12-12T16:15:00Z", 6.289, 6.628, {prefill: 4, decode: 16}, {prefill: 4, decode: 10}, 99038.6, 937.3, 0.9374),
    b("2026-12-12T16:20:00Z", 6.0222, 6.8384, {prefill: 4, decode: 3}, {prefill: 5, decode: 10}, 97335.16, 886.61, 0.9139)]};
  const lv = panelLive(day, {steps: []}, {I: 112998, O: 900, h: 0.946});
  const js = panelAtCountJobs(lv, true);
  const bodies = [];
  const at = await panelAtCountRead({jobs: js, base: {inputsId: "x"}, width: 2, current: () => true,
    ask: async (m, path, body) => { bodies.push(body); return {ttft: {line: {atRate: {figure: {value: 1}}}}, tpot: {atRate: {figure: {value: 0.01}}}}; }});
  const at1620 = bodies.filter(x => x.traffic.mix && x.traffic.mix.bucket === "2026-12-12T16:20:00Z");
  check("bucket: every at-count plan asks the day plan's bucket, no stated length or hit beside it", bodies.length === js.length && bodies.length > 0 &&
    bodies.every(x => x.traffic.mix && x.traffic.mix.bucket && Object.keys(x.traffic.mix).length === 1), JSON.stringify(bodies.map(x => x.traffic.mix)));
  // Running and Needed at the one rate the day plan sized the bucket for;
  // the running fleet once more at the measured mean, for the figure beside
  // what was measured.
  check("bucket: 16:20 is priced at Running and Needed, and at Serving at the measured load", at1620.length === 3 && at1620.some(x => x.fleet.prefill === 4 && x.fleet.decode === 3),
    JSON.stringify(at1620.map(x => x.fleet)));
  const rates = at1620.map(x => [x.fleet.prefill + "/" + x.fleet.decode, x.traffic.classes.critical.rate]);
  check("bucket: Running and Needed at the sized rate, the measured-load figure at the mean",
    rates.filter(r => r[1] === 6.8384).map(r => r[0]).sort().join(",") === "4/3,5/10" && rates.filter(r => r[1] === 6.0222).map(r => r[0]).join(",") === "5/10",
    JSON.stringify(rates));
  const t1620 = Date.parse("2026-12-12T16:20:00Z") / 1000;
  // No controller here: Planned is the planner's, Needed with it.
  const fig = at[t1620] && at[t1620].planned;
  check("bucket: each figure carries the rate it was priced at", fig && fig.rate === 6.8384 && fig.rateFrom === "sized", JSON.stringify(fig));
  const tip = panelTooltip(lv, t1620, {chart: "lat", kind: "tpot", stat: "mean", at, state: panelLineState(panelChoosePreset("all")), target: 0.011});
  const said = (tip.notes || []).join(" | ");
  check("bucket: the tooltip says the rate and which it is", /priced at 6\.84 r\/s, the rate the day plan sized the bucket for; measured mean 6\.02 r\/s/.test(said), said);

  // The candidate grid and the Headroom card: the live point's bucket at
  // its sized rate.
  const asked = [];
  let grid = null;
  await fn(ctx, "panelReadGrid")({ask: async (m, path, body) => { asked.push(body); return {ttft: {statistic: "p90", line: {atRate: {figure: {value: 1}}}},
    tpot: {statistic: "mean", atRate: {figure: {value: 0.01}}}, limits: {fleet: {value: 7.84}}}; },
  planBase: {inputsId: "x"}, hasPrefill: true, ctx: {}, current: () => true, grid: g => { grid = g; }}, lv);
  check("bucket: the grid asks the live point's bucket at its sized rate", asked.length > 0 &&
    asked.every(x => x.traffic.mix && x.traffic.mix.bucket === "2026-12-12T16:20:00Z" && x.traffic.classes.critical.rate === 6.8384),
    JSON.stringify(asked.map(x => [x.traffic.mix, x.traffic.classes.critical.rate])));
  check("bucket: the grid says the rate it priced at", grid && grid.rate === 6.8384 && grid.rateFrom === "sized", grid && JSON.stringify({rate: grid.rate, from: grid.rateFrom}));
  const cards = pvKpis(lv, {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.011}, {}, grid, true) || [];
  const head = cards.find(c => c.label === "Headroom") || {};
  check("bucket: Headroom is over the sized rate, and says so", head.value === "+15" && /over 6\.84 r\/s, the rate the day plan sized the bucket for/.test(head.note || ""),
    JSON.stringify(head));

  // What-if starts at the bucket: the bucket itself, not the output
  // length alone beside the window's prompt and hit.
  const wiIn = {inputsId: "x", fleet: {prefill: {replicas: 5}, decode: {replicas: 10}},
    observed: {promptTokens: {value: 112998}, prefixHitRate: {value: 0.946}, outputTokens: {value: 900}}};
  const wi = pvWiStart(lv, wiIn);
  const mix0 = pvWiMix(wi, wiIn);
  check("bucket: What-if sends the start bucket from the start", mix0 && mix0.bucket === "2026-12-12T16:20:00Z" && Object.keys(mix0).length === 1, JSON.stringify(mix0));
  // REVIEW-9r M1/M2: the What-if starts at the rate the Live grid prices
  // the bucket's fleets at, so one fleet reads one figure on both tabs.
  check("M1: What-if starts at the rate the grid priced (sized), not the mean", wi.v.lambda === 6.8384 && wi.live.lambda === 6.8384 && wi.v.lambda === grid.rate,
    JSON.stringify({wi: wi.v.lambda, grid: grid.rate}));
  const moved = Object.assign({}, wi, {v: Object.assign({}, wi.v, {O: wi.v.O * 2})});
  const mix1 = pvWiMix(moved, wiIn);
  // A slider move keeps the bucket, so what it measured still holds: the
  // move states its length beside the bucket, never in its place.
  check("bucket: a moved length is stated beside the bucket, which stays", mix1 && mix1.bucket === "2026-12-12T16:20:00Z" &&
    mix1.outputTokens === Math.round(wi.v.O * 2) && mix1.promptTokens == null && mix1.prefixHitRate == null, JSON.stringify(mix1));
  const movedH = Object.assign({}, wi, {v: Object.assign({}, wi.v, {h: 0.5}), touched: {h: true}});
  const mixH = pvWiMix(movedH, wiIn);
  check("bucket: a moved hit keeps the bucket and sends the prompt it nets", mixH && mixH.bucket === "2026-12-12T16:20:00Z" &&
    mixH.prefixHitRate === 0.5 && mixH.promptTokens === Math.round(wi.v.I) && mixH.outputTokens == null, JSON.stringify(mixH));
  const movedRate = Object.assign({}, wi, {v: Object.assign({}, wi.v, {lambda: wi.v.lambda * 3})}, {fleet: {prefill: 9, decode: 20}});
  const mixR = pvWiMix(movedRate, wiIn);
  check("bucket: a moved rate or fleet sends the bucket alone", mixR && mixR.bucket === "2026-12-12T16:20:00Z" && Object.keys(mixR).length === 1, JSON.stringify(mixR));
  const wiHour = pvWiStart(Object.assign({}, lv, {step: 3600}), wiIn);
  const mixHour = pvWiMix(Object.assign({}, wiHour, {v: Object.assign({}, wiHour.v, {O: wiHour.v.O * 2})}), wiIn);
  check("bucket: What-if names the day plan's step beside its bucket", mixHour && mixHour.step === "3600s" && mixHour.bucket === "2026-12-12T16:20:00Z", JSON.stringify(mixHour));

  // The planner tab's day plan runs at the step picked (#daystep): its
  // bucket is the day plan's at that step, so the step goes beside it. Sent
  // alone, the server read the 5m bucket starting there: a 1h plan priced
  // its first five minutes, a 1m plan's 16:21 matched no bucket.
  const hourly = panelLive(Object.assign({}, day, {step: 3600, buckets: [b("2026-12-12T16:00:00Z", 6.0222, 6.8384, {prefill: 4, decode: 3},
    {prefill: 5, decode: 10}, 97335.16, 886.61, 0.9139)]}), {steps: []}, {I: 112998, O: 900, h: 0.946});
  const hj = panelAtCountJobs(hourly, true);
  check("bucket step: an hourly day plan's at-count plans send the hour", hj.length > 0 &&
    hj.every(j => j.mix.bucket === "2026-12-12T16:00:00Z" && j.mix.step === "3600s"), JSON.stringify(hj.map(j => j.mix)));
  const hAsked = [];
  await fn(ctx, "panelReadGrid")({ask: async (m, path, body) => { hAsked.push(body); return {ttft: {statistic: "p90", line: {atRate: {figure: {value: 1}}}},
    tpot: {statistic: "mean", atRate: {figure: {value: 0.01}}}, limits: {fleet: {value: 7.84}}}; },
  planBase: {inputsId: "x"}, hasPrefill: true, ctx: {}, current: () => true, grid: () => {}}, hourly);
  check("bucket step: the grid of an hourly day plan sends the hour", hAsked.length > 0 &&
    hAsked.every(x => x.traffic.mix.bucket === "2026-12-12T16:00:00Z" && x.traffic.mix.step === "3600s"), JSON.stringify(hAsked.map(x => x.traffic.mix)));
  check("bucket step: a 5m day plan sends the bucket alone", js.every(j => !("step" in j.mix)), JSON.stringify(js.map(j => j.mix)));

  // The planner tab's base states lengths (planRequest's traffic.mix):
  // the grid let them overwrite the bucket, where the lines at Running,
  // Planned and Needed send the bucket alone.
  const stated = {inputsId: "x", traffic: {mix: {promptTokens: 8000, outputTokens: 300}}};
  const sAsked = [];
  await fn(ctx, "panelReadGrid")({ask: async (m, path, body) => { sAsked.push(body); return {ttft: {statistic: "p90", line: {atRate: {figure: {value: 1}}}},
    tpot: {statistic: "mean", atRate: {figure: {value: 0.01}}}, limits: {fleet: {value: 7.84}}}; },
  planBase: stated, hasPrefill: true, ctx: {}, current: () => true, grid: () => {}}, lv);
  const atCount = fn(ctx, "panelAtCountRequest")(stated, js.find(j => j.mix.bucket === "2026-12-12T16:20:00Z"));
  check("bucket mix: the grid sends the bucket alone over a base's stated lengths, as the at-count plans do", sAsked.length > 0 &&
    sAsked.every(x => JSON.stringify(x.traffic.mix) === JSON.stringify(atCount.traffic.mix) && x.traffic.mix.bucket && !x.traffic.mix.promptTokens),
    JSON.stringify([sAsked.map(x => x.traffic.mix)[0], atCount.traffic.mix]));
  check("bucket mix: the base's stated lengths are not changed", stated.traffic.mix.promptTokens === 8000 && !stated.traffic.mix.bucket, JSON.stringify(stated));
});

// 10d. A figure the fallback priced is marked a fallback even where the
// figure carries the value. A live backtest's TTFT p90 at 16:55 read
// 2.8087 s, its value equal to its estimate, whose source was the TTFT
// fallback (the TTFT model refused, NoPrefillCapacity): it rendered with
// no fallback mark, as the model's own figure.
await section("a fallback's figure is marked", async () => {
  const live = {value: 2.8087, estimate: {value: 2.8087, source: "ttft-fallback", modelRefused: "NoPrefillCapacity",
    reason: "fallback: the TTFT model refused (NoPrefillCapacity)", band: {spread: 0.57, calibration: "class"}}};
  const p = panelProvenance(live, "ttft", {});
  check("fallback: a TTFT the fallback priced is marked, value and all", p.fallback === true && p.value === 2.8087, JSON.stringify(p));
  const t = panelFigureText(p);
  check("fallback: its chip says so, in words", /fallback/.test(t.chip) && /≈/.test(t.value || "") && /refused/.test(t.note || ""), JSON.stringify(t));
  for (const source of ["decode-fallback-line", "decode-class-prior"]) {
    const d = panelProvenance({value: 0.0118, estimate: {value: 0.0118, source, band: {spread: 0.39}}}, "tpot", {});
    check("fallback: a decode figure on " + source + " is marked", d.fallback === true, JSON.stringify(d));
  }
  const b = panelProvenance({value: 3.1, estimate: {value: 3.1, bound: "atLeast", source: "ttft-fallback", band: {lo: 3.1}}}, "ttft", {});
  check("fallback: a fallback's bound is marked too", b.fallback === true, JSON.stringify(b));
  const m = panelProvenance({value: 1.2, estimate: {value: 1.2, source: "model", band: {spread: 0.2}}}, "ttft", {});
  check("fallback: the model's own figure is not", !m.fallback, JSON.stringify(m));
});

// 10e. The capacity table's prefix hit is the decode rows' observed hit
// (0.946 on a live window). On a P/D fleet that hit is reported, not
// priced: the prefill pods' computed tokens price the prompt. It was
// labelled "Prefix hit (priced)".
await section("the prefix hit is not called priced", async () => {
  const cap = fn(ctx, "pvCapacity");
  const slo = {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.011};
  const obs = {prefixHitRate: {value: 0.946}};
  const pd = (cap(null, null, slo, {fleet: {prefill: {replicas: 5}, decode: {replicas: 10}}, observed: obs}) || []).find(r => /^Prefix hit/.test(r.what)) || {};
  check("hit: on P/D it is the decode rows', reported and not priced", pd.what === "Prefix hit (decode rows; reported, not priced)" && pd.per === "0.95", JSON.stringify(pd));
  const agg = (cap(null, null, slo, {fleet: {decode: {replicas: 4}}, observed: obs}) || []).find(r => /^Prefix hit/.test(r.what)) || {};
  check("hit: never labelled priced", !/priced\)$/.test(agg.what || "x (priced)") && !/\(priced\)/.test(pd.what || "(priced)"), (agg.what || "") + " | " + (pd.what || ""));
});

// 11. The latency at Planned and at Needed: a job asked once, however many
// day plans ask it, and the plans of a superseded SLO cut off on the wire.
await section("at-count reads", async () => {
  const seen = [];
  let asked2 = 0;
  const ask = async (m, path, body, signal) => { asked2++; seen.push(signal); return {ttft: {line: {atRate: {figure: {value: 0.4}}}}, tpot: {atRate: {figure: {value: 0.02}}}}; };
  const cache = new Map();
  const js = jobs.slice(0, 3);
  const sig = typeof AbortController === "function" ? new AbortController().signal : undefined;
  await panelAtCountRead({ask, base: {}, jobs: js, width: 2, current: () => true, cache, signal: sig});
  const first = asked2;
  const again = await panelAtCountRead({ask, base: {}, jobs: jobs.slice(0, 4), width: 2, current: () => true, cache, signal: sig});
  check("at-count: a second reading posts only the job it adds", first === js.length && asked2 === Math.min(4, jobs.length), `${first} then ${asked2}`);
  check("at-count: and still gives every bucket its figure", again && Object.keys(again).length > 0);
  check("at-count: each ask carries the reading's signal", seen.length > 0 && seen.every(s => s === sig));
  // Two readings at once share the plan on the wire.
  let n3 = 0, release;
  const gate = new Promise(r => { release = r; });
  const slow = async () => { n3++; await gate; return {ttft: {line: {atRate: {figure: {value: 0.3}}}}}; };
  const c3 = new Map();
  const a = panelAtCountRead({ask: slow, base: {}, jobs: js, width: 4, current: () => true, cache: c3});
  const b = panelAtCountRead({ask: slow, base: {}, jobs: js, width: 4, current: () => true, cache: c3});
  await new Promise(r => setTimeout(r, 0));
  release();
  await Promise.all([a, b]);
  check("at-count: a reading that overtakes one in flight posts nothing again", n3 === js.length, n3);
  // On the page: a new SLO aborts the plans on the wire of the old one.
  const d = domContext(async (m, path, body, signal) => new Promise(() => {}));
  d.c.__in = {inputsId: "x", fleet: {prefill: {replicas: 1}, decode: {replicas: 1}}, policy: {}};
  d.c.__day = JSON.parse(JSON.stringify(ctl));
  vm.runInContext("pv.inputs = __in; pv.day = __day; pvReadAtCounts();", d.c);
  const old = d.pv.atCache && d.pv.atCache.signal;
  vm.runInContext("pv.slo.ttftT = 7; pvReadAtCounts();", d.c);
  check("at-count: a new SLO cuts the old SLO's plans off on the wire", old && old.aborted === true && d.pv.atCache.signal && !d.pv.atCache.signal.aborted);
});

// 13. The first replay over a window says it is replaying the controller,
// not re-pricing at a new SLO; an SLO change says re-pricing.
await section("replaying, not re-pricing", async () => {
  const cls = fn(ctx, "pvPendingClass");
  check("pending: the first replay reads replaying", cls(true, false) === "replaying" && cls(true, true) === "repricing" && cls(false, true) === "");
  const first = Object.assign(panelLive(pend, bt, {}), {firstReplay: true});
  const n = panelControllerReplicasNote(first);
  check("pending: the note says replaying the controller, not re-pricing", /^Replaying the controller over the recording from its first cycle, 0 cycles so far/.test(n) && !/Re-pricing/.test(n), n);
  const css = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.css"), "utf8");
  check("pending: the chart's heading says replaying the controller", /\.replaying h2::after \{ content: " · replaying the controller…"/.test(css));
});

// 14. The caveats the figures rest on are on the page, in a strip under
// the title: the unvalidated model, the self-check, the engines' defaults,
// a replay with no KEDA bounds, and every input assumed.
await section("caveats strip", async () => {
  const inputs = {selfCheck: {status: "weak", line: "Self-check: tested on the last 30 min"}, assumed: ["Poisson arrivals"],
    fleet: {decode: {engine: {summary: "vLLM release unknown", stepBudgetSource: "default", gpuMemoryUtilizationSource: "flag", blockSizeSource: "default"}}}};
  const dayC = {banner: "TTFT model UNVALIDATED. Not a bound.", controllerReplay: {detail: "it ran with no ScaledObject floor or ceiling at 4 of the 4 cycles replayed"}};
  const list = fn(ctx, "pvCaveats")(inputs, dayC) || [];
  const kinds = list.map(c => c.kind).join(",");
  check("caveats: the banner, the self-check, the engine, KEDA and the assumed inputs", kinds === "model,selfcheck,engine,engine,keda,assumed", kinds);
  check("caveats: the unvalidated model and a weak self-check are to read first", list.filter(c => c.warn).map(c => c.kind).join(",") === "model,selfcheck");
  check("caveats: the defaulted engine parameters are named", list.some(c => /step budget, block size defaulted/.test(c.text)), JSON.stringify(list));
  check("caveats: the summary counts them", fn(ctx, "pvCaveatsSummary")(list) === "6 caveats on these figures · 2 to read first (show)", fn(ctx, "pvCaveatsSummary")(list));
  // The engine's layout is said in one line (audit row 17): speculative k
  // with its source, the parallel sizes and the GPUs they compose, context
  // parallelism, the KV dtype, the batch cap, and the flags not read.
  const layout = {speculativeTokens: 3, speculativeSource: "flag", tensorParallel: 1, dataParallel: 4, pipelineParallel: 1,
    prefillContextParallel: 8, decodeContextParallel: 8, dcpCommBackend: "ag_rs", gpus: 32, kvCacheDtype: "fp8", maxNumSeqs: 64,
    maxNumSeqsSource: "flag", ignored: ["moe_backend", "port"]};
  const withLayout = fn(ctx, "pvCaveats")({fleet: {prefill: {engine: {summary: "vLLM 0.34", layout}}}}, null) || [];
  const lay = withLayout.find(c => c.kind === "layout");
  check("caveats: the engine's layout is one line", !!lay && lay.text ===
    "prefill engine: speculative k 3 (flag), TP 1 × DP 4 × PCP 8 = 32 GPUs, DCP 8 (ag_rs) over those ranks, KV fp8, max-num-seqs 64 (flag), flags not read: --moe-backend --port",
    JSON.stringify(withLayout));
  check("caveats: no layout, no line", !(fn(ctx, "pvCaveats")({fleet: {decode: {engine: {summary: "vLLM 0.34"}}}}, null) || []).some(c => c.kind === "layout"));
  const d = domContext();
  d.c.__in = Object.assign({}, measuredIn, inputs);
  d.c.__day = Object.assign(JSON.parse(JSON.stringify(dayPlan)), dayC);
  vm.runInContext("pvSetInputs(__in); pvTakeDay(__day, __in);", d.c);
  check("caveats: drawn under the title, collapsed", !d.doc.els.pvcaveats.hidden && /TTFT model UNVALIDATED/.test(d.doc.els.pvcavlist.innerHTML) &&
    /data-caveat="keda"/.test(d.doc.els.pvcavlist.innerHTML), d.doc.els.pvcavlist.innerHTML.slice(0, 200));
  const html = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8");
  check("caveats: a collapsible strip in the page", /<details class="caveats" id="pvcaveats" hidden>/.test(html));
  // The router's gate (--router-config): every parameter with its source,
  // a forbidden read to read first, and nothing without it.
  const router = [
    {role: "decode", stage: "decode", detector: "dc-cap", param: "cap", value: "16", source: "cluster", sourceWords: "cluster"},
    {role: "decode", param: "ttl", value: "30 s", source: "metric", sourceWords: "metric"},
    {role: "prefill", param: "ttl", value: "60 s", source: "default", sourceWords: "default (band; read forbidden: get configmaps epp-cfg in ns team-a)"},
    {role: "single", stage: "", detector: "<b>x</b>", param: "kv", value: "0.8", source: "provided", sourceWords: "provided"},
  ];
  const rl = (fn(ctx, "pvCaveats")({router}, null) || []).filter(c => c.kind === "router");
  // PAGE-AUDIT-9q dev 10: the values read are one line, each with its
  // source; a default or a forbidden read is its own line, to read first.
  check("caveats: the read router parameters are one line, each with its source", rl.length === 2 &&
    rl[0].text === "Router configuration: 3 parameters read from your files or the cluster: decode EPP, stage decode, detector dc-cap: cap 16 (cluster); decode EPP: ttl 30 s (metric); single EPP, detector <b>x</b>: kv 0.8 (provided)" &&
    /prefill EPP: ttl 60 s \(default: band; read forbidden: get configmaps epp-cfg in ns team-a\)$/.test(rl[1].text), JSON.stringify(rl));
  // REVIEW-9r m3: no parentheses nested in a router line.
  check("m3: a router line nests no parentheses", rl.every(c => !/\([^)]*\(/.test(c.text)), JSON.stringify(rl.map(c => c.text)));
  check("caveats: a forbidden router read is to read first, the others are not", rl.map(c => c.warn).join(",") === "false,true", JSON.stringify(rl.map(c => c.warn)));
  const dup = fn(ctx, "pvCaveats")({router, assumed: ["router prefill EPP: ttl 900 s (provided) (--router-config)", "prompt cv 1.2"]}, null) || [];
  check("caveats: an assumed line naming the router is not said again beside the router lines", !dup.some(c => c.kind === "assumed" && /router prefill EPP/.test(c.text)) &&
    dup.some(c => c.kind === "assumed" && /prompt cv 1\.2/.test(c.text)), JSON.stringify(dup));
  // PAGE-AUDIT-9q dev 13: no raw reason name in an assumed line.
  const raw = (fn(ctx, "pvCaveats")({assumed: ["router hop 20 ms (no fit: TooFewHopWindows)", "decode (no fit: TooFewDecodeMinutes)"]}, null) || []).map(c => c.text).join(" | ");
  check("caveats: assumed lines say reasons in words", !/TooFewHopWindows|TooFewDecodeMinutes/.test(raw) && /too few windows to fit the router hop/.test(raw), raw);
  const sc0 = (fn(ctx, "pvCaveats")({selfCheck: {status: "notRun", line: "Self-check not run: too few steps were scored (2)."}}, null) || []).find(c => c.kind === "selfcheck");
  check("caveats: a self-check not run is said in words, once", sc0 && sc0.text === "Self-check: not run on this window: too few steps were scored (2).", sc0 && sc0.text);
  check("caveats: no router line where the inputs carry no gate", !(fn(ctx, "pvCaveats")({assumed: ["x"]}, null) || []).some(c => c.kind === "router"));
  // Nothing given or recorded: every parameter a default, one line to read
  // first that says so and names the flag.
  const defaults = [{role: "single", param: "ttl", value: "60 s", source: "default", sourceWords: "default (not read)"},
    {role: "single", stage: "", detector: "utilization-detector", param: "cap", value: "5", source: "default", sourceWords: "default (not read)"}];
  const dl = (fn(ctx, "pvCaveats")({router: defaults}, null) || []).filter(c => c.kind === "router");
  check("caveats: the defaults alone are one assumed line, to read first", dl.length === 1 && dl[0].warn &&
    /defaults, assumed/.test(dl[0].text) && /--router-config/.test(dl[0].text), JSON.stringify(dl));
  const mixed = (fn(ctx, "pvCaveats")({router: [router[0], defaults[0]]}, null) || []).filter(c => c.kind === "router");
  check("caveats: a default beside read values is to read first", mixed.map(c => c.warn).join(",") === "false,true", JSON.stringify(mixed));
  const dr = domContext();
  dr.c.__in = Object.assign({}, measuredIn, {router});
  dr.c.__day = JSON.parse(JSON.stringify(dayPlan));
  vm.runInContext("pvSetInputs(__in); pvTakeDay(__day, __in);", dr.c);
  check("caveats: the router lines are drawn, escaped", /data-caveat="router"/.test(dr.doc.els.pvcavlist.innerHTML) &&
    /detector &lt;b&gt;x&lt;\/b&gt;/.test(dr.doc.els.pvcavlist.innerHTML) && !/<b>x<\/b>/.test(dr.doc.els.pvcavlist.innerHTML), dr.doc.els.pvcavlist.innerHTML.slice(0, 300));
});

// 9. A refusal says what to do: no Headroom figure under a target below
// the floor names the floor and the fix, not a bare dash; "the model
// refused" is said once; a grid verdict is one word, its sentence on hover.
await section("refusal wording", async () => {
  const noH = fn(ctx, "pvNoHeadroom");
  const below = noH && noH({limits: {fleet: {refused: {reason: "TargetBelowFloor", detail: "the TTFT target 0.5 s is under the floor 1.2 s at zero load"}}}}, {});
  check("wording: Headroom under a target below the floor names the floor", /below the zero-load floor \(1\.2/.test(below || ""), below);
  check("wording: and says how to get a figure", /Raise the TTFT target above the floor/.test(below || ""), below);
  const bound = noH && noH({limits: {fleet: {refused: {reason: "Unidentifiable"}}}}, {bound: true, text: "≥ 4.0"});
  check("wording: a refused limit with only a bound says so", /Unidentifiable/.test(bound || "") && /only a bound, ≥ 4\.0 r\/s/.test(bound || ""), bound);
  check("wording: a priced limit gives no such note", noH && noH({limits: {fleet: {value: 9}}}, {}) === "");
  const rw = fn(ctx, "panelRefusedWords");
  check("wording: \"the model refused\" is said once", rw && rw("the model refused: too few cycles") === "the model refused: too few cycles" &&
    rw("TargetBelowFloor") === "the model refused: TargetBelowFloor");
  const grid = {rate: 10, rows: [
    {cand: {fleet: {prefill: 2, decode: 4}, labels: []}, meets: false, max: 8, verdict: "misses: 8.0 r/s is under the 10 r/s offered (fallback)",
      ttft: {value: 3}, tpot: null, limit: {value: 8, text: "8.0", fallback: true, band: "±40 %", source: "model (fallback)"}},
    {cand: {fleet: {prefill: 3, decode: 6}, labels: []}, meets: true, max: 20, verdict: "meets with room: 20 r/s against 10",
      ttft: {value: 1}, tpot: null, limit: {value: 20, text: "20", fallback: false}}]};
  const rows = fn(ctx, "pvGridRows")(grid, {ttftT: 2, tpotT: 0.05}, {}) || [];
  check("wording: a grid verdict is a word", rows.length === 2 && rows[0].verdict === "misses (fallback)" && rows[1].verdict === "meets, spare",
    JSON.stringify(rows.map(r => r.verdict)));
  check("wording: its sentence is the hover, the band the max cell's", rows[0] && /under the 10 r\/s offered/.test(rows[0].title || "") &&
    /±40 %/.test(rows[0].maxTitle || ""), JSON.stringify(rows[0]));
});

// 10. The charts sit two by two, the grid has a row of its own, and the
// chart text is readable.
await section("layout", async () => {
  const html = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8").replace(/\r/g, "");
  const css = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.css"), "utf8").replace(/\r/g, "");
  check("layout: the charts are a two-column grid", /class="grid2 charts" id="pvcharts"/.test(html) &&
    /\.grid2\.charts \{ grid-template-columns: repeat\(2, minmax\(0, 1fr\)\); \}/.test(css));
  check("layout: one column on a narrow screen", /@media \(max-width: 760px\) \{ \.grid2\.charts \{ grid-template-columns: minmax\(0, 1fr\); \} \}/.test(css));
  check("layout: the candidate grid is full width, ahead of capacity and why",
    /<\/div>\s*<section class="card scroll" aria-labelledby="pvgridtitle">[\s\S]*?<\/section>\s*<div class="grid2">\s*<section class="card scroll" aria-labelledby="pvcaptitle">/.test(html));
  const ax = /svg \.ax \{[^}]*font-size: (\d+)px/.exec(css);
  check("layout: axis text is at least 13px", ax && +ax[1] >= 13, ax && ax[0]);
  // The extrapolation warning is shown and hidden as the sliders move, and at
  // the live point itself where its rate is past the buckets' means. Above
  // the graphs it moved them down 50 px, so that with the graphs in view the
  // prefill slider sat under the top edge (9t: scrollY 887 -> 305 on a pvrp
  // move). Beside the sliders it moves neither.
  const at = s => html.indexOf(s);
  const xp = at('id="pvwextrap"');
  check("layout: the extrapolation warning sits under the sliders, not above the graphs",
    xp > at('id="pvsliders"') && xp < at('class="wimain"') && at('class="wimain"') < at('id="pvwcharts"'),
    `pvwextrap at ${xp}, pvsliders ${at('id="pvsliders"')}, wimain ${at('class="wimain"')}`);
});

// 12. The What-if tab starts from one complete bucket: its rate and shape
// together, and it says which; the chip and the header name the same
// window.
await section("what-if start", async () => {
  const wiIn = {fleet: {decode: {replicas: 4}}, observed: {promptTokens: {value: 1000}, prefixHitRate: {value: 0.5}, outputTokens: {value: 200}}};
  const t0 = Date.parse("2026-01-05T10:00:00Z") / 1000;
  const row = (i, lambda, I, n) => ({t: t0 + i * 300, lambda, I, h: 0.4, O: 300, samples: n, provided: {decode: 4}});
  const wl = {step: 300, t0, t1: t0 + 3 * 300, traffic: [row(0, 5, 2000, 10), row(1, 6, 2100, 10), row(2, 0.4, 900, 2)]};
  const s = fn(ctx, "pvWiStart")(wl, wiIn);
  check("what-if: a partial newest bucket is skipped", s && s.v.lambda === 6, s && JSON.stringify(s.v));
  check("what-if: rate and shape from the same bucket", s && s.v.I === 2100 && s.v.h === 0.4 && s.v.O === 300, s && JSON.stringify(s.v));
  check("what-if: it says which bucket", s && /10:05–10:10 UTC, the last complete one/.test(s.from || ""), s && s.from);
  const full = fn(ctx, "pvWiStart")({step: 300, t0, t1: t0 + 600, traffic: [row(0, 5, 2000, 10), row(1, 6, 2100, 10)]}, wiIn);
  check("what-if: a complete newest bucket is the window's last", full && full.v.lambda === 6 && /the window's last/.test(full.from || ""), full && full.from);
  const noShape = fn(ctx, "pvWiStart")({step: 300, t0, t1: t0 + 300, traffic: [{t: t0, lambda: 3, I: null, h: null, O: null, samples: 10, provided: {decode: 4}}]}, wiIn);
  check("what-if: a bucket with no shape takes the window's", noShape && noShape.v.I === 1000 && noShape.v.h === 0.5 && noShape.v.O === 200, noShape && JSON.stringify(noShape.v));
  const d = domContext();
  d.c.__in = measuredIn;
  d.c.__live = Object.assign({}, wl, {t1: t0 + 13 * 300});
  vm.runInContext("pv.inputs = __in; pv.live = __live; pv.tab = 'live'; pvRenderHead();", d.c);
  const chip = d.doc.els.pvchip.textContent, head = d.doc.els.pvwindow.textContent;
  check("what-if: chip and header name the same window", /Prometheus, the last 1\.1 h$/.test(chip) && head === "Last 1.1 h", chip + " | " + head);
  // REVIEW-9r M3: the hit range is the window's. Started off the first,
  // latest-bucket day plan it read one hit; when the window lands it is
  // read again, sliders moved or not.
  d.c.__one = {step: 300, t0, t1: t0 + 300, traffic: [Object.assign(row(0, 5, 2000, 10), {h: 0.957})]};
  d.c.__all = {step: 300, t0, t1: t0 + 600, traffic: [Object.assign(row(0, 5, 2000, 10), {h: 0.834}), Object.assign(row(1, 6, 2100, 10), {h: 0.957})]};
  const hr = vm.runInContext("pv.live = __one; pv.wi = pvWiStart(__one, __in); pv.wi.moved = true; const r0 = pv.wi.hitRange; " +
    "pv.live = __all; pvWiEnsure(__in); JSON.stringify([r0, pv.wi.hitRange])", d.c);
  check("M3: the hit range is read again when the window lands, sliders moved", hr === "[[0.957,0.957],[0.834,0.957]]", hr);
});

// 8. The replayed controller is replayed over what the source is: the
// window on Prometheus, the recording on a recording.
await section("replay wording", async () => {
  const why = fn(ctx, "pvWhy");
  const base = {traffic: [], replayed: true, replay: {set: ""}, controller: null};
  const mode = live => (why(live, {fleet: {decode: {replicas: 1}}}).find(r => r.k === "Mode") || {}).v || "";
  check("replay: on Prometheus it is the window", /^replayed offline over this window, /.test(mode(Object.assign({}, base, {sourceKind: "prometheus"}))),
    mode(Object.assign({}, base, {sourceKind: "prometheus"})));
  check("replay: on a recording it is the recording", /^replayed offline over this recording, /.test(mode(Object.assign({}, base, {sourceKind: "recording"}))));
});

// The replayed controller cycle by cycle: in passive mode the running
// replicas never move, so the panel draws each cycle's recommendation
// against them, and says how often it sat at running, how often it moved
// and turned back, and its range. A synthetic swing: decode recommended
// 11, 13, 11, 13... over 11 running, prefill a flat 5, two warm-up cycles
// and one failed cycle.
await section("passive recommendations", async () => {
  const t0 = Date.parse(dayPlan.buckets[0].start) / 1000;
  const iso = t => new Date(t * 1000).toISOString();
  const cyc = [];
  for (let i = 1; i <= 24; i++) {
    const c = {at: iso(t0 + 30 * (i - 1)), cycle: i, running: {prefill: 5, decode: 11}};
    if (i <= 2) c.warmUp = true;
    if (i === 9) c.failed = "the analysis broke";
    else {
      const d = i <= 2 ? 16 : i % 2 ? 11 : 13;
      c.recommended = {prefill: 5, decode: d};
      c.needed = {prefill: 5, decode: d === 13 ? 14 : d};
      if (d === 13) c.short = {decode: ["max-replicas"]};
      c.paths = {decode: ["C1-single"]};
    }
    cyc.push(c);
  }
  const dayP = Object.assign(JSON.parse(JSON.stringify(dayPlan)), {controllerCycles: cyc});
  const rowsOf = fn(ctx, "panelCycleRows"), sumOf = fn(ctx, "panelCycleSummary"), textOf = fn(ctx, "panelCycleText");
  const rows = rowsOf(dayP, "decode") || [];
  check("passive: one row per cycle, its recommendation and running", rows.length === 24 && rows[3].rec === 13 && rows[3].run === 11 &&
    rows[3].needed === 14 && rows[8].rec === null && rows[0].warmUp, JSON.stringify(rows.slice(0, 4)));
  check("passive: each cycle's reasons for the role", rows[3] && rows[3].why.join(",") === "max-replicas,C1-single", rows[3] && JSON.stringify(rows[3].why));
  const s = sumOf(rows) || null;
  // Past the warm-up: cycles 3..24 less the failed 9 = 21, the 10 odd ones at running.
  check("passive: the summary leaves the warm-up and the failed cycle out", s && s.cycles === 21 && s.warmUp === 2, JSON.stringify(s));
  check("passive: the share of cycles at running", s && s.withRun === 21 && Math.abs(s.atRunning - 10 / 21) < 1e-9, JSON.stringify(s));
  // 3..8 swing 5 times; 8 (13) to 10 (13) over the failed 9 is no move;
  // 10..24 swing 14 times: 19 moves, each but the first a reversal.
  check("passive: moves and reversals", s && s.moves === 19 && s.reversals === 18, JSON.stringify(s));
  check("passive: the least and most recommended", s && s.min === 11 && s.max === 13, JSON.stringify(s));
  const txt = textOf(s) || "";
  check("passive: the summary in words", txt === "at serving on 48 % of 21 cycles · 19 moves · 18 reversals · recommended 11–13 · 2 warm-up cycles left out", txt);
  const flat = sumOf(rowsOf(dayP, "prefill") || []) || null;
  check("passive: a flat role never moves and sits at running", flat && flat.moves === 0 && flat.reversals === 0 && flat.atRunning === 1 &&
    textOf(flat).includes("recommended 5 "), flat && textOf(flat));
  check("passive: no cycle past the warm-up is said", /no cycle past the warm-up/.test(textOf(null) || ""));

  const d = domContext();
  d.c.__in = measuredIn;
  d.c.__day = dayP;
  vm.runInContext("pvSetInputs(__in); pvTakeDay(__day, __in);", d.c);
  const box = d.doc.els["pvcyc-decode"] ? d.doc.els["pvcyc-decode"].innerHTML : "";
  check("passive: drawn on the Live tab, per role", d.doc.els.pvcycles && !d.doc.els.pvcycles.hidden && /data-chart="cyc" data-role="decode"/.test(box) &&
    /data-chart="cyc" data-role="prefill"/.test((d.doc.els["pvcyc-prefill"] || {}).innerHTML || ""), box.slice(0, 160));
  check("passive: labelled as the replayed controller, not applied", box.includes("Controller recommendation (replayed from the measured window; not applied)"), box.slice(0, 300));
  const pathOf = k => ((new RegExp(`data-series="cyc-decode-${k}" d="([^"]*)"`)).exec(box) || [])[1] || "";
  const ys = dd => new Set((dd.match(/,[0-9.]+/g) || []).map(x => x.slice(1)));
  check("passive: recommended is a step line that swings", ys(pathOf("recommended")).size >= 2, pathOf("recommended").slice(0, 120));
  check("passive: running is the flat reference", ys(pathOf("running")).size === 1, pathOf("running").slice(0, 120));
  check("passive: each move is marked, its reasons on hover", (box.match(/class="cycmove"/g) || []).length === 20 &&
    /recommended 11 → 13 \(asked 14\), running 11 · max-replicas, C1-single/.test(box), (box.match(/class="cycmove"/g) || []).length);
  check("passive: the summary under the chart", /data-cycles="decode">at serving on 48 %/.test(box));
  check("passive: the bucket medians are still drawn", /data-chart="rep" data-role="decode"/.test(d.doc.els["pvrep-decode"].innerHTML));
  const d2 = domContext();
  d2.c.__in = measuredIn;
  d2.c.__day = JSON.parse(JSON.stringify(dayPlan));
  vm.runInContext("pvSetInputs(__in); pvTakeDay(__day, __in);", d2.c);
  check("passive: hidden where the day plan has no cycles", d2.doc.els.pvcycles && d2.doc.els.pvcycles.hidden === true);
  const html = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8");
  check("passive: the page has the cycle charts, hidden until there are cycles", /<div class="grid2 charts" id="pvcycles" hidden>/.test(html) &&
    /id="pvcyc-prefill"/.test(html) && /id="pvcyc-decode"/.test(html));
});
// ---- The second re-review: each item on its own section. ----

// tick lets the page's pending promises run.
const tick = () => new Promise(r => setTimeout(r, 0));

// N1. The latest complete bucket is asked first and drawn while the whole
// window's plan is still being priced.
await section("latest bucket first", async () => {
  const fullDay = JSON.parse(JSON.stringify(dayPlan));
  const lastB = fullDay.buckets.filter(b => b.actual && b.rate && b.rate.mean > 0).pop();
  const latestDay = Object.assign(JSON.parse(JSON.stringify(dayPlan)), {buckets: [JSON.parse(JSON.stringify(lastB))]});
  let releaseFull, fullBack = false;
  const fullGate = new Promise(r => { releaseFull = r; });
  const asks = [];
  const d = domContext(async (m, path, body) => {
    asks.push({path, latest: !!(body && body.latest), ctl: body ? body.controllerReplay : undefined});
    if (path === "v1/dayplan" && body && body.latest) return latestDay;
    if (path === "v1/dayplan") { await fullGate; fullBack = true; return fullDay; }
    if (path === "v1/backtest") return bt;
    return new Promise(() => {});
  });
  d.c.__in = measuredIn;
  vm.runInContext("pvSetInputs(__in); __read = pvReadLive();", d.c);
  for (let i = 0; i < 5; i++) await tick();
  const kp = (d.doc.els.pvkpis || {}).innerHTML || "";
  check("latest: the first day plan asked is the latest bucket alone", asks.length > 0 && asks[0].path === "v1/dayplan" && asks[0].latest === true, JSON.stringify(asks));
  check("latest: the Live cards are drawn before the whole window's plan returns", !fullBack && /Request rate/.test(kp) && !/waiting for the window/.test(kp) &&
    kp.includes(ctx.panelNum(lastB.rate.mean, "r/s")), kp.slice(0, 300));
  check("latest: the whole window's plan is asked after it, without latest", asks.some(a => a.path === "v1/dayplan" && !a.latest), JSON.stringify(asks));
  releaseFull();
  for (let i = 0; i < 5; i++) await tick();
  check("latest: the whole window's plan replaces it once it lands", fullBack && d.pv.day === fullDay, String(d.pv.day && d.pv.day.buckets && d.pv.day.buckets.length));
  const lr = fn(ctx, "panelLatestRequest")({inputsId: "x", step: "5m", controllerReplay: "planner"}) || {};
  check("latest: the latest request carries latest and no controller replay", lr.latest === true && lr.controllerReplay === undefined && lr.step === "5m", JSON.stringify(lr));
});

// N2. An SLO change aborts the day plan in flight.
await section("SLO change aborts the day plan", async () => {
  const sigs = [];
  const d = domContext(async (m, path, body, signal) => { if (path === "v1/dayplan") sigs.push(signal); return new Promise(() => {}); });
  d.c.__in = measuredIn;
  vm.runInContext("pvSetInputs(__in); pvReadLive();", d.c);
  await tick();
  vm.runInContext("pvReadLive(true);", d.c);
  await tick();
  check("abort: each day plan is asked with a signal", sigs.length >= 2 && sigs.every(s => s && typeof s.aborted === "boolean"), String(sigs.length));
  check("abort: the SLO change aborts the old day plan, not its own", sigs[0] && sigs[0].aborted === true && !sigs[sigs.length - 1].aborted);
});

// N4. A failed load says so with a Retry, and the What-if tab draws no
// sliders without values.
await section("failed load", async () => {
  const d = domContext(async () => { throw new Error("POST v1/inputs: 502: connection refused"); });
  vm.runInContext("pv.tab = 'live'; __p = pvLoad({source: {kind: 'prometheus', namespace: 'ns'}});", d.c);
  await d.c.__p;
  const st = d.doc.els.pvstatus.innerHTML;
  check("failed: the status says what could not be read, with a Retry button", /Could not read the inputs: POST v1\/inputs: 502: connection refused/.test(st) && /data-retry="1">Retry<\/button>/.test(st), st);
  check("failed: every card says it could not read the window", (d.doc.els.pvkpis.innerHTML.match(/could not read the window/g) || []).length === 5 &&
    !/waiting for the window/.test(d.doc.els.pvkpis.innerHTML), d.doc.els.pvkpis.innerHTML.slice(0, 200));
  check("failed: the charts too", /could not read the window/.test(d.doc.els["pvlat-ttft"].innerHTML) && /could not read the window/.test(d.doc.els.pvtraffic.innerHTML));
  vm.runInContext("pv.tab = 'whatif'; pvRenderWhatIf();", d.c);
  const flex = d.doc.els.pvwiflex || {}, wait = d.doc.getElementById("pvwiwait") || {};
  check("failed: the What-if sliders are hidden, a could-not-read note shown", flex.hidden === true && wait.hidden === false &&
    /could not read the window/.test(wait.textContent || ""), wait.textContent);
  const html = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8");
  check("failed: the sliders start hidden in the page", /id="pvwiflex" hidden/.test(html) && /id="pvwiwait"/.test(html));
});

// N5. A Grafana 401 is one short line, the error behind a click, and the
// measured TTFT card reads the day plan where the check failed.
await section("grafana session", async () => {
  const msg = "POST v1/inputs: 502: grafana query: 401 Unauthorized: {\"message\":\"Unauthorized\",\"traceID\":\"\"} (session cookie refused)";
  const w = fn(ctx, "pvErrWords")(new Error(msg)) || {};
  check("grafana: a 401 reads as an ended session", w.head === "Grafana session ended: paste a fresh cookie into the cookie file, then Retry (no restart needed)" && w.detail === msg, JSON.stringify(w));
  // The server names an ended session in words (grafanaSessionEnded), whatever status line wraps it.
  const ended = "POST v1/inputs: 500: access to Prometheus refused: the Grafana session was refused: grafana.example answered " +
    "401 Unauthorized (the Grafana session ended: it expired or was logged out; sign in to Grafana again)";
  const we = fn(ctx, "pvErrWords")(new Error(ended)) || {};
  check("grafana: the server's ended-session words read as an ended session", we.head === w.head && we.grafana === true, JSON.stringify(we));
  const other = fn(ctx, "pvErrWords")(new Error("POST v1/inputs: 500: query timed out")) || {};
  check("grafana: another error is not read as a session", other.grafana !== true && other.head === "POST v1/inputs: 500: query timed out", JSON.stringify(other));
  const d = domContext(async () => { throw new Error(msg); });
  vm.runInContext("pv.tab = 'live'; __p = pvLoad({source: {kind: 'prometheus', namespace: 'ns'}});", d.c);
  await d.c.__p;
  const st = d.doc.els.pvstatus.innerHTML;
  const outside = st.replace(/<details[\s\S]*?<\/details>/g, "");
  check("grafana: the status says it once, the 401 only behind details", (st.match(/Grafana session ended/g) || []).length === 1 && !/401/.test(outside) &&
    /<details class="errdetail"><summary>details<\/summary>[^<]*401 Unauthorized/.test(st), st);
  const md = JSON.parse(JSON.stringify(dayPlan));
  const i = md.buckets.findIndex(b => b.actual && b.rate && b.rate.mean > 0);
  md.buckets[i].measuredTTFT = 1.234;
  const row = panelLive(md, null, {}).traffic.find(r => r.measuredTTFT != null);
  check("grafana: the day plan's measured TTFT reaches the live rows", row && row.measuredTTFT === 1.234, JSON.stringify(row && row.measuredTTFT));
  const one = {traffic: [{t: 0, lambda: 2, samples: 20, provided: {prefill: 1, decode: 2}, suggested: {prefill: 1, decode: 2}, measuredTTFT: 1.8}], latency: [], checkFailed: true};
  const cards = pvKpis(one, {ttftStat: "p90", ttftT: 2, tpotStat: "mean", tpotT: 0.05}, {}, null, true);
  const t = cards.find(c => /^TTFT/.test(c.label)) || {}, p = cards.find(c => /^TPOT/.test(c.label)) || {};
  check("grafana: with the check failed the TTFT card reads the day plan's measured TTFT", t.label === "TTFT p90 · measured" && t.value === "1.80" &&
    /router's reading in the day plan/.test(t.note || "") && /could not run/.test(t.note || ""), JSON.stringify(t));
  check("grafana: the TPOT card says the check could not run", p.value === "-" && /could not run/.test(p.note || ""), JSON.stringify(p));
});

// N6. A bracketed seed is a bucket edge, read over the drawn window, and
// the target is set just above it.
await section("seed from a bucket edge", async () => {
  const up = fn(ctx, "pvAboveEdge");
  check("edge: 5 s -> 5.1 s, 20 ms -> 21 ms, 0.5 s -> 0.51 s", up("ttft", 5) === 5.1 && up("tpot", 0.02) === 0.021 && up("ttft", 0.5) === 0.51,
    [up("ttft", 5), up("tpot", 0.02), up("ttft", 0.5)].join(","));
  const inB = Object.assign(JSON.parse(JSON.stringify(measuredIn)), {source: {kind: "prometheus", namespace: "ns", firstAt: "2026-01-05T10:20:00Z", lastAt: "2026-01-05T10:50:00Z"}});
  inB.measured.ttft = [{statistic: "p90", bucket: {lo: 2.5, hi: 5}}];
  const s = fn(ctx, "pvSLO")(inB) || {};
  const n = (s.notes || []).find(x => /^TTFT/.test(x)) || "";
  check("edge: the target is 5.1 s, above the 5 s edge", s.ttftT === 5.1, JSON.stringify(s.ttftT));
  check("edge: the note calls it a bucket edge, not a measured value, and states the rule", /a bucket edge, not a measured value/.test(n) && /here 5\.00 s becomes 5\.10 s/.test(n) &&
    !/at most 5\.00 s/.test(n), n);
  check("edge: it names the drawn window, not the hour bucket", /over 10:20–10:50 UTC/.test(n) && !/10:00–11:00/.test(n), n);
});

// N7. A size refused by a TTFT target under the floor says the floor, not
// a replica bound.
await section("size refused below the floor", async () => {
  const sn = fn(ctx, "pvSizeNote");
  const below = sn({unmet: {role: "prefill", refused: {reason: "TargetBelowFloor", detail: "the TTFT target 1 s is under the floor 1.49 s at zero load"}}}) || "";
  check("size: below the floor names the floor and no bound", /^no fleet meets the TTFT target: it is below prefill's TTFT at zero load \(1\.49 s\)/.test(below) && !/within the bound/.test(below), below);
  check("size: another refusal names the bound and its reason", /^no fleet within the replica bound \(decode: Unidentifiable\)$/.test(sn({unmet: {role: "decode", refused: {reason: "Unidentifiable"}}}) || ""));
  check("size: an answer has no note", sn({answer: {fleet: {decode: 2}}}) === "");
  const lg = fn(ctx, "pvSizeLegend");
  check("size: the chart legend says it short", lg(below) === "none (TTFT target below the floor)" && lg("sizing") === "sizing" && lg("") === "sizing", lg(below));
});

// N8. The banner and Headroom name one floor: the provided fleet's plan at
// the live point.
await section("one floor", async () => {
  const plan = {limits: {fleet: {refused: {reason: "TargetBelowFloor", detail: "the TTFT target 1 s is under the floor 1.49 s at zero load"}}, prefill: {refused: {reason: "TargetBelowFloor"}}}};
  const dayR = {refused: [{role: "prefill", term: "ttft", reason: "TargetBelowFloor", detail: "target 1 s at or below the TTFT floor 1.522 s", buckets: 12}]};
  const items = fn(ctx, "pvBanner")(dayR, null, plan) || [];
  const r = items.find(x => x.kind === "refused") || {};
  const head = fn(ctx, "pvNoHeadroom")(plan, {}) || "";
  check("floor: the banner names the live point's floor", /floor 1\.49 s/.test(r.detail || "") && !/1\.522/.test(r.detail || ""), r.detail);
  check("floor: Headroom names the same", /\(1\.49 s\)/.test(head), head);
  const noPlan = (fn(ctx, "pvBanner")(dayR, null, null) || []).find(x => x.kind === "refused") || {};
  check("floor: before the plan is priced the day plan's detail stands", /1\.522 s/.test(noPlan.detail || ""), noPlan.detail);
});

// 9r P2. The What-if is trustworthy: it starts from the first day plan the
// page draws (the latest bucket's), the newest slider request wins and only
// the answer to the sliders as they stand is drawn, a failure is said, not
// left beside an older answer, the Live tab's background plans wait for a
// What-if plan on the wire, and a saturated edge says saturated, never a
// green number or NaN.
await section("what-if newest wins", async () => {
  const t0 = Date.parse("2026-12-12T16:50:00Z") / 1000;
  const row = (i, lambda) => ({t: t0 + i * 300, lambda, I: 100000, h: 0.95, O: 900, samples: 10, provided: {prefill: 4, decode: 8},
    start: new Date((t0 + i * 300) * 1000).toISOString().replace(".000Z", "Z")});
  const wl = {step: 300, t0, t1: t0 + 2 * 300, traffic: [row(0, 5.5), row(1, 5.9)]};
  const wIn = {inputsId: "wi9r", model: "m", namespace: "ns", source: {kind: "recording", name: "r"},
    fleet: {prefill: {replicas: 4}, decode: {replicas: 8}}, policy: {headroom: 0.85},
    observed: {promptTokens: {value: 100000}, prefixHitRate: {value: 0.95}, outputTokens: {value: 900}}};
  const pending = [];
  const d = domContext((m, p, b, s) => new Promise((res, rej) => {
    const e = {m, p, b, s, res, rej, aborted: false};
    if (s) s.addEventListener("abort", () => { e.aborted = true; rej(new DOMException("aborted", "AbortError")); });
    pending.push(e);
  }));
  d.doc.getElementById("pvrp").closest = () => ({hidden: false});
  d.c.__in = wIn;
  d.c.__live = wl;
  vm.runInContext("pv.inputs = __in; pv.live = __live; pv.tab = 'whatif'; pv.slo = {ttftStat: 'p90', ttftT: 3, tpotStat: 'mean', tpotT: 0.011};", d.c);
  // Started from the first day plan drawn: no wait for the window or grid.
  vm.runInContext("typeof pvWiEnsure === 'function' && pvWiEnsure(__in)", d.c);
  check("what-if start: a day plan drawn starts the What-if and asks its plan at once", !!d.pv.wi && d.timers.some(t => t.ms === 0 && t.f === vm.runInContext("pvPrice", d.c)),
    JSON.stringify({wi: !!d.pv.wi, timers: d.timers.map(t => t.ms)}));
  check("what-if start: the wait text is not the old 'once the live window is read'", !/once the live window is read/.test(d.doc.getElementById("pvwiwait").textContent || ""), d.doc.getElementById("pvwiwait").textContent);
  // Two moves: the first plan is cut off and its late answer is not drawn.
  if (!d.pv.wi) vm.runInContext("pv.wi = pvWiStart(pv.live, pv.inputs)", d.c);
  const price = () => vm.runInContext("pvPrice()", d.c);
  const pA = price();
  const reqA = pending[pending.length - 1];
  vm.runInContext("pv.wi.fleet.decode = 9; pv.wi.moved = true;", d.c);
  const pB = price();
  const reqB = pending[pending.length - 1];
  check("newest wins: a move cuts off the plan on the wire", reqA && reqB && reqA !== reqB && reqA.aborted && !reqB.aborted, JSON.stringify({a: reqA && reqA.aborted, b: reqB && reqB.aborted}));
  check("newest wins: while it prices the cards say so, not an older answer", /re-pricing the sliders/.test(d.doc.getElementById("pvwkpis").innerHTML) && /re-pricing the sliders/.test(d.doc.getElementById("pvwcharts").innerHTML),
    d.doc.getElementById("pvwkpis").innerHTML.slice(0, 200));
  const planOf = n => ({ttft: {statistic: "p90", line: {curve: [], atRate: {figure: {value: 2 + n / 100}}}}, tpot: {statistic: "mean", curve: [], atRate: {figure: {value: 0.011}}},
    limits: {fleet: {value: 6.5, binding: ["decode"]}, prefill: {value: 7}, decode: {value: 6.5}}, tag: n});
  reqA.res(planOf(8));
  await pA.catch(() => {});
  reqB.res(planOf(9));
  await pB;
  check("newest wins: the answer drawn is the newest request's", d.pv.plan && d.pv.plan.tag === 9 && vm.runInContext("typeof pvWiFresh === 'function' && pvWiFresh()", d.c) === d.pv.plan,
    d.pv.plan && d.pv.plan.tag);
  check("newest wins: the cards show it", /2\.09 s/.test(d.doc.getElementById("pvwkpis").innerHTML), d.doc.getElementById("pvwkpis").innerHTML.slice(0, 300));
  vm.runInContext("pv.wi.fleet.decode = 10;", d.c);
  check("no stale answer: once the sliders move the old answer is not fresh", vm.runInContext("typeof pvWiFresh === 'function' && pvWiFresh()", d.c) === null);
  vm.runInContext("pvRenderWhatIf()", d.c);
  check("no stale answer: the cards say re-pricing, not the old figures", !/2\.09 s/.test(d.doc.getElementById("pvwkpis").innerHTML) && /re-pricing the sliders/.test(d.doc.getElementById("pvwkpis").innerHTML),
    d.doc.getElementById("pvwkpis").innerHTML.slice(0, 300));
  // The graphs stay drawn, dimmed, on the last answer while the move is
  // priced: a wait note in their place closed them under the pointer.
  check("graphs stay: a move keeps the graphs drawn on the last answer, dimmed, not a wait note",
    !/re-pricing the sliders/.test(d.doc.getElementById("pvwcharts").innerHTML) && /class="wchart"/.test(d.doc.getElementById("pvwcharts").innerHTML) &&
    d.doc.getElementById("pvwcharts").classList.contains("stale"), d.doc.getElementById("pvwcharts").innerHTML.slice(0, 200));
  // A failure is said, and the older answer is not left beside the sliders.
  const pC = price();
  pending[pending.length - 1].rej(new Error("HTTP 500: boom"));
  await pC;
  check("failure: no answer is held, and the cards say not priced", d.pv.plan === null && /not priced/.test(d.doc.getElementById("pvwkpis").innerHTML) && !/2\.09 s/.test(d.doc.getElementById("pvwkpis").innerHTML),
    d.doc.getElementById("pvwkpis").innerHTML.slice(0, 300));
  // The Live tab's background plans wait for a What-if plan on the wire.
  let release = null;
  const held = new Promise(r => { release = r; });
  let holding = true;
  const asked = [];
  const jobs = [{key: "a", fleet: {prefill: 4, decode: 8}, rate: 5.9, mix: {bucket: "x"}, uses: [{t: 1, which: "running"}]}];
  const run = fn(ctx, "panelAtCountRead")({ask: async (...a) => { asked.push(a); return {ttft: null, tpot: null}; }, base: {}, jobs, width: 1, current: () => true,
    hold: () => holding ? held : null});
  await new Promise(r => setTimeout(r, 5));
  check("hold: a line at a count is not posted while a What-if plan is on the wire", asked.length === 0, asked.length);
  holding = false;
  release();
  await run;
  check("hold: it is posted once the What-if plan lands", asked.length === 1, asked.length);
  // A saturated edge says saturated; a lower bound under the target is not green; never NaN.
  const sat = {ttft: {statistic: "p90", line: {curve: [], atRate: {figure: {value: 2.52, estimate: {value: 2.52, bound: "atLeast", source: "ttft-fallback"}}}}},
    tpot: {statistic: "mean", curve: [], atRate: {figure: {value: 0.0212, flags: ["RefusedSaturated", "LatencyAtLeast"]}}}, limits: {fleet: {value: 5.9, binding: ["decode"]}}};
  const wiSat = {v: {lambda: 23.6, I: 100000, h: 0.95, O: 900}, fleet: {prefill: 4, decode: 8}};
  const satCards = fn(ctx, "pvWiKpis")(sat, {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.011}, wiSat, null, {}) || [];
  const tt = satCards.find(c => /Predicted TTFT/.test(c.label)) || {}, tp = satCards.find(c => /Predicted TPOT/.test(c.label)) || {};
  check("edge: saturated at the rate, TTFT says saturated, never a green number", tt.value === "saturated" && tt.tone === "bad", JSON.stringify(tt));
  check("edge: saturated at the rate, TPOT says saturated", tp.value === "saturated" && tp.tone === "bad", JSON.stringify(tp));
  const lb = {ttft: {statistic: "p90", line: {curve: [], atRate: {figure: {value: 2.5, estimate: {value: 2.5, bound: "atLeast", source: "ttft-fallback"}}}}}, tpot: null,
    limits: {fleet: {value: 9, binding: ["prefill"]}}};
  const lbCard = (fn(ctx, "pvWiKpis")(lb, {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.011}, {v: {lambda: 5, I: 1, h: 0, O: 1}, fleet: {prefill: 1, decode: 1}}, null, {}) || [])[0] || {};
  check("edge: a lower bound under the target is not called a meet", lbCard.tone !== "good" && /cannot say it meets/.test(lbCard.noteHTML || ""), JSON.stringify(lbCard));
  const allText = JSON.stringify(satCards) + JSON.stringify(lbCard) + d.doc.getElementById("pvwkpis").innerHTML + d.doc.getElementById("pvwcharts").innerHTML;
  check("edge: no NaN anywhere on the cards", !/NaN|undefined/.test(allText), (allText.match(/.{40}(NaN|undefined).{40}/) || [""])[0]);
});

// 9x item 4. The What-if starts at the live bucket's sized rate (its p95
// modulation), above every bucket's mean on the evening recording: the
// measured range of lambda spans the sized rates too, so the default point
// is not warned as extrapolated; a rate typed past them still is.
await section("lambda range spans the sized rates", async () => {
  const traffic = [{lambda: 1.6, sizedRate: 2.1, I: 900, O: 200}, {lambda: 14.3, sizedRate: 15.68, I: 1000, O: 210},
    {lambda: 9, I: 950, O: 205}];
  const day = fn(ctx, "panelDayRange")(traffic);
  check("lambda range: from the least mean to the most sized rate", day && day.lambda[0] === 1.6 && day.lambda[1] === 15.68, JSON.stringify(day));
  const at = fn(ctx, "panelTieMeasured")({lambda: 15.68, I: 1000, O: 210}, day);
  check("lambda range: no warning at the default (sized) point", at === "", at);
  const past = fn(ctx, "panelTieMeasured")({lambda: 20, I: 1000, O: 210}, day);
  check("lambda range: a rate past every sized rate still warns", /λ 20\.0 r\/s is beyond the measured range \(1\.6\.\.15\.7\)/.test(past), past);
});

// 9x item 3. At a rate past the most sequences measured (the decode
// ceiling, PastMeasuredSequences) the line still carries the rate: the
// page gives the TPOT with its band and says it is past the measured
// range, never "decode cannot keep up", which is saturation.
await section("past the measured sequences on the What-if", async () => {
  const est = {value: 0.0124, unit: "s", source: "decode-class-prior", band: {lo: 0.0124 / 1.152, hi: 0.0124 * 1.152, factor: 1.152, spread: 0.152}};
  const fig = {value: 0.0124, flags: ["DecodeClassPrior", "PastMeasuredSequences", "AnsweredRefusal", "RefusedSaturated"], estimate: est};
  const plan = {ttft: {statistic: "p90", line: {curve: [], atRate: {figure: {value: 1.2}}}},
    tpot: {statistic: "mean", curve: [{rate: 15.7, figure: fig}], atRate: {figure: fig}}, limits: {fleet: {value: 9.3, binding: ["decode"]}}};
  const wi = {v: {lambda: 15.7, I: 20000, h: 0, O: 1907}, fleet: {prefill: 5, decode: 10}};
  const cards = fn(ctx, "pvWiKpis")(plan, {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.011}, wi, null, {}) || [];
  const txt = c => String((c && (c.noteHTML != null ? c.noteHTML : c.note)) || "").replace(/<[^>]*>/g, "");
  const tp = cards.find(c => /Predicted TPOT/.test(c.label)) || {}, head = cards.find(c => c.label === "Headroom") || {};
  const all = cards.map(c => c.value + " " + txt(c)).join(" | ");
  check("past measured: no card says decode cannot keep up", !/cannot keep up/.test(all) && !/saturated/.test(all), all);
  check("past measured: the TPOT card gives the figure, not 'saturated'", /12\.4 ms/.test(String(tp.value)), JSON.stringify(tp));
  check("past measured: the TPOT card carries a band", /%/.test(txt(tp)), txt(tp));
  check("past measured: the TPOT card says past the measured range", /past the measured range/.test(txt(tp)), txt(tp));
  check("past measured: Headroom says past the measured range", /past the measured range/.test(String(head.value) + " " + txt(head)), JSON.stringify(head));
  check("past measured: panelSaturatedAt is false, panelPastMeasuredAt true",
    fn(ctx, "panelSaturatedAt")(plan, 15.7) === false && fn(ctx, "panelPastMeasuredAt")(plan, 15.7) === true, "");
});

// 9q review MAJ-1. A TPOT target under the measured TPOT floor is said as
// the TPOT floor, with the server's words, never as a TTFT problem.
await section("tpot floor on the What-if", async () => {
  const detail = "target below the measured TPOT floor: not reachable by adding replicas (target 10.5 ms; the lowest TPOT measured is 11.12 ms, and the line's own error 0.424 ms)";
  const plan = {ttft: {statistic: "p90", line: {curve: [], atRate: {figure: {value: 2.59}}}}, tpot: {statistic: "mean", curve: [], atRate: {figure: {value: 0.0111}}},
    limits: {fleet: {refused: {reason: "TargetBelowFloor", detail}, binding: ["decode"], estimate: {value: 6.59, bound: "atMost", source: "bound", band: {wide: true},
      reason: "the model refused it (TargetBelowFloor); the decode limit binds"}},
    decode: {refused: {reason: "TargetBelowFloor", detail}}, prefill: {value: 8.1}}};
  const v = {lambda: 6.628, I: 100000, h: 0.95, O: 900};
  const cards = fn(ctx, "pvWiKpis")(plan, {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.0105}, {v, fleet: {prefill: 4, decode: 11}}, null, {}) || [];
  const txt = c => String((c && (c.noteHTML != null ? c.noteHTML : c.note)) || "").replace(/<[^>]*>/g, "");
  const max = cards.find(c => c.label === "Max requests at SLO"), head = cards.find(c => c.label === "Headroom");
  check("tpot floor: Max requests names the TPOT floor, not the TTFT", /TPOT target is below the measured TPOT floor/.test(txt(max)) && !/TTFT/.test(txt(max)), txt(max));
  check("tpot floor: Headroom gives the server's TPOT words and TPOT advice", /not reachable by adding replicas/.test(txt(head)) && /Raise the TPOT target/.test(txt(head)) &&
    !/TTFT/.test(txt(head)), txt(head));
  const size = {unmet: {role: "decode", refused: {reason: "TargetBelowFloor", detail}}};
  const note = fn(ctx, "pvSizeNote")(size) || "";
  check("tpot floor: the size note is the TPOT floor, in the server's words", /^no fleet meets the TPOT target: target below the measured TPOT floor: not reachable by adding replicas/.test(note) &&
    !/TTFT/.test(note), note);
  check("tpot floor: the legend says TPOT", fn(ctx, "pvSizeLegend")(note) === "none (TPOT target below the floor)", fn(ctx, "pvSizeLegend")(note));
  // A TTFT floor stays a TTFT floor.
  const ttftSize = {unmet: {role: "prefill", refused: {reason: "TargetBelowFloor", detail: "the TTFT target 1 s is under the floor 1.49 s at zero load"}}};
  check("tpot floor: a prefill floor is still the TTFT's", /^no fleet meets the TTFT target/.test(fn(ctx, "pvSizeNote")(ttftSize) || ""), fn(ctx, "pvSizeNote")(ttftSize));
});

// 9q review MAJ-2 on the Live tab: a bucket no count meets at the TPOT
// target says so in the decode and TPOT tooltips, not a gap with no words.
await section("live unmet words", async () => {
  const d0 = JSON.parse(JSON.stringify(dayPlan));
  const b = d0.buckets.find(x => x.status === "sized" && x.actual);
  Object.assign(b, {status: "unmet", unmetRole: "decode", unmet: {reason: "TargetBelowFloor", detail: "x"}});
  delete b.needed;
  const lv = panelLive(d0, bt, {});
  const t = lv.traffic.find(r => r.start === b.start).t;
  const st = panelLineState(panelChoosePreset("act"));
  const rep = panelTooltip(lv, t, {chart: "rep", role: "decode", state: st, sourceKind: "recording"});
  check("live unmet: the decode tooltip says no count reaches the TPOT target", rep.notes.some(n => /not reachable by adding replicas/.test(n)), JSON.stringify(rep.notes));
  const lat = panelTooltip(lv, t, {chart: "lat", kind: "tpot", stat: "mean", target: 0.011, state: st, sourceKind: "recording", at: {}});
  check("live unmet: the TPOT tooltip says it too", lat.notes.some(n => /not reachable by adding replicas/.test(n)), JSON.stringify(lat.notes));
});

// 9q review m7: a build from a modified tree reads "+dirty" after its
// commit; a clean one does not.
await section("dirty build", async () => {
  const bv = fn(ctx, "buildVersionLine");
  const c = "0123456789abcdef0123456789abcdef01234567";
  check("version: a modified build reads +dirty", bv({build: {release: "unreleased", commit: c, modified: true}}).text === "capacity-planner unreleased · commit 012345678+dirty");
  check("version: a clean one does not", bv({build: {release: "unreleased", commit: c}}).text === "capacity-planner unreleased · commit 012345678");
});

// Priority 3: the TTFT caveat says this window's own check and the prompt
// cv it priced, not the fixed factors from other recordings at cv 2; where
// the check reads low, the TTFT band reaches up by that error.
await section("ttft window check", async () => {
  const low = JSON.parse(JSON.stringify(bt));
  const m = low.summary.ttft.find(r => r.statistic === "mean");
  m.all.bias = 0.77; m.all.p90Error = 0.30;
  const inp = {observed: {promptCV: {value: 3}}};
  const cav = (fn(ctx, "pvCaveats")(inp, {banner: "TTFT model UNVALIDATED. Not a bound ... At the assumed cv 2 ..."}, low) || []).find(c => c.kind === "model");
  check("ttft check: the caveat says this window's own check and its cv", cav && /reads 23 % under what the router measured/.test(cav.text) &&
    /at prompt cv 3\./.test(cav.text) && !/assumed cv 2/.test(cav.text), cav && cav.text);
  // The cv reads as the assumed line writes it (shortNum): 3, never 3.00
  // beside it (page-live: "prompt cv shown as 3.00 and 3").
  check("ttft check: the cv is written as the assumed line writes it", cav && /at prompt cv 3\./.test(cav.text) && !/cv 3\.0/.test(cav.text), cav && cav.text);
  check("panelShort: 3 significant figures, zeros dropped", ctx.panelShort(3) === "3" && ctx.panelShort(1.234) === "1.23" && ctx.panelShort(0.04567) === "0.0457" && ctx.panelShort(123.6) === "124",
    [3, 1.234, 0.04567, 123.6].map(v => ctx.panelShort(v)).join(" "));
  const fixed = (fn(ctx, "pvCaveats")(inp, {banner: "TTFT model UNVALIDATED. fixed"}, null) || []).find(c => c.kind === "model");
  const one = JSON.parse(JSON.stringify(low));
  for (const r of one.summary.ttft) if (r.all) r.all.steps = 1;
  const oneCav = (fn(ctx, "pvCaveats")(inp, {banner: "x"}, one) || []).find(c => c.kind === "model");
  // REVIEW-9r m2: a check over fewer than 3 steps is said to be indicative.
  check("m2: a check over one step is indicative only", oneCav && /median over 1 step, indicative only/.test(oneCav.text) &&
    !/indicative/.test(cav.text), oneCav && oneCav.text);
  check("ttft check: with no check read the banner stays", fixed && fixed.text === "TTFT model UNVALIDATED. fixed", fixed && fixed.text);
  const c = ctx.panelCtx(low, {});
  const p = ctx.panelProvenance({value: 2.5, estimate: {value: 2.5, source: "ttft-fallback", band: {spread: 0.57}}}, "ttft", c, "mean");
  const t = ctx.panelFigureText(p);
  check("ttft check: a low check widens the band toward safety", /^-57 % to \+104 % \(widened: this window's own check reads the TTFT 23 % low\)$/.test(t.band), t.band);
  const hi = ctx.panelFigureText(ctx.panelProvenance({value: 2.5, estimate: {value: 2.5, source: "ttft-fallback", band: {spread: 0.57}}}, "ttft", ctx.panelCtx(bt, {}), "mean"));
  check("ttft check: a check that reads high leaves the band", hi.band === "±57 %", hi.band);
  // PAGE-AUDIT-9q dev 14: a fallback with no band object reads its stated factor.
  const st = ctx.panelFigureText(ctx.panelProvenance({estimate: {value: 2.56, source: "ttft-fallback", reason: "the TTFT model refused; within a factor of 1.57 either way (-36% to +57%; it held 90% of 40 held-out TTFT figures)"}}, "ttft", {}, "mean"));
  check("dev 14: the fallback's stated factor is its band", st.band === "-36 % to +57 %", st.band);
  const tp = ctx.panelFigureText(ctx.panelProvenance({value: 0.011, band: {lo: 0.010, hi: 0.012}}, "tpot", c, "mean"));
  check("ttft check: TPOT bands are not touched", !/widened/.test(tp.band), tp.band);
});

// PAGE-AUDIT-9q dev 11/12: a TTFT target reads as every TTFT on the page,
// and a token count from 100 up carries no ".0".
await section("formatting 9r", async () => {
  check("dev 11: a TTFT target thumb reads seconds", fn(ctx, "pvTargetText")("ttft", 4.101) === "4.10 s", fn(ctx, "pvTargetText")("ttft", 4.101));
  check("dev 11: a TPOT target keeps 0.1 ms", fn(ctx, "pvTargetText")("tpot", 0.0107) === "10.7 ms");
  const rw = fn(ctx, "pvPointWords")({t: 1700000000, lambda: 5.904, sizedRate: 6.30, sizedFor: "p95-modulation", provided: {decode: 8}},
    {step: 300, traffic: [{lambda: 5.904, provided: {decode: 8}}]});
  check("dev 5: the What-if says it starts at the sized rate, as the Live tab, with the measured mean beside", /at the rate the day plan sized it for, its p95-modulation, 6\.30 r\/s, as the Live tab prices it/.test(rw || "") &&
    /its measured mean is 5\.90 r\/s/.test(rw || ""), rw);
  const sn = fn(ctx, "pvSizeNote")({unmet: {role: "decode", refused: {reason: "ReplicaBoundReached"}}});
  check("W6: the bound is said in words", sn === "no fleet within the replica bound (decode is still short at the bound)", sn);
  const need = (fn(ctx, "pvNeed")(null, null, {fleet: {prefill: 4, decode: 8}, v: {I: 1000, h: 0, O: 200, lambda: 1}}, true, "sizing") || []).map(r => r.v).join(" | ");
  check("W5: the need card says a size past the knee can take a while", /past the knee this can take two minutes/.test(need), need);
  // MUST-FIX 8: a size took 79-121 s on the recording; the card counts the
  // seconds so the wait is never silent.
  const sw = fn(ctx, "pvSizingWords");
  check("MF8: the sizing words count the seconds the search has run", sw(1000, 46500) === "sizing (searching fleets, 45 s so far; past the knee this can take two minutes)" &&
    sw(0, 46500) === "sizing (searching fleets; past the knee this can take two minutes)", sw(1000, 46500));
  // PAGE-AUDIT-9q dev 15: a fleet limit prefill binds carries prefill's band.
  const fleetLim = {value: 5.23, binding: ["prefill"], estimate: {value: 5.23, source: "decode-fallback-line", band: {spread: 0.39}}};
  const roles = {prefill: {refused: {reason: "PastLowerBoundKnee"}, estimate: {value: 5.23, source: "ttft-fallback", band: {spread: 0.57}}}, fleet: fleetLim};
  const BL = ctx.panelLimit(fleetLim, roles);
  check("dev 15: the binding role's band, not decode's", BL.band === "±57 %" && !/decode/.test(BL.source), JSON.stringify(BL));
  // PAGE-AUDIT-9q dev 17: the banner names every bucket no count meets.
  const bi = fn(ctx, "pvBanner")({refused: [{role: "decode", reason: "TargetNearFloor", buckets: 1}], summary: {unreachable: ["2026-12-12T16:15:00Z"], unresolved: ["2026-12-12T16:20:00Z", "2026-12-12T16:25:00Z"]}}, null, null) || [];
  check("dev 17: the banner names the unreachable and unresolved buckets by time, in words", bi.some(i => /16:15 UTC/.test(i.head) && /no replica count meets/.test(i.head)) &&
    bi.some(i => /16:20, 16:25 UTC/.test(i.head)) && !bi.some(i => /\(TargetNearFloor\)/.test(i.head)), JSON.stringify(bi.map(i => i.head)));
  // The reason is on the banner itself, not only in its hover.
  check("dev 17: the floor items say why on the banner", bi.filter(i => i.kind === "floor").length === 2 &&
    bi.filter(i => i.kind === "floor").every(i => /lowest TPOT measured/.test(i.hint || "")), JSON.stringify(bi.filter(i => i.kind === "floor").map(i => i.hint)));
  check("dev 12: a token count from 100 up is whole", typeof ctx.panelTokens === "function" && ctx.panelTokens(1057) === "1,057" && ctx.panelTokens(4716.04) === "4,716" && ctx.panelTokens(42.25) === "42.3");
  check("dev 12: the O shape box is whole", vm.runInContext("PANEL_TIE_DEFS.O.fmt(1057)", ctx) === "1,057");
});

// Coordinator MUST-FIX 5: a slider's grid starts at its live value, so a
// first touch does not move the load; the hit slider marks the hits the
// window measured and says when it is outside them.
await section("slider grid and hit range", async () => {
  const v = {lambda: 5.904, I: 109791, h: 0.9367, O: 1057};
  const wi = {v: Object.assign({}, v), live: Object.assign({}, v), limits: ctx.panelTieLimits(v), locks: {}, last: null, hitRange: [0.917, 0.957]};
  for (const k of ["lambda", "U", "C", "G", "I"]) {
    const s = fn(ctx, "pvSliderView")(wi, k);
    const snapped = s.min + Math.round((s.value - s.min) / s.step) * s.step;
    check(`slider ${k}: the live value sits on the grid`, Math.abs(snapped - s.value) <= 1e-6 * Math.max(1, Math.abs(s.value)), `${s.value} snaps to ${snapped} (min ${s.min}, step ${s.step})`);
  }
  const h = fn(ctx, "pvSliderView")(wi, "h");
  check("hit slider: marks the measured hits", h.band && h.band.lo > 0 && h.band.hi < 1 && /measured 91\.7–95\.7 %/.test(h.note), JSON.stringify(h));
  const out = fn(ctx, "pvSliderView")(Object.assign({}, wi, {v: Object.assign({}, v, {h: 0.5})}), "h");
  check("hit slider: off the measured hits it says the TTFT is refused or extrapolated", out.off && /outside the hits measured/.test(out.note), out.note);
  check("hit slider: the band is drawn", /class="hitband"/.test(fn(ctx, "pvSliderHTML")(h) || ""));
  // The page's CSP refuses an inline style attribute: the band's edges are
  // set on the element's style object (pvHitBand), never in the markup.
  check("hit slider: no inline style attribute in the markup", !/ style="/.test(fn(ctx, "pvSliderHTML")(h) || ""), fn(ctx, "pvSliderHTML")(h));
  const props = {}, cls = new Set();
  const inp = {classList: {toggle: (c, on) => { if (on) cls.add(c); else cls.delete(c); }}, style: {setProperty: (k, v) => { props[k] = v; }}};
  fn(ctx, "pvHitBand")(inp, {lo: 0.917, hi: 0.957});
  check("hit slider: the band's edges are set on the element", cls.has("hitband") && props["--blo"] === "91.7%" && props["--bhi"] === "95.7%", JSON.stringify(props));
  check("hit range: read off the window's buckets", JSON.stringify(fn(ctx, "pvHitRange")({traffic: [{lambda: 1, h: 0.93}, {lambda: 2, h: 0.95}, {lambda: 0, h: 0.1}]})) === "[0.93,0.95]");
});

// The What-if tracks span the day: with an evening O of 200 the O slider
// stopped at 800 (four times live) while the morning measured 1,100, so the
// client could not ask "what if the morning traffic returns". Each of
// lambda, I and O spans at least what the window's buckets measured, a
// value may be typed past the track, a value outside what was measured is
// warned of beside the answer, and a value the planner does not take says
// why, never clamped in silence.
await section("what-if day range and typed values", async () => {
  const t0 = Date.parse("2026-12-12T06:00:00Z") / 1000;
  const row = (i, lambda, I, O) => ({t: t0 + i * 300, lambda, I, h: 0.5, O, samples: 10, provided: {prefill: 2, decode: 4},
    start: new Date((t0 + i * 300) * 1000).toISOString().replace(".000Z", "Z")});
  // Morning busy and long, evening quiet and short: the live point is the
  // evening's last bucket.
  const wl = {step: 300, t0, t1: t0 + 4 * 300, traffic: [row(0, 12, 9000, 1100), row(1, 8, 5000, 700), row(2, 3, 2500, 300), row(3, 2, 2000, 200)]};
  const wIn = {inputsId: "widay", model: "m", namespace: "ns", source: {kind: "recording", name: "r"},
    fleet: {prefill: {replicas: 2}, decode: {replicas: 4}}, policy: {headroom: 0.85},
    observed: {promptTokens: {value: 2000}, prefixHitRate: {value: 0.5}, outputTokens: {value: 200}},
    terms: [{name: "maxModelLen", value: 16384}]};
  const wi = fn(ctx, "pvWiStart")(wl, wIn);
  check("day range: the What-if starts at the evening's O 200", wi && wi.v.O === 200 && wi.v.lambda === 2, wi && JSON.stringify(wi.v));
  const L = (wi && wi.limits) || {};
  check("day range: the O track reaches the day's max (1,100 at a live 200)", L.O && L.O[1] >= 1100, JSON.stringify(L.O));
  const sO = wi ? fn(ctx, "pvSliderView")(wi, "O") : null;
  check("day range: the O slider's max is the day's max or more", sO && sO.max >= 1100, sO && `min ${sO.min} max ${sO.max}`);
  check("day range: the lambda track reaches the morning's 12 r/s (live 2)", L.lambda && L.lambda[1] >= 12, JSON.stringify(L.lambda));
  check("day range: the I track reaches the morning's 9,000 (live 2,000)", L.I && L.I[1] >= 9000, JSON.stringify(L.I));
  check("day range: the G track follows lambda and O", L.G && L.G[1] >= 12 * 1100 - 1e-9, JSON.stringify(L.G));
  check("day range: the U track follows lambda and I", L.U && L.U[1] >= 12 * 9000 - 1e-9, JSON.stringify(L.U));
  const toMorning = wi ? panelTieMove(wi.v, "O", 1100, wi.locks, wi.limits) : null;
  check("day range: moving O to 1,100 is not stopped at a limit", toMorning && toMorning.v && toMorning.v.O === 1100 && !toMorning.stopped,
    toMorning && JSON.stringify({v: toMorning.v, why: toMorning.why}));
  check("day range: before a day plan the track is live/10 to 4x live", JSON.stringify(ctx.panelTieLimits({lambda: 2, I: 2000, h: 0.5, O: 200}).O) === "[20,800]",
    JSON.stringify(ctx.panelTieLimits({lambda: 2, I: 2000, h: 0.5, O: 200}).O));

  // Typed beside the slider, on the page.
  const pending = [];
  const d = domContext((m, p, b, s) => new Promise((res, rej) => { pending.push({m, p, b, s, res, rej}); }));
  d.doc.getElementById("pvrp").closest = () => ({hidden: false});
  d.c.__in = wIn;
  d.c.__live = wl;
  vm.runInContext("pv.inputs = __in; pv.live = __live; pv.tab = 'whatif'; pv.slo = {ttftStat: 'p90', ttftT: 3, tpotStat: 'mean', tpotT: 0.011}; pv.wi = pvWiStart(__live, __in);", d.c);
  const entry = (k, text) => vm.runInContext(`typeof pvEntry === "function" ? (pvEntry(${JSON.stringify(k)}, ${JSON.stringify(text)}), true) : false`, d.c);
  const sliders = () => d.doc.getElementById("pvsliders").innerHTML || "";
  const extrap = () => d.doc.getElementById("pvwextrap");
  vm.runInContext("pvRenderWhatIf()", d.c);
  check("typed: each of lambda, I and O has a typed box", ["lambda", "I", "O"].every(k => sliders().includes(`data-entry="${k}"`)) && !sliders().includes(`data-entry="h"`),
    sliders().slice(0, 200));
  check("typed: no inline style attribute in the markup", !/ style="/.test(sliders()));
  check("typed: at the live point no extrapolation is warned of", extrap().hidden === true, extrap().textContent);
  const typed5000 = entry("O", "5,000");
  check("typed: O 5,000, past the slider, is taken", typed5000 && d.pv.wi.v.O === 5000, JSON.stringify(d.pv.wi.v));
  check("typed: the O track widens to hold it", d.pv.wi.limits.O[1] >= 5000 && d.pv.wi.limits.G[1] >= d.pv.wi.v.lambda * 5000 - 1e-9, JSON.stringify(d.pv.wi.limits));
  const p5000 = vm.runInContext("pvPrice()", d.c);
  const asked = pending[pending.length - 1];
  check("typed: O 5,000 is priced (POST v1/plan with outputTokens 5000)", asked && asked.p === "v1/plan" && asked.b.traffic.mix && asked.b.traffic.mix.outputTokens === 5000,
    asked && JSON.stringify(asked.b.traffic));
  if (asked) asked.res({ttft: {statistic: "p90", line: {curve: [], atRate: {figure: {value: 2.1}}}}, tpot: {statistic: "mean", curve: [], atRate: {figure: {value: 0.012}}},
    limits: {fleet: {value: 3, binding: ["decode"]}, prefill: {value: 7}, decode: {value: 3}}});
  await p5000;
  check("typed: the answer lands beside the sliders", /2\.1 s|2\.10 s/.test(d.doc.getElementById("pvwkpis").innerHTML), d.doc.getElementById("pvwkpis").innerHTML.slice(0, 200));
  check("typed: past the measured O a warning says extrapolated, with the range", extrap().hidden === false &&
    /O 5,000 tok\/req is beyond the measured range \(200\.\.1,100\): extrapolated/.test(extrap().textContent), extrap().textContent);
  check("typed: the tie holds after a typed value (C + U = λ·I, G = λ·O)", vm.runInContext("pvCheckErr(pv.wi.v) < 1e-9 && panelTieWithin(panelTied(pv.wi.v), pv.wi.limits)", d.c));
  // A token slider moved after the typed value still moves, by the tie.
  const g0 = d.pv.wi.v.lambda * d.pv.wi.v.O;
  vm.runInContext("pvMove('G', 0.5 * pv.wi.v.lambda * pv.wi.v.O)", d.c);
  check("typed: G moved after it moves by the tie, O held (locked)", d.pv.wi.v.O === 5000 && near(d.pv.wi.v.lambda * d.pv.wi.v.O, 0.5 * g0, 1e-9) && !(d.pv.wi.last && d.pv.wi.last.stopped),
    JSON.stringify({v: d.pv.wi.v, why: d.pv.wi.last && d.pv.wi.last.why}));
  // The G move halved lambda (G = λ·O, O locked): back to the live rate.
  entry("lambda", "2");
  entry("O", "700");
  check("typed: back inside the measured range the warning goes", d.pv.wi.v.O === 700 && d.pv.wi.v.lambda === 2 && extrap().hidden === true, extrap().textContent);
  entry("lambda", "40");
  check("typed: lambda past the measured rate warns too", d.pv.wi.v.lambda === 40 && /λ 40\.0 r\/s is beyond the measured range \(2\.0\.\.12\.0\)/.test(extrap().textContent), extrap().textContent);
  entry("lambda", "2");
  // Refused, with a visible reason under its own box, and nothing moved.
  // shown is the text drawn in key's message under its box, unescaped.
  const shown = k => {
    const m = new RegExp(`id="pvs-${k}-err" role="alert">([^<]*)<`).exec(sliders());
    return m ? m[1].replace(/&quot;/g, "\"").replace(/&#39;/g, "'").replace(/&amp;/g, "&") : "";
  };
  const before = JSON.stringify(d.pv.wi.v);
  entry("O", "abc");
  check("invalid: a word is refused with why, nothing moved", JSON.stringify(d.pv.wi.v) === before && /^O: "abc" is not a number$/.test(shown("O")) &&
    /id="pvs-O-n"[^>]*aria-invalid="true"/.test(sliders()), JSON.stringify(d.pv.wi.v) + " | " + shown("O"));
  entry("O", "");
  check("invalid: an empty box asks for a number", JSON.stringify(d.pv.wi.v) === before && shown("O") === "O: type a number", shown("O"));
  entry("O", "2000000");
  check("invalid: past the planner's limit says so, not clamped", JSON.stringify(d.pv.wi.v) === before && /O 2,000,000 tokens is over the most the planner takes, 1,048,576 tokens/.test(shown("O")), shown("O"));
  entry("lambda", "0");
  check("invalid: a zero rate says the least the planner takes", JSON.stringify(d.pv.wi.v) === before && /λ 0\.00 r\/s is under the least the planner takes, 0\.01 r\/s/.test(shown("lambda")), shown("lambda"));
  entry("I", "16000");
  check("invalid: I + O past the context window (maxModelLen) says so", JSON.stringify(d.pv.wi.v) === before &&
    /I \+ O = 16,700 tokens is past the engines' context window \(16,384 tokens, maxModelLen\)/.test(shown("I")), shown("I"));
  entry("I", "15000");
  check("typed: I + O within the context window is taken, past the slider", d.pv.wi.v.I === 15000 && d.pv.wi.limits.I[1] >= 15000 && !/aria-invalid="true"/.test(sliders()),
    JSON.stringify(d.pv.wi.v));
  // Without a context window known, I + O is bounded by the planner alone.
  check("typed: no context window known, I + O is not refused for it", (fn(ctx, "panelTieEntry")("I", "100000", {I: 2000, O: 200}, null) || {}).x === 100000);
  check("typed: the warning's element is on the page", /id="pvwextrap"[^>]*hidden/.test(fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8")));
});

// Leftover 6. The What-if chart caps its scale as the Live chart does and
// marks what is over it, never a flat line along the top.
await section("what-if scale", async () => {
  const curve = [1, 4, 7, 10, 13, 16].map((rate, i) => ({rate, figure: {value: [0.4, 0.6, 0.9, 2, 8, 20][i]}}));
  const plan = {ttft: {statistic: "p90", line: {curve, atRate: {figure: {value: 2}}, atTarget: {rate: {value: 8}}}}, tpot: null, limits: {fleet: {value: 8}}};
  const v = {lambda: 10, I: 1000, h: 0.5, O: 200};
  const wi = {v, live: v, fleet: {prefill: 1, decode: 1}, liveFleet: {prefill: 1, decode: 1}, ttftAxis: "U", tpotAxis: "G"};
  const c = fn(ctx, "pvWiChart")({kind: "ttft", wi, slo: {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05}, plan, sugPlan: null, livePlan: plan, mode: "requests",
    sizeFleet: null, yFrozen: null}) || {};
  check("wi scale: capped at 3x the target, not the 20 s point", c.yMax > 0 && c.yMax <= 3, c.yMax);
  check("wi scale: the points over it are marked off scale", c.offScale >= 1 && /off this scale/.test(c.markup || ""), JSON.stringify({off: c.offScale}));
  const d = ((c.markup || "").match(/data-series="ttft-set" d="([^"]*)"/) || [])[1] || "";
  const flat = [...d.matchAll(/[ML][0-9.-]+,([0-9.]+)/g)].filter(m => Math.abs(+m[1] - 14) < 0.05).length;
  check("wi scale: no point of the curve is drawn on the top edge", d.length > 0 && flat === 0, d.slice(0, 200));
});

// Leftover 9. The What-if Max requests note is plain words; the server's
// reasoning is its hover.
await section("max requests note", async () => {
  const lim = {refused: {reason: "TargetBelowFloor"}, binding: ["prefill"], estimate: {value: 15.4, bound: "atMost", source: "bound", band: {wide: true},
    reason: "the model refused it (TargetBelowFloor); the lower of the roles' limits: the prefill limit binds; no operating-point cap: a refused knee leaves none"}};
  const plan = {ttft: {statistic: "p90", line: {curve: [], atRate: {figure: {value: 2}}}}, tpot: null, limits: {fleet: lim}};
  const v = {lambda: 10, I: 1000, h: 0.5, O: 200};
  const cards = fn(ctx, "pvWiKpis")(plan, {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05}, {v, fleet: {prefill: 1, decode: 1}}, null, {}) || [];
  const m = cards.find(c => c.label === "Max requests at SLO") || {};
  const seen = String(m.noteHTML != null ? m.noteHTML : m.note || "").replace(/<[^>]*>/g, "");
  check("max note: no developer prose on the card", seen.length > 0 && !/lower of the roles|operating-point|refused knee|\(fallback\)|TargetBelowFloor/.test(seen), seen);
  check("max note: says it is an estimate, why, and what sets it", /^at most, an estimate: the TTFT target is below the TTFT at zero load/.test(seen) && /too uncertain to plan on/.test(seen) &&
    /prefill sets this limit/.test(seen), seen);
  check("max note: the server's reasoning is the hover", /title="[^"]*lower of the roles/.test(m.noteHTML || ""), m.noteHTML);
});

// Leftover 10. At about 1265 px the four traffic charts are one row, the
// window's span and a legend's entries do not wrap.
await section("layout at 1265 px", async () => {
  const css = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.css"), "utf8").replace(/\r/g, "");
  check("1265: four traffic charts a row, two by two under 1180 px", /\.tgrid \{ display: grid; grid-template-columns: repeat\(4, minmax\(0, 1fr\)\);/.test(css) &&
    /@media \(max-width: 1180px\) \{ \.tgrid \{ grid-template-columns: repeat\(2, minmax\(0, 1fr\)\); \} \}/.test(css));
  check("1265: the window's span does not wrap", /\.pmtabs > \.muted \{[^}]*white-space: nowrap/.test(css));
  check("1265: a legend entry does not wrap inside itself", /\.legend > span \{[^}]*white-space: nowrap/.test(css));
});

// Leftover 12. One live-point rule, lengths sent untouched are the start
// bucket's, and the self-check is said once.
await section("one live point, plain assumptions", async () => {
  const t0 = Date.parse("2026-01-05T10:00:00Z") / 1000;
  const row = (i, lambda, n) => ({t: t0 + i * 300, lambda, I: 1000, h: 0.4, O: 300, samples: n, provided: {decode: 4}, suggested: {decode: 4}});
  const wl = {step: 300, t0, t1: t0 + 900, traffic: [row(0, 5, 20), row(1, 6, 20), row(2, 0.4, 3)], latency: []};
  const pts = ["pvLivePoint", "pvLastComplete", "panelGridLast", "panelLastComplete"].map(f => fn(ctx, f)(wl));
  check("live point: every reader takes the last complete bucket", pts.every(p => p && p.lambda === 6), pts.map(p => p && p.lambda).join(","));
  const as = fn(ctx, "pvAssume")({touched: {}}, {traffic: {mix: {outputTokens: 784}, classes: {critical: {rate: 3}}}, fleet: {decode: 2},
    slo: {ttft: {statistic: "p90", target: 1}, tpot: {statistic: "mean", target: 0.05}}}) || {};
  check("assume: lengths sent untouched are the start bucket's, not stated", /lengths from the start bucket \(input as measured, output 784 tok\/req\)/.test(as.assume || "") &&
    !/lengths stated/.test(as.assume || ""), as.assume);
  const moved = fn(ctx, "pvAssume")({touched: {O: true}}, {traffic: {mix: {outputTokens: 900}, classes: {critical: {rate: 3}}}, fleet: {decode: 2},
    slo: {ttft: {statistic: "p90", target: 1}, tpot: {statistic: "mean", target: 0.05}}}) || {};
  check("assume: a moved slider is stated", /lengths stated \(input as measured, output 900 tok\/req\)/.test(moved.assume || ""), moved.assume);
  const cav = (fn(ctx, "pvCaveats")({selfCheck: {status: "weak", line: "Self-check: tested on the last 30 min"}}, null) || []).find(c => c.kind === "selfcheck") || {};
  check("caveats: the self-check is said once", cav.text === "Self-check: weak on this window: tested on the last 30 min", cav.text);
});
// 11. The header says when the window was read and how much of it was
// held; Refresh asks the window again, and a same answer moves only the
// label; auto-refresh is offered, off.
await section("window read and refresh", async () => {
  const text = fn(ctx, "pvReadText");
  const at = Date.parse("2026-01-05T11:00:00Z");
  const full = {at: "2026-01-05T11:00:00Z", fetchedSeconds: 3600, cachedSeconds: 0};
  const held = {at: "2026-01-05T11:00:00Z", fetchedSeconds: 120, cachedSeconds: 3480, cacheAgeSeconds: 600};
  check("read: a full read says so, and when", text(full, at + 42000) === "read 42 s ago · read in full, 60 min", text(full, at + 42000));
  check("read: a held window says from cache, how old, how much fetched", text(held, at + 5000) === "read 5 s ago · from cache, 10 min old + 2 min fetched",
    text(held, at + 5000));
  check("read: from the disk cache says so", /^read 5 s ago · from cache on disk, 10 min old/.test(text(Object.assign({fromDisk: true}, held), at + 5000) || ""));
  check("read: a recording has no read", text(undefined, at) === "");

  let asked = 0;
  const answers = [];
  const d = domContext(async (m, p) => { asked++; return answers.shift(); });
  const prom = Object.assign({}, measuredIn, {inputsId: "in-1", source: {kind: "prometheus", namespace: "ns", read: full}});
  d.c.__in = prom;
  vm.runInContext("pv.sources = {prometheus: true, namespace: 'ns', namespaces: ['ns'], recordings: []}; pvSetInputs(__in);", d.c);
  check("refresh: shown on a Prometheus window", d.doc.els.pvrefresh.hidden === false && d.doc.els.pvautolabel.hidden === false);
  check("refresh: the read is in the header", /^read .* ago · read in full, 60 min$/.test(d.doc.els.pvread.textContent), d.doc.els.pvread.textContent);
  answers.push(Object.assign({}, prom, {source: {kind: "prometheus", namespace: "ns", read: held}}));
  await vm.runInContext("pvRefresh()", d.c);
  check("refresh: asks the window again", asked === 1, asked);
  check("refresh: the same inputs move only the label", /from cache, 10 min old \+ 2 min fetched/.test(d.doc.els.pvread.textContent) &&
    /nothing new to read yet/.test(d.doc.els.pvstatus.textContent), d.doc.els.pvread.textContent + " | " + d.doc.els.pvstatus.textContent);
  d.c.__rec = Object.assign({}, measuredIn, {source: {kind: "recording", name: "r.jsonl.gz"}});
  vm.runInContext("pvSetInputs(__rec);", d.c);
  check("refresh: not on a recording", d.doc.els.pvrefresh.hidden === true && d.doc.els.pvread.textContent === "");
  const html = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8").replace(/\r/g, "");
  check("refresh: the page has the button, the read label and auto-refresh, unchecked", /<button type="button" class="btn" id="pvrefresh"[^>]*>Refresh<\/button>/.test(html) &&
    /id="pvread"/.test(html) && /<input type="checkbox" id="pvauto">/.test(html) && !/id="pvauto"[^>]*checked/.test(html));
  check("refresh: auto-refresh is every 5 minutes", vm.runInContext("typeof PV_AUTO_REFRESH_MS === 'number' ? PV_AUTO_REFRESH_MS : 0", d.c) === 300000);
});

// 12. The header says which learned state the window was read from, warm
// (from when, how many cycles) or cold; Load learned state posts a saved
// state for the window's model, and says what was loaded or why it was
// refused.
await section("learned state", async () => {
  const text = typeof ctx.pvLearnedText === "function" ? ctx.pvLearnedText : () => "";
  const warm = {warm: true, from: "2026-01-05T06:00:00Z", cycles: 1200, origin: "disk", foldsAt: 240};
  check("learned: a warm state says from when and how many cycles", text(warm) === "learned state: warm from 2026-01-05 06:00 UTC, 1200 cycles", text(warm));
  check("learned: a cold state says cold", text({warm: false, from: "2026-01-05T10:00:00Z", cycles: 240}) === "learned state: cold",
    text({warm: false, from: "2026-01-05T10:00:00Z", cycles: 240}));
  check("learned: a source with none says nothing", text(undefined) === "");

  const d = domContext();
  d.c.__in = Object.assign({}, measuredIn, {source: {kind: "prometheus", namespace: "ns", learned: warm}});
  vm.runInContext("pv.sources = {prometheus: true, namespace: 'ns', namespaces: ['ns'], recordings: []}; pvSetInputs(__in);", d.c);
  check("learned: the header names the warm state", d.doc.getElementById("pvlearned").textContent === "learned state: warm from 2026-01-05 06:00 UTC, 1200 cycles",
    d.doc.getElementById("pvlearned").textContent);
  check("learned: Load learned state is shown on a Prometheus window", d.doc.getElementById("pvloadstate").hidden === false);
  d.c.__rec = Object.assign({}, measuredIn, {source: {kind: "recording", name: "r.jsonl.gz"}});
  vm.runInContext("pvSetInputs(__rec);", d.c);
  check("learned: not on a recording", d.doc.getElementById("pvloadstate").hidden === true && d.doc.getElementById("pvlearned").textContent === "");

  const posted = [];
  d.c.__post = async (path, body) => { posted.push({path, bytes: body.byteLength}); return warm; };
  d.c.__file = {name: "learned-state-ns.json.gz", arrayBuffer: async () => new Uint8Array([31, 139, 8]).buffer};
  vm.runInContext("pvPostState = (p, b) => __post(p, b); pvSetInputs(__in);", d.c);
  check("learned: shown again on a Prometheus window after a recording", d.doc.getElementById("pvloadstate").hidden === false);
  await vm.runInContext("pvLoadState(__file)", d.c);
  check("learned: the file is posted as read, for the window's model", posted.length === 1 && posted[0].path === "v1/state/import?model=m" && posted[0].bytes === 3,
    JSON.stringify(posted));
  check("learned: the status says what was loaded", /^Learned state loaded: warm from 2026-01-05 06:00 UTC, 1200 cycles; the next read/.test(d.doc.els.pvstatus.textContent) &&
    !d.doc.els.pvstatus.classList.contains("error"), d.doc.els.pvstatus.textContent);
  d.c.__post = async () => { throw new Error("400: the learned state is refused: learned from https://other.example, not this server's Prometheus"); };
  await vm.runInContext("pvLoadState(__file)", d.c);
  check("learned: a refused file says why, as an error", /refused, and the window learns cold: 400: .*not this server's Prometheus/.test(d.doc.els.pvstatus.textContent) &&
    d.doc.els.pvstatus.classList.contains("error"), d.doc.els.pvstatus.textContent);
  const html = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8").replace(/\r/g, "");
  check("learned: the page has the label, the button and a gzip file input", /id="pvlearned"/.test(html) &&
    /<button type="button" class="btn" id="pvloadstate"[^>]*>Load learned state<\/button>/.test(html) &&
    /<input type="file" id="pvstatefile" accept="[^"]*application\/gzip[^"]*" hidden>/.test(html));
});

// The final live review (2026-12-09). Each finding on its own section.
const viewSrc = fs.readFileSync(view, "utf8").replace(/\r/g, "");
const viewHTML = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8").replace(/\r/g, "");
const viewCSS = fs.readFileSync(view.replace(/panelview\.js$/, "panelview.css"), "utf8").replace(/\r/g, "");

// 1. Every "now" card reads one bucket, the last complete one, and says
// which: the KPI card read "Prefill 5 → 2" while the replica note and the
// Why card read the newest, partial bucket's "Serving 5, Planned 5".
await section("one bucket on every card", async () => {
  const t0 = Date.parse("2026-01-05T10:00:00Z") / 1000;
  const row = (i, n, plan, ctl) => ({t: t0 + i * 300, lambda: 7.6, samples: n, provided: {prefill: 5, decode: 11}, running: {prefill: 5, decode: 11},
    planned: plan, needed: plan, suggested: plan, controller: ctl, planner: {prefill: 13, decode: 13}});
  const live = {step: 300, t0, t1: t0 + 900, controller: true, latency: [], traffic: [
    row(0, 20, {prefill: 4, decode: 11}, {prefill: 4, decode: 11}),
    row(1, 20, {prefill: 2, decode: 11}, {prefill: 2, decode: 11}),
    row(2, 3, {prefill: 5, decode: 11}, {prefill: 5, decode: 11})]};
  const slo = {ttftStat: "p90", ttftT: 3.1, tpotStat: "mean", tpotT: 0.012};
  const cards = fn(ctx, "pvKpis")(live, slo, {}, null, true) || [];
  const pre = cards.find(c => /^Prefill/.test(c.label)) || {};
  check("bucket: the prefill card reads the last complete bucket", pre.value === "5" && pre.after === "→ 2", JSON.stringify(pre));
  check("bucket: the replica card names it", /10:05–10:10 UTC/.test(pre.note || ""), pre.note);
  const rate = cards.find(c => c.label === "Request rate") || {};
  check("bucket: the rate card names it, in words", rate.note === "measured, 10:05–10:10 UTC", rate.note);
  const note = fn(ctx, "pvRepNote")(live, "prefill") || "";
  check("bucket: the replica chart's note reads the same bucket", /^At 10:05–10:10 UTC: Serving 5, Planned 2: /.test(note), note);
  const why = fn(ctx, "pvWhy")(live, {fleet: {prefill: {replicas: 5}, decode: {replicas: 11}}}) || [];
  const wpre = (why.find(r => r.k === "Prefill") || {}).v || "", wb = (why.find(r => r.k === "Bucket") || {}).v || "";
  check("bucket: the Why card's role reads the same bucket", wpre === note, wpre + " | " + note);
  check("bucket: the Why card says which bucket, and that it is the last complete one", /^10:05–10:10 UTC, the last complete one/.test(wb), wb);
  const pvc = (why.find(r => r.k === "Planner vs controller") || {}).v || "";
  check("bucket: planner vs controller at the same bucket", /^prefill: controller 2, planner 13;/.test(pvc), pvc);
});

// 2. The What-if placeholder hides once the tab loads: .waiting's flex
// overrode the hidden attribute.
await section("hidden wins", async () => {
  check("hidden: [hidden] is display none on every element of /panel", /\[hidden\] \{ display: none !important; \}/.test(viewCSS) ||
    /\.waiting\[hidden\] \{ display: none/.test(viewCSS));
});

// 3. The cycle chart's chip says what it is: the controller replayed
// offline, not the deployed controller's output.
await section("passive wording", async () => {
  const P = vm.runInContext("typeof PANEL_PASSIVE === 'string' ? PANEL_PASSIVE : ''", ctx);
  check("passive: the chip says replayed from the measured window, not applied", P === "Controller recommendation (replayed from the measured window; not applied)", P);
  const lab = fn(ctx, "panelPassiveLabel");
  check("passive: on a recording it says the recording", /replayed from the recording; not applied/.test(lab({sourceKind: "recording"}) || "") &&
    lab({sourceKind: "prometheus"}) === P, lab({sourceKind: "recording"}));
});

// 4. No internal jargon on screen: API fields, endpoints, codes and the
// relative error of the identities move to words or to "Details for
// developers".
await section("operator wording", async () => {
  const cards = fn(ctx, "pvKpis")({traffic: [{t: 0, lambda: 7.6, provided: {decode: 11}, suggested: {decode: 11}}], latency: [], step: 300},
    {ttftStat: "p90", ttftT: 1, tpotStat: "mean", tpotT: 0.05}, {}, null, false) || [];
  check("jargon: no API field on the rate card", cards.length > 0 && !/dayplan|rate\.mean/.test(cards[0].note || ""), cards[0] && cards[0].note);
  const PVT = vm.runInContext("typeof PV_TRAFFIC === 'object' ? PV_TRAFFIC : {}", ctx);
  const srcs = Object.values(PVT).flat().map(s => s.source);
  check("jargon: the traffic charts' sources are words", srcs.length === 8 && srcs.every(s => !/dayplan|\[\]/.test(s)), srcs.join(" | "));
  check("jargon: no chart note names an API field", !/class="chartnote">[^`]*(dayplan|controllerCycles|POST \/v1)/.test(viewSrc));
  const htmlOut = viewHTML.replace(/<details[\s\S]*?<\/details>/g, "");
  check("jargon: the page names no endpoint outside Details for developers", !/POST \/v1|GET v1|v1\/state/.test(htmlOut), (htmlOut.match(/.{0,40}(POST \/v1|GET v1).{0,40}/) || [""])[0]);
  check("jargon: the footer is in a collapsed Details for developers", /<details class="devdetails[^"]*" id="pvdev">\s*<summary>Details for developers<\/summary>\s*<p id="pvfoot"><\/p>/.test(viewHTML));
  check("jargon: the footer's grammar reads", !/'s \(dayplan buckets/.test(viewSrc) && /Needed and Planned come from the /.test(viewSrc));
  check("jargon: what was sent to the planner is under Details for developers", /<summary>Details for developers<\/summary>` \+\s*`<div><b>Sent to the planner:<\/b> POST \/v1\/plan/.test(viewSrc));
  check("jargon: no Re-priced status", !/Re-pric(ed|ing) the candidate fleets at the latest bucket's suggested fleet/.test(viewSrc));
  const ct = fn(ctx, "pvCheckText")({lambda: 2, I: 1000, h: 0.5, O: 200}) || "", cd = fn(ctx, "pvCheckDetail")({lambda: 2, I: 1000, h: 0.5, O: 200}) || "";
  check("jargon: the sliders' check is words, the relative error its hover", /^The seven sliders agree/.test(ct) && !/1e-15|relative/.test(ct) && /1e-15/.test(cd), ct + " | " + cd);
  const fbFig = panelFigureText(panelProvenance({refused: {reason: "PastLowerBoundKnee"}, estimate: {value: 2.33, source: "ttft-fallback", band: {spread: 0.57}}}, "ttft", {}));
  // 9q review m5: the per-rank law fallback is no trend: "TTFT fallback
  // estimate", said a fallback once.
  check("jargon: a TTFT fallback estimate is said in words", !/ttft-fallback|PastLowerBoundKnee|trend/.test(fbFig.chip + fbFig.note + fbFig.source) && /TTFT fallback estimate/.test(fbFig.chip),
    JSON.stringify(fbFig));
  const viaFig = panelFigureText(panelProvenance({value: 2.33, estimate: {value: 2.33, source: "ttft-fallback", band: {spread: 0.57}}}, "ttft", {}));
  // The fallback's figure carries its value as the figure's too, and is
  // still the fallback's: named as one, in words (audit row 10).
  check("jargon: no 'classic via ttft-fallback'", viaFig.chip === "TTFT fallback estimate", viaFig.chip);
  const dec = panelFigureText(panelProvenance({value: 0.011, estimate: {value: 0.011, source: "decode-fallback-line", band: {spread: 0.39}}}, "tpot", {}));
  check("jargon: no 'decode-fallback-line'", !/decode-fallback-line/.test(dec.chip) && /decode trend estimate/.test(dec.chip), dec.chip);
  const abst = panelFigureText(panelProvenance({value: 2}, "ttft", {models: {ttft: {model: "", reason: "classic: v2nl-line without modes abstained (fit window under 12h0m0s: too short for its own checks)"}}}));
  check("jargon: no 'v2nl-line without modes abstained'", !/v2nl-line|12h0m0s/.test(abst.why) && /experimental TTFT model abstained \(fit window under 12 h/.test(abst.why), abst.why);
  const lim = panelLimit({refused: {reason: "PastLowerBoundKnee"}, estimate: {value: 2.77, source: "bound", bound: "atLeast", reason: "the model refused it (PastLowerBoundKnee); read off the steps"}});
  check("jargon: no 'PastLowerBoundKnee' in a limit's note, the code kept apart", !/PastLowerBoundKnee/.test(lim.note || "") && lim.reason === "PastLowerBoundKnee", JSON.stringify(lim));
  const rl = {controller: true, replayed: true, sourceKind: "prometheus", traffic: [], replay: {set: "", status: "caughtUp"}};
  const rn = panelControllerReplicasNote(rl);
  check("jargon: no '(X before the share and limits, Y after)'", !/X before the share/.test(rn), rn);
  check("jargon: no 'dayplan controllerCycles[]' on the cycle chart", !/\(dayplan controllerCycles\[\]\), where/.test(viewSrc));
});

// 5. Export learned state beside Load learned state: GET
// v1/state/export with the window's namespace and model, a 400 in words;
// an import older than the window's state asks before replacing it.
await section("export learned state", async () => {
  check("export: the button sits beside Load learned state", /id="pvloadstate"[^>]*>Load learned state<\/button>\s*<button type="button" class="btn" id="pvexportstate"[^>]*>Export learned state<\/button>/.test(viewHTML));
  const path = fn(ctx, "pvExportPath")({namespace: "ns", model: "zai-org/GLM-5.3"});
  check("export: the window's namespace and model", path === "v1/state/export?namespace=ns&model=zai-org%2FGLM-5.3", path);
  const d = domContext();
  d.c.__in = Object.assign({}, measuredIn, {source: {kind: "prometheus", namespace: "ns"}});
  vm.runInContext("pv.sources = {prometheus: true, namespace: 'ns', namespaces: ['ns'], recordings: []}; pvSetInputs(__in);", d.c);
  check("export: shown on a Prometheus window", d.doc.els.pvexportstate && d.doc.els.pvexportstate.hidden === false);
  const saved = [];
  d.c.__saved = saved;
  vm.runInContext("pvFetchState = async () => ({blob: {size: 3}, name: 'learned-state-ns.json.gz'}); pvSaveFile = (b, n) => __saved.push(n);", d.c);
  await vm.runInContext("pvExportState()", d.c);
  check("export: the file is saved under the server's name", saved.length === 1 && saved[0] === "learned-state-ns.json.gz" &&
    /^Learned state saved as learned-state-ns\.json\.gz/.test(d.doc.els.pvstatus.textContent), d.doc.els.pvstatus.textContent);
  vm.runInContext("pvFetchState = async () => { throw pvStateError(400, 'Bad Request', {error: 'no learned state of namespace ns yet: read its live window first'}); };", d.c);
  await vm.runInContext("pvExportState()", d.c);
  check("export: a 400 says the server's reason in words", d.doc.els.pvstatus.textContent ===
    "Could not export the learned state: no learned state of namespace ns yet: read its live window first (the server answered 400)" &&
    d.doc.els.pvstatus.classList.contains("error"), d.doc.els.pvstatus.textContent);

  const posted = [];
  const warm = {warm: true, from: "2026-01-05T06:00:00Z", cycles: 1200};
  d.c.__posted = posted;
  d.c.__warm = warm;
  d.c.__file = {name: "old.json.gz", arrayBuffer: async () => new Uint8Array([31, 139, 8]).buffer};
  const older = "the file is older than the window's learned state";
  d.c.__older = older;
  vm.runInContext("pvPostState = async (p) => { __posted.push(p); if (__posted.length === 1) throw pvStateError(409, 'Conflict', {error: __older}); return __warm; };" +
    "pvConfirm = () => false;", d.c);
  await vm.runInContext("pvLoadState(__file)", d.c);
  check("import: an older file is not loaded unless confirmed", posted.length === 1 && /^Kept the current learned state: the file is older/.test(d.doc.els.pvstatus.textContent),
    JSON.stringify(posted) + " | " + d.doc.els.pvstatus.textContent);
  posted.length = 0;
  vm.runInContext("pvConfirm = (m) => { __asked = m; return true; };", d.c);
  await vm.runInContext("pvLoadState(__file)", d.c);
  check("import: the warning is asked, with the server's words", /older than the window's learned state/.test(vm.runInContext("typeof __asked === 'string' ? __asked : ''", d.c)));
  check("import: confirmed, it is posted again with the confirmation", posted.length === 2 && posted[1] === "v1/state/import?model=m&confirm=1" &&
    /^Learned state loaded: warm from/.test(d.doc.els.pvstatus.textContent), JSON.stringify(posted) + " | " + d.doc.els.pvstatus.textContent);
});

// A rolling update (live-1600, 16:55): 4/8 serve, 1 prefill and 1 decode
// starting, while the deployment settles at 5/10. The cards say how many of
// how many serve and how many start, the grid prices the settled fleet
// beside the one serving, and Headroom gives both, labelled, with how many
// more the plan needs at the rate. A count saturated at the rate reads
// "saturated", never a number.
await section("rollout", async () => {
  const slo = {ttftStat: "p90", ttftT: 3, tpotStat: "mean", tpotT: 0.011};
  const day = {step: 300, buckets: [{start: "2026-12-12T16:55:00Z", samples: 20, status: "sized", rate: {mean: 5.904, p95: 6.3, max: 6.5},
    sizedRate: 6.3011, sizedFor: "p95", actual: {prefill: 4, decode: 8}, notServing: {prefill: 1, decode: 1}, settled: {prefill: 5, decode: 10},
    needed: {prefill: 4, decode: 9}, flags: ["BelowSettled"]}]};
  const lv = panelLive(day, null, {});
  const row = lv.traffic[0];
  check("rollout: the live row carries the settled fleet and the replicas starting", row.settled && row.settled.decode === 10 && row.notServing && row.notServing.decode === 1,
    JSON.stringify(row));
  const fleets = panelGridFleets(row.provided, row.suggested, true, null, undefined, row.settled);
  check("rollout: the grid prices the settled fleet, labelled, beside the one serving", fleets.some(x => x.key === "5/10" && x.labels.includes("settled")) &&
    fleets.some(x => x.key === "4/8" && x.labels.includes("provided")), JSON.stringify(fleets.map(x => [x.key, x.labels])));
  const plan = (limit, saturatedFrom) => ({ttft: {statistic: "p90", line: {atRate: {figure: {value: 2.65}}}},
    tpot: {statistic: "mean", atRate: {figure: {value: 0.011, flags: []}},
      curve: saturatedFrom ? [{rate: 1, figure: {value: 0.01, flags: []}}, {rate: saturatedFrom, figure: {value: 0.015, flags: ["RefusedSaturated"]}}] : []},
    limits: {fleet: {value: limit}}});
  const readGrid = async price => {
    let g = null;
    await fn(ctx, "panelReadGrid")({ask: async (m, path, body) => price(body.fleet), planBase: {inputsId: "x"}, hasPrefill: true, ctx: {},
      current: () => true, grid: x => { g = x; }}, lv);
    return g;
  };
  const grid = await readGrid(f => f.prefill === 5 && f.decode === 10 ? plan(6.55) : f.prefill === 4 && f.decode === 8 ? plan(5.863) : plan(6));
  const cards = pvKpis(lv, slo, {}, grid, true) || [];
  const head = cards.find(c => c.label === "Headroom") || {};
  check("rollout: Headroom is at what serves, and gives the headroom at the settled fleet, labelled", head.value === "-7" &&
    /during a rolling update or restart: 8 of 10 decode, 4 of 5 prefill serving; headroom at the settled 5\/10 would be \+4 %/.test(head.note || ""), JSON.stringify(head));
  check("rollout: below the settled fleet that covers the sized rate, the card says so, not \"needs 1 more\"",
    /^short while replicas start: the settled 5\/10 covers the sized rate \(the planner needs 4\/9\) · /.test(head.note || ""), head.note);
  const wider = panelLive({step: 300, buckets: [Object.assign({}, day.buckets[0], {needed: {prefill: 4, decode: 11}})]}, null, {});
  const wHead = (pvKpis(wider, slo, {}, grid, true) || []).find(c => c.label === "Headroom") || {};
  check("rollout: a need past the settled fleet is counted beyond it, the planner's, at the sized rate",
    /^short at this rate: the planner needs 1 more decode beyond the settled 5\/10 at the sized rate · /.test(wHead.note || ""), wHead.note);
  const dec = cards.find(c => c.label === "Decode replicas") || {};
  check("rollout: the decode card says 8 of 10 serving and 1 starting, the count left at 8", dec.value === "8" &&
    /^8 of 10 serving: rolling update or restart, 1 starting · /.test(dec.note || ""), JSON.stringify(dec));
  const pre = cards.find(c => c.label === "Prefill replicas") || {};
  check("rollout: and the prefill card 4 of 5", pre.value === "4" && /^4 of 5 serving: rolling update or restart, 1 starting · /.test(pre.note || ""), JSON.stringify(pre));

  // Saturated: decode cannot keep up at the rate.
  const sat = panelGridRow({key: "4/3", fleet: {prefill: 4, decode: 3}, labels: []}, plan(2.2, 6.0), 6.3011, {});
  check("saturated: a count saturated at the rate reads saturated, with no limit", sat.saturated === true && sat.maxText === "saturated" && sat.max == null &&
    /^saturated at 6\.3/.test(sat.verdict), JSON.stringify({s: sat.saturated, m: sat.maxText, v: sat.verdict}));
  const past = panelGridRow({key: "4/3", fleet: {prefill: 4, decode: 3}, labels: []}, plan(2.2, 7.8), 6.3011, {});
  check("saturated: not where saturation starts past the rate (D=3 at 6.3 r/s saturates at 7.8)", !past.saturated && past.max === 2.2, JSON.stringify(past.verdict));
  const satGrid = await readGrid(f => f.prefill === 4 && f.decode === 8 ? plan(5.863, 6.0) : plan(6.55));
  const satHead = (pvKpis(lv, slo, {}, satGrid, true) || []).find(c => c.label === "Headroom") || {};
  check("saturated: the Headroom card says saturated, not a percentage", satHead.value === "saturated" && satHead.unit === "" &&
    /saturated at 6\.3/.test(satHead.note || "") && /headroom at the settled 5\/10 would be \+4 %/.test(satHead.note || ""), JSON.stringify(satHead));

  // Off a rollout: no settled fleet, no words of one, and a negative
  // headroom still says the shortfall.
  const steady = panelLive({step: 300, buckets: [Object.assign({}, day.buckets[0], {settled: undefined, notServing: undefined, flags: []})]}, null, {});
  const sGrid = await (async () => {
    let g = null;
    await fn(ctx, "panelReadGrid")({ask: async () => plan(5.863), planBase: {inputsId: "x"}, hasPrefill: true, ctx: {}, current: () => true, grid: x => { g = x; }}, steady);
    return g;
  })();
  const sCards = pvKpis(steady, slo, {}, sGrid, true) || [];
  const sHead = sCards.find(c => c.label === "Headroom") || {};
  check("steady: no settled row priced, no rollout words", !sGrid.rows.some(r => r.cand.labels.includes("settled")) && !/rolling update/.test(sHead.note || "") &&
    /^short at this rate: the planner needs 1 more decode at the sized rate · /.test(sHead.note || ""), JSON.stringify(sHead));
  const sDec = sCards.find(c => c.label === "Decode replicas") || {};
  // PAGE-AUDIT-9q dev 2: a source with no controller plans nothing, so the
  // arrow is to the planner's need.
  check("steady: the decode card has no serving words", /^serving → needed at your SLO/.test(sDec.note || ""), JSON.stringify(sDec));
  check("dev 2: the card is Why Planned ≠ Serving", /Why Planned ≠ Serving/.test(fs.readFileSync(view.replace(/panelview\.js$/, "panelview.html"), "utf8")));
});

// 6. While the window is read: the readout's bar moves, the Model list
// says reading, and every card says what is read and for how long.
await section("loading UI", async () => {
  check("loading: the cards' line is what is read and m:ss", fn(ctx, "pvLoadingShort")("Reading the Prometheus window", 125) === "Reading the Prometheus window · 2:05");
  const d = domContext(() => new Promise(() => {}));
  vm.runInContext("pv.sources = {prometheus: true, namespace: 'ns', namespaces: ['ns'], recordings: []}; pvLoad({source: {kind: 'prometheus', namespace: 'ns'}});", d.c);
  check("loading: each card says what is read and the time", (d.doc.els.pvkpis.innerHTML.match(/Reading the Prometheus window · 0:0\d/g) || []).length === 5,
    d.doc.els.pvkpis.innerHTML.slice(0, 300));
  check("loading: the readout is a moving bar, not an empty grey box", /class="pvbar" role="progressbar"/.test(d.doc.els.pvreadout.innerHTML), d.doc.els.pvreadout.innerHTML);
  check("loading: the bar is animated, and still under reduced motion", /\.pvbar > span \{[^}]*animation: pvbar/.test(viewCSS) && /@keyframes pvbar/.test(viewCSS) &&
    /prefers-reduced-motion/.test(viewCSS));
  check("loading: the Model list says reading", /<option>reading…<\/option>/.test(d.doc.els.pvmodel.innerHTML) && /id="pvmodel"[^>]*><option>reading…<\/option>/.test(viewHTML),
    d.doc.els.pvmodel.innerHTML);
  const d2 = domContext(() => new Promise(() => {}));
  d2.c.__in = Object.assign({}, measuredIn, {source: {kind: "prometheus", namespace: "ns"}});
  vm.runInContext("pv.sources = {prometheus: true, namespace: 'ns', namespaces: ['ns'], recordings: []}; pvSetInputs(__in); pvReadLive();", d2.c);
  check("loading: after the inputs, the cards say the day plan is read", (d2.doc.els.pvkpis.innerHTML.match(/Reading the day plan of the window · 0:0\d/g) || []).length === 5,
    d2.doc.els.pvkpis.innerHTML.slice(0, 300));
});
} catch (e) {
  failures.push("threw: " + (e.stack || e));
}

// The server's build shows on every panel page (GET v1/version): the Live
// and What-if page (panelview.html) and the planner with its day plan
// (index.html) each have the element, start() and pvStart() fill it, and it
// reads "capacity-planner <release> · commit <short sha>" with the full
// commit and the build time in its tooltip.
try {
  const pageDir = view.replace(/panelview\.js$/, "");
  const vHTML = fs.readFileSync(pageDir + "panelview.html", "utf8");
  const iHTML = fs.readFileSync(pageDir + "index.html", "utf8");
  check("version: the Live page has the build element", /id="buildver"/.test(vHTML));
  check("version: the planner and day plan page has the build element", /id="buildver"/.test(iHTML));
  const vJS = fs.readFileSync(view, "utf8");
  const pJS = fs.readFileSync(pageDir + "planner.js", "utf8");
  check("version: the Live page fills it on start", /async function pvStart\(\) \{[^}]*showBuildVersion\(document\)/.test(vJS));
  check("version: the planner page fills it on start", /async function start\(\) \{[^}]*showBuildVersion\(document\)/.test(pJS));
  const vc = vm.createContext({URLSearchParams});
  vm.runInContext(fs.readFileSync(scen, "utf8"), vc, {filename: scen});
  const full = "22d7b7658fd9aba678ccccaa9a125bd7a808e217";
  const asked = [];
  vc.api = async (method, path) => {
    asked.push(method + " " + path);
    return {schemaVersion: 1, build: {release: "v0.14.1", commit: full, buildTime: "2026-12-13T09:00:00Z"}};
  };
  const el = {textContent: "", title: ""};
  await vm.runInContext("showBuildVersion", vc)({getElementById: id => id === "buildver" ? el : null});
  check("version: it reads GET v1/version", asked.join() === "GET v1/version", asked.join());
  check("version: the element renders the release and the short commit", el.textContent === "capacity-planner v0.14.1 · commit 22d7b7658", el.textContent);
  check("version: the tooltip has the full commit and the build time", el.title === `commit ${full}; built 2026-12-13T09:00:00Z`, el.title);
  vc.api = async () => ({schemaVersion: 1, build: {release: "unreleased", commit: full, commitTime: "2026-12-13T07:25:46Z"}});
  await vm.runInContext("showBuildVersion", vc)({getElementById: () => el});
  check("version: no build time stamped says so, with the commit's time", el.title === `commit ${full}; build time not stamped; committed 2026-12-13T07:25:46Z`, el.title);
  vc.api = async () => { throw new Error("404"); };
  await vm.runInContext("showBuildVersion", vc)({getElementById: () => el});
  check("version: a server without the route leaves it empty", el.textContent === "" && el.title === "", el.textContent);
} catch (e) {
  failures.push("version threw: " + (e.stack || e));
}

if (failures.length) {
  console.error(`check-planner-panel: ${failures.length} failed, ${passed} passed`);
  for (const f of failures) console.error("  FAIL " + f);
  process.exit(1);
}
console.log(`check-planner-panel: ${passed} checks passed`);
