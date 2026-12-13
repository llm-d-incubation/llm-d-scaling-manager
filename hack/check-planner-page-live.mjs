// check-planner-page-live renders the capacity panel (/panel) in headless
// Chrome or Edge against a running capacity-planner server, the way a user
// sees it, and fails on every page-level deviation it finds:
//
//   (a) a figure off what the window measured, past its stated band
//   (b) two figures on the page that contradict each other
//   (c) a label that misleads (a replay shown as the plan)
//   (d) a section empty, slow or erroring
//   (e) text wrong for this window (a fixed banner, a wrong cv)
//   (f) formatting (unrounded floats, raw enum names, duplicate lines)
//   (w) What-if: a slider that does not re-price, is slow, moves a figure
//       the wrong way, shows a stale answer, or shows NaN at an edge
//
// It sends only the requests the page itself sends. It drives the Live and
// What-if tabs at three SLOs: the page's default, TTFT p90 3 s + TPOT mean
// 11 ms, and TPOT p90 12 ms.
//
// Usage:
//   node hack/check-planner-page-live.mjs --server http://127.0.0.1:18089 \
//     [--out DIR] [--browser PATH] [--max-wait 1500] [--slow 60] [--no-whatif]
// --server is required: it names no default, so it never reaches a server
// nobody asked it to. hack/check-planner-scenarios.sh checks its syntax
// always, and runs it where PLANNER_PAGE_LIVE_SERVER names a server.
// Exit 0 only with no deviation; the report is DIR/report.json and stdout.
import {spawn} from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const arg = (k, d) => { const i = process.argv.indexOf("--" + k); return i > 0 ? process.argv[i + 1] : d; };
const flag = k => process.argv.includes("--" + k);
const server = (arg("server", "") || "").replace(/\/$/, "");
if (!server) { console.error("usage: node hack/check-planner-page-live.mjs --server URL [--out DIR] ..."); process.exit(2); }
const out = arg("out", path.join(os.tmpdir(), "page-live-" + Date.now()));
const maxWait = +arg("max-wait", 1500) * 1000;
const slowS = +arg("slow", 60);
const browsers = [arg("browser", ""), "C:/Program Files/Google/Chrome/Application/chrome.exe",
  "C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe", "/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser"].filter(Boolean);
const browser = browsers.find(b => fs.existsSync(b));
if (!browser) { console.error("no Chrome/Edge found; pass --browser"); process.exit(2); }
fs.mkdirSync(out, {recursive: true});
const progress = s => { fs.appendFileSync(path.join(out, "progress.log"), new Date().toISOString() + " " + s + "\n"); console.log(s); };

// ---- browser over CDP ----
const sleep = ms => new Promise(r => setTimeout(r, ms));
const port = 9300 + Math.floor(Math.random() * 600);
const prof = fs.mkdtempSync(path.join(os.tmpdir(), "pagelive-"));
const proc = spawn(browser, ["--headless=new", "--remote-debugging-port=" + port, "--user-data-dir=" + prof, "--window-size=1600,1200",
  "--no-first-run", "--no-default-browser-check", "about:blank"], {stdio: "ignore"});
let targets = [];
for (let i = 0; i < 100 && !targets.length; i++) { try { targets = (await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()).filter(t => t.type === "page"); } catch {} if (!targets.length) await sleep(200); }
const ws = new WebSocket(targets[0].webSocketDebuggerUrl);
await new Promise(r => ws.onopen = r);
let seq = 0;
const pend = new Map(), net = new Map(), consoleLog = [];
ws.onmessage = e => {
  const m = JSON.parse(e.data);
  if (m.id && pend.has(m.id)) { pend.get(m.id)(m); pend.delete(m.id); return; }
  const p = m.params || {};
  if (m.method === "Network.requestWillBeSent") net.set(p.requestId, {url: p.request.url.replace(server, ""), method: p.request.method, body: p.request.postData, t0: p.timestamp, w0: Date.now()});
  else if (m.method === "Network.responseReceived") { const r = net.get(p.requestId); if (r) r.status = p.response.status; }
  else if (m.method === "Network.loadingFinished" || m.method === "Network.loadingFailed") {
    const r = net.get(p.requestId);
    if (r) { r.t1 = p.timestamp; r.done = true; r.ms = Math.round((p.timestamp - r.t0) * 1000); if (p.errorText) r.error = p.errorText + (p.canceled ? " (canceled)" : ""); r.canceled = !!p.canceled; }
  } else if (m.method === "Runtime.exceptionThrown") consoleLog.push("exception: " + (p.exceptionDetails.exception?.description || p.exceptionDetails.text));
  else if (m.method === "Runtime.consoleAPICalled" && (p.type === "error" || p.type === "warning")) consoleLog.push(p.type + ": " + p.args.map(a => a.value ?? a.description).join(" "));
};
const send = (method, params = {}) => new Promise(r => { const i = ++seq; pend.set(i, r); ws.send(JSON.stringify({id: i, method, params})); });
const ev = async expr => {
  const r = await send("Runtime.evaluate", {expression: expr, returnByValue: true, awaitPromise: true});
  if (r.result?.exceptionDetails) return {__error: r.result.exceptionDetails.exception?.description || r.result.exceptionDetails.text};
  return r.result?.result?.value;
};
await send("Network.enable");
await send("Runtime.enable");
await send("Page.enable");

const api = () => [...net.values()].filter(r => /^\/v1\//.test(r.url));
const pending = () => api().filter(r => !r.done);
const T0 = Date.now();
const since = () => ((Date.now() - T0) / 1000).toFixed(0) + "s";
// idle waits until no API request is on the wire for quiet ms.
async function idle(quiet = 6000, cap = maxWait) {
  const start = Date.now();
  let q = 0;
  while (Date.now() - start < cap) {
    q = pending().length ? 0 : q + 500;
    if (q >= quiet) return Date.now() - start;
    await sleep(500);
  }
  return -1;
}

// ---- deviations ----
const devs = [];
const dev = (cls, where, shows, want, rank) => { devs.push({cls, where, shows: String(shows).slice(0, 400), want, rank: rank || 3}); fs.writeFileSync(path.join(out, "deviations.json"), JSON.stringify(devs, null, 1)); };
const ID_TEXT = `(()=>{document.querySelectorAll('#pm details').forEach(d=>d.open=true);const t=i=>{const e=document.getElementById(i);return e?(e.hidden?'':e.innerText):null};` +
  `return {all:t('pm'),kpis:t('pvkpis'),caveats:t('pvcaveats'),status:t('pvstatus'),banner:t('pvbanner'),ttft:t('pvlat-ttft'),tpot:t('pvlat-tpot'),` +
  `repP:t('pvrep-prefill'),repD:t('pvrep-decode'),grid:t('pvgrid'),cap:t('pvcap'),why:t('pvwhy'),chip:t('pvchip'),wiwait:t('pvwiwait'),wkpis:t('pvwkpis'),` +
  `need:t('pvneed'),wcharts:t('pvwcharts'),assume:t('pvassume'),caption:t('pvcaption')}})()`;
const snap = async tag => { const s = await ev(ID_TEXT); fs.writeFileSync(path.join(out, tag + ".txt"), s.all || ""); return s; };

// textChecks are the checks every rendered state gets: (d) errors, (e) and
// (f) text, (b) the cv the banner names against the one assumed.
function textChecks(tag, s) {
  const all = s.all || "";
  for (const m of all.matchAll(/[^\n]*(Failed to fetch|Could not [a-z]+|could not size|NaN|undefined|Infinity)[^\n]*/g)) dev("d", tag, m[0], "no error, NaN or undefined on the page", 1);
  const floats = [...new Set([...all.matchAll(/[^\n]{0,40}\b\d+\.\d{5,}\b[^\n]{0,20}/g)].map(m => m[0]))];
  for (const f of floats) dev("f", tag, f, "a figure at 2-3 significant figures", 5);
  const enums = new Set([...all.matchAll(/\b(notRun|notScored|[A-Z][a-z]+(?:[A-Z][a-z0-9]+){2,})\b/g)].map(m => m[1]).filter(w => !/^(GLM|NVIDIA|DeepGEMM)/.test(w)));
  if (enums.size) dev("f", tag, [...enums].join(", "), "plain words, not the API's enum names", 5);
  // A line said twice: "Assumed: router X (--router-config)" beside "Router X".
  const lines = (s.caveats || "").split("\n").map(l => l.trim()).filter(Boolean);
  const norm = l => l.replace(/^assumed:\s*/i, "").replace(/\s*\(--[a-z-]+\)\s*$/, "").toLowerCase();
  const seen = new Map();
  let dup = 0, ex = "";
  for (const l of lines) { const k = norm(l); if (seen.has(k)) { dup++; ex = ex || l; } else seen.set(k, l); }
  if (dup) dev("f", tag + " caveats", `${dup} caveat line(s) repeated, e.g. "${ex}"`, "each caveat once", 4);
  const cav = /(\d+) caveats on these figures/.exec(all);
  if (cav && +cav[1] > 25) dev("f", tag + " caveats", cav[0], "a short list: router-config lines folded into one", 5);
  // cv: the banner's against the assumption's.
  const cvs = [...new Set([...all.matchAll(/\bcv (\d+(?:\.\d+)?)/g)].map(m => m[1]))];
  if (cvs.length > 1) dev("b", tag, "prompt cv shown as " + cvs.join(" and "), "one prompt cv", 2);
  // reads high and reads low in one banner, or a fixed factor.
  const hi = /reads high[^.]*?worst ([\d.]+)x/.exec(all), lo = /reads low[^.]*?worst (\d+)% under/.exec(all);
  if (hi && lo) dev("e", tag + " banner", hi[0] + " ... " + lo[0], "one direction, the one this window's measured TTFT shows", 2);
  if (/Self-check notRun|Self-check not run/.test(all)) dev("e", tag + " caveats", (/[^\n]*Self-check not ?[Rr]un[^\n]*/.exec(all) || [""])[0], "a self-check that ran on this window, or why not in one line", 2);
}

// trust compares, per bucket, the measured TTFT and TPOT with the figure
// predicted at Serving at the measured load (atMeasured) and with the
// planner's check, and returns the table.
const TRUST = `(()=>{const L=pv.live, at=pv.at||{}; if(!L) return null; const rows=[];
  for (const r of L.traffic) { const lat=L.latency.find(x=>x.t===r.t)||{ttft:{},tpot:{}};
    const one=(k,s)=>{const m=lat[k][s]; const own=s===(k==='ttft'?pv.slo.ttftStat:pv.slo.tpotStat); const a=own?panelAtFigure(at[r.t],'atMeasured',k):null, run=own?panelAtFigure(at[r.t],'running',k):null;
      const pv0=f=>f?panelFigValue(f):null; return {meas:m?m.measured:null, check:m?pv0(m.predicted):null, band:m&&m.predicted&&m.predicted.estimate&&m.predicted.estimate.band?m.predicted.estimate.band.spread:null, atMeasured:pv0(a), atRunning:pv0(run)}};
    rows.push({start:r.start, lambda:r.lambda, running:r.running, planned:r.planned, needed:r.needed, ttftP90:one('ttft','p90'), ttftMean:one('ttft','mean'), tpotMean:one('tpot','mean'), tpotP90:one('tpot','p90')}); }
  return rows; })()`;

function trustChecks(tag, rows) {
  if (!rows || !rows.length) { dev("d", tag, "no per-bucket latency rows", "the window's buckets", 2); return; }
  const stats = {};
  for (const k of ["ttftP90", "ttftMean", "tpotMean", "tpotP90"]) {
    const e = rows.map(r => r[k]).filter(x => x && x.meas > 0 && (x.atMeasured > 0 || x.check > 0))
      .map(x => ({err: ((x.atMeasured ?? x.check) - x.meas) / x.meas, band: x.band}));
    if (!e.length) continue;
    const errs = e.map(x => x.err).sort((a, b) => a - b);
    stats[k] = {n: errs.length, median: errs[Math.floor(errs.length / 2)], min: errs[0], max: errs[errs.length - 1], under: errs.filter(x => x < 0).length};
    const outBand = e.filter(x => Math.abs(x.err) > (x.band > 0 ? x.band : 0.25)).length;
    if (outBand > e.length / 2) dev("a", `${tag} ${k}`, `predicted vs measured off by more than the band in ${outBand} of ${e.length} buckets (median ${(100 * stats[k].median).toFixed(0)}%)`,
      "within the stated band in most buckets", 1);
  }
  return stats;
}

// ---- 1. load ----
progress("loading " + server + "/panel with " + path.basename(browser));
await send("Page.navigate", {url: server + "/panel"});
let firstKpi = -1;
for (let i = 0; i < maxWait / 1000; i++) {
  const k = await ev(`(document.getElementById('pvkpis')||{}).innerText||''`);
  if (k && k.length > 30) { firstKpi = (Date.now() - T0) / 1000; break; }
  await sleep(1000);
}
progress("first KPIs at " + firstKpi + "s");
if (firstKpi < 0 || firstKpi > slowS) dev("d", "Live KPIs", firstKpi < 0 ? "never drawn" : `first drawn at ${firstKpi.toFixed(0)} s`, `under ${slowS} s`, 1);
// What-if before the window is read: what the user sees on clicking it early.
await ev(`document.getElementById('pvtab-whatif').click()`);
const early = await snap("0-whatif-early");
await ev(`document.getElementById('pvtab-live').click()`);
const settle = await idle(8000, 3 * slowS * 1000);
progress("live idle after " + since() + (settle < 0 ? " (never idle)" : ""));
if (settle < 0) dev("d", "Live", "requests still on the wire after " + (3 * slowS) + " s: " + pending().map(r => r.url).join(", "), "settled", 1);
const loadS = (Date.now() - T0) / 1000;
if (loadS > 3 * slowS) dev("d", "Live (all sections)", `settled at ${loadS.toFixed(0)} s, ${api().filter(r => r.url === "/v1/plan").length} plans sent`, `under ${3 * slowS} s`, 2);

const pvStat = s => s || "mean";
const SLOS = [
  {tag: "default"},
  {tag: "ttft-p90-3s-tpot-mean-11ms", ttft: 3000, ts: "p90", tpot: 11, ps: "mean"},
  {tag: "tpot-p90-12ms", tpot: 12, ps: "p90"},
];
const report = {server, browser, firstKpiS: firstKpi, loadS, slos: {}, whatif: {}, network: null};
for (const slo of SLOS) {
  if (slo.ttft || slo.tpot) {
    await ev(`(()=>{const s=(i,v)=>{const e=document.getElementById(i);e.value=v;e.dispatchEvent(new Event('change'))};` +
      (slo.ttft ? `s('pvttft','${slo.ttft}');s('pvttftstat','${slo.ts}');` : "") + (slo.tpot ? `s('pvtpot','${slo.tpot}');s('pvtpotstat','${slo.ps}');` : "") + `})()`);
    await sleep(1500);
    const w = await idle(8000, 3 * slowS * 1000);
    progress(`SLO ${slo.tag}: idle after ${w} ms`);
    if (w < 0 || w > slowS * 3000) dev("d", "Live after SLO " + slo.tag, `re-priced in ${w < 0 ? "never" : (w / 1000).toFixed(0) + " s"}`, `under ${3 * slowS} s`, 2);
  }
  const tag = "live " + slo.tag;
  const s = await snap("live-" + slo.tag);
  textChecks(tag, s);
  const busy = /[^\n]*(reading the rest of the window|pricing the provided fleet|Re-pricing|pricing the plan at the running count)[^\n]*/.exec((s.status || "") + "\n" + (s.kpis || ""));
  if (busy) dev("d", tag + " status/KPIs", `still "${busy[0].slice(0, 160)}" at ${since()}`, "every KPI priced", 1);
  for (const [k, v] of Object.entries({kpis: s.kpis, "TTFT chart": s.ttft, "TPOT chart": s.tpot, "prefill replicas": s.repP, "decode replicas": s.repD, grid: s.grid, "per-replica capacity": s.cap, "why": s.why})) {
    if (v == null || v.trim().length < 15 || /^(pricing|reading|sizing)/i.test(v.trim())) dev("d", tag + " " + k, JSON.stringify((v || "").slice(0, 80)), "drawn once the window is read", 2);
  }
  // (c) Planned from a replay, or the planner's count as "planned".
  const kp = s.kpis || "";
  if (/running → planned/.test(kp) && /replayed/.test(kp + (s.repD || ""))) dev("c", tag + " replica KPIs", (/[^\n]*→ \d+[^\n]*\n[^\n]*/.exec(kp) || [""])[0], "a replay labelled as one, never as the plan of a client that runs no autoscaler", 1);
  if (/running → planned/.test(kp) && /planner \(controller not on this source\)/.test(kp)) dev("c", tag + " replica KPIs", "\"running → planned\" on the planner's count: " + (/Decode replicas\n\d+\n→ \d+/.exec(kp) || [""])[0].replace(/\n/g, " "), "\"needed at the SLO\", not \"planned\": nothing plans on this source", 2);
  // (b) the KPI's measured TTFT against the target line's measured TTFT.
  const day = await ev(`JSON.stringify((pv.day&&pv.day.buckets||[]).map(b=>({start:b.start,needed:b.needed,unmet:b.unmet&&b.unmet.reason,unmetFlags:b.unmet&&b.unmet.flags||[],unmetRole:b.unmetRole,flags:b.flags,tpotFloor:b.tpotFloor})))`);
  const buckets = JSON.parse(day || "[]");
  const sum = JSON.parse(await ev(`JSON.stringify((pv.day&&pv.day.summary)||{})`) || "{}");
  // A slot unmet under the TPOT floor is one the planner cannot size, not a
  // slot left blank: it is accepted where the day plan's summary lists it
  // (unreachable or unresolved) and the page says why in words. A count
  // given as a bound there ("at least N") is a follow-up.
  const listed = new Set([...(sum.unreachable || []), ...(sum.unresolved || [])]);
  const worded = /not reachable by adding replicas|below the measured TPOT floor|cannot be resolved|cannot tell|cannot be told met or missed|cannot resolve|within the measurement error of the lowest TPOT/i.test(s.all);
  const unans = buckets.filter(b => (b.unmet || !b.needed) && !(b.unmet && listed.has(b.start) && worded));
  if (unans.length) dev("d", tag + " day plan", `${unans.length} of ${buckets.length} slots with no answer: ` + unans.map(b => b.start.slice(11, 16) + " " + (b.unmet || "none")).join(", "), "an answer, or a bound, in every slot", 1);
  // A percentile TPOT refused as below the floor: the floor is mean x R_q, and R_q reads the
  // histogram bucket at its upper edge, so it is an upper bound, never a floor (PAGE-AUDIT-9q #1).
  // A slot the histogram cannot resolve (TPOTPercentileUnresolved) or one
  // near the floor (TargetNearFloor) is said as such, not as unreachable.
  const floored = buckets.filter(b => b.unmet === "TargetBelowFloor" && b.unmetRole === "decode" && !(b.unmetFlags || []).includes("TPOTPercentileUnresolved"));
  if (floored.length && /p50|p90|p95|p99/.test(pvStat(slo.ps))) dev("e", tag + " day plan", `${floored.length} slot(s) refused TargetBelowFloor at TPOT ${slo.ps} ${slo.tpot} ms: ` + floored.map(b => b.start.slice(11, 16)).join(", "),
    "a percentile floor read from a histogram bucket is an upper bound: say the percentile is not resolvable inside the bucket", 1);
  const described = (s.all.match(/not reachable by adding replicas|below the measured TPOT floor/g) || []).length;
  if (floored.length && !described) dev("d", tag + " day plan", `${floored.length} slot(s) refused with no words on the page`, "each refused slot says why", 1);
  const rows = await ev(TRUST);
  fs.writeFileSync(path.join(out, "trust-" + slo.tag + ".json"), JSON.stringify(rows, null, 1));
  const st = trustChecks(tag, rows);
  // (e) a "reads high" banner where this window reads low.
  if (st && st.ttftP90 && st.ttftP90.median < -0.1 && /reads high/.test(s.all)) dev("e", tag + " caveat banner", (/[^\n]*reads high[^\n]*/.exec(s.all) || [""])[0].slice(0, 200),
    `this window: TTFT p90 predicted ${(100 * st.ttftP90.median).toFixed(0)}% vs measured (median over ${st.ttftP90.n} buckets)`, 1);
  report.slos[slo.tag] = {trust: st, unanswered: unans.length, buckets: buckets.length};

  // ---- 2. What if at this SLO ----
  await ev(`document.getElementById('pvtab-whatif').click()`);
  const w0 = Date.now();
  await idle(4000, 2 * slowS * 1000);
  const ws0 = await snap("whatif-" + slo.tag);
  const wiMs = Date.now() - w0;
  textChecks("what-if " + slo.tag, ws0);
  if (!ws0.wkpis || ws0.wkpis.trim().length < 20) dev("d", "what-if " + slo.tag + " KPIs", JSON.stringify((ws0.wiwait || ws0.wkpis || "").slice(0, 120)), "the live point priced", 1);
  if (wiMs > slowS * 1000) dev("d", "what-if " + slo.tag, `priced in ${(wiMs / 1000).toFixed(0)} s`, `under ${slowS} s`, 2);
  // At the live point the What-if must reproduce the Live tab's figure at
  // the same fleet: the grid's "provided" row.
  const same = await ev(`(()=>{const g=pv.grid&&pv.grid.rows?pv.grid.rows.find(r=>r.cand.labels.includes('provided')&&r.plan):null;const a=(p,k)=>{const f=p?pvAtRate(p,k):null;return f?panelFigValue(f.figure||f):null};
    return {wi:{ttft:a(pv.plan,'ttft'),tpot:a(pv.plan,'tpot'),fleet:pv.wi&&pv.wi.fleet,rate:pv.wi&&pv.wi.v.lambda}, grid:g?{ttft:a(g.plan,'ttft'),tpot:a(g.plan,'tpot'),fleet:g.cand.fleet,rate:pv.grid.rate}:null}})()`);
  report.whatif[slo.tag] = {start: same, ms: wiMs};
  const twoRates = same && same.grid && same.grid.rate > 0 && Math.abs(same.grid.rate - same.wi.rate) > 0.005 * same.grid.rate;
  if (twoRates && !/as the Live tab prices it/.test(ws0.all || ""))
    dev("b", "what-if " + slo.tag + " vs Live grid", `What-if at ${same.wi.rate} r/s, the Live grid at ${same.grid.rate} r/s, with no word on the page`, "one rate, or the page says why they differ", 1);
  if (same && same.grid && same.wi.ttft != null && !twoRates) {
    for (const k of ["ttft", "tpot"]) if (same.grid[k] != null && Math.abs(same.wi[k] - same.grid[k]) > 0.02 * same.grid[k])
      dev("b", "what-if " + slo.tag + " vs Live grid", `${k} ${same.wi[k]} on What-if vs ${same.grid[k]} on the Live grid, same fleet ${JSON.stringify(same.wi.fleet)}`, "one figure for one fleet on every tab", 1);
  }
  if (slo.tag === "ttft-p90-3s-tpot-mean-11ms") report.whatif.graphs = await graphsStay();
  if (!flag("no-whatif") && slo.tag === "ttft-p90-3s-tpot-mean-11ms") report.whatif.sweep = await sweep();
  if (!flag("no-whatif") && slo.tag === "ttft-p90-3s-tpot-mean-11ms") report.whatif.dayMax = await dayMaxO();
  await ev(`document.getElementById('pvreset').click()`);
  await idle(3000);
  await ev(`document.getElementById('pvtab-live').click()`);
}

// graphsStay moves each What-if control one step (the two SLO target
// thumbs on the charts, by key and by pointer, and every slider) with the
// graphs scrolled into view, and checks that the graphs stay drawn while
// the move is priced, that the page does not jump, and that the graphs are
// drawn again once the answer lands. A move that replaced the graphs with a
// wait note closed them under the user's pointer.
async function graphsStay() {
  const res = [];
  const STATE = `(()=>{const b=document.getElementById('pvwcharts');const hi=id=>{const e=document.getElementById(id);return e?Math.round(e.getBoundingClientRect().height):-1};
    return {svgs:b.querySelectorAll('svg').length,y:Math.round(window.scrollY),h:{kpis:hi('pvwkpis'),inputs:hi('pvinputstitle')>=0?Math.round(document.getElementById('pvinputstitle').closest('section').getBoundingClientRect().height):-1,graphs:hi('pvwcharts'),page:Math.round(document.documentElement.scrollHeight)},
    fleet:pv.wi?pv.wi.fleet.prefill+'/'+pv.wi.fleet.decode:'',fresh:!!pvWiFresh(),kpis:document.getElementById('pvwkpis').innerText.replace(/\\s+/g,' ').slice(0,160),
    sig:[...b.querySelectorAll('svg')].map(s=>{let h=5381;for(const ch of s.innerHTML)h=(h*33+ch.charCodeAt(0))|0;return h}).join(',')}})()`;
  const ctrls = await ev(`[...document.querySelectorAll('#pvwiflex input[type=range]')].filter(e=>!e.closest('.field[hidden]')).map(e=>({id:e.id,min:+e.min,max:+e.max,step:+e.step,value:+e.value}))`) || [];
  const moves = [
    {name: "TTFT target thumb (key)", js: `(()=>{const t=document.querySelector('#pvwcharts .thumb[data-drag=ttft]');t.focus();t.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowUp',bubbles:true}))})()`,
      undo: `(()=>{const t=document.querySelector('#pvwcharts .thumb[data-drag=ttft]');if(t)t.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowDown',bubbles:true}))})()`},
    {name: "TPOT target thumb (key)", js: `(()=>{const t=document.querySelector('#pvwcharts .thumb[data-drag=tpot]');t.focus();t.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowUp',bubbles:true}))})()`,
      undo: `(()=>{const t=document.querySelector('#pvwcharts .thumb[data-drag=tpot]');if(t)t.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowDown',bubbles:true}))})()`},
    {name: "TTFT target thumb (pointer)", js: `(()=>{const t=document.querySelector('#pvwcharts .thumb[data-drag=ttft]');const r=t.getBoundingClientRect();const o={bubbles:true,clientX:r.x+r.width/2,clientY:r.y+r.height/2-20,pointerId:1};` +
      `t.dispatchEvent(new PointerEvent('pointerdown',o))})()`, after: `window.dispatchEvent(new PointerEvent('pointerup',{bubbles:true,pointerId:1}))`},
    ...ctrls.map(c => {
      const v = +(c.value + c.step <= c.max ? c.value + c.step : c.value - c.step).toFixed(6);
      return {name: "slider " + c.id, js: `(()=>{const e=document.getElementById('${c.id}');e.focus();e.value='${v}';e.dispatchEvent(new Event('input',{bubbles:true}))})()`};
    }),
  ];
  for (const m of moves) {
    await ev(`document.getElementById('pvwcharts').scrollIntoView({block:'start'})`);
    await idle(2000, 120000);
    const before = await ev(STATE);
    if (!before || !before.svgs) { dev("w", "graphs " + m.name, "no graphs drawn before the move", "the graphs drawn", 1); continue; }
    const err = await ev(m.js);
    const during = await ev(STATE);
    if (m.after) await ev(m.after);
    await sleep(300);
    await idle(2500, 120000);
    const after = await ev(STATE);
    const row = {move: m.name, before, during, after, err: err && err.__error};
    res.push(row);
    if (row.err) dev("w", "graphs " + m.name, row.err, "the move made", 2);
    else {
      if (!during.svgs) dev("w", "graphs " + m.name, "the graphs closed while the move was priced (no chart drawn)", "the graphs stay drawn while the move is priced", 1);
      if (Math.abs(during.y - before.y) > 40 || Math.abs(after.y - before.y) > 40) dev("w", "graphs " + m.name, `the page jumped: scrollY ${before.y} -> ${during.y} -> ${after.y}; heights ${JSON.stringify(before.h)} -> ${JSON.stringify(during.h)} -> ${JSON.stringify(after.h)}`, "the scroll position kept", 1);
      if (!after.svgs) dev("w", "graphs " + m.name, "no graphs after the answer landed", "the graphs drawn again", 1);
      else if (after.sig === before.sig) dev("w", "graphs " + m.name, `the graphs were not drawn again: fleet ${before.fleet} -> ${after.fleet}, answer fresh ${after.fresh}, cards "${before.kpis}" -> "${after.kpis}"`, "the graphs redrawn for the move", 2);
    }
    if (m.undo) await ev(m.undo);
    await ev(`document.getElementById('pvreset').click()`);
    await idle(2500, 120000);
  }
  fs.writeFileSync(path.join(out, "graphs.json"), JSON.stringify(res, null, 1));
  progress("graphs stay: " + res.map(r => `${r.move} ${r.during ? r.during.svgs : "?"}/${r.after ? r.after.svgs : "?"}`).join("; "));
  return res;
}

// sweep moves every What-if control through its range and records, for
// each move, the re-price time, the figures, whether the answer shown is
// the one for the sliders shown, and the direction each figure moved.
async function sweep() {
  const res = [];
  const READ = `(()=>{const a=(p,k)=>{const f=p?pvAtRate(p,k):null;return f?panelFigValue(f.figure||f):null};const req=pvWiRequest(pvBase(pv.inputs,pv.slo),pv.wi,pv.inputs);
    return {ttft:a(pv.plan,'ttft'),tpot:a(pv.plan,'tpot'),kpis:document.getElementById('pvwkpis').innerText.replace(/\\n/g,' | '),need:document.getElementById('pvneed').innerText.replace(/\\n/g,' | '),
      status:document.getElementById('pvstatus').innerText, req:JSON.stringify({fleet:req.fleet,traffic:req.traffic}), v:pv.wi.v, fleet:pv.wi.fleet}})()`;
  const lastPlanBody = () => { const p = api().filter(r => r.url === "/v1/plan" && r.done && !r.error).pop(); if (!p) return null; const b = JSON.parse(p.body); return JSON.stringify({fleet: b.fleet, traffic: b.traffic}); };
  const ctrls = await ev(`[...document.querySelectorAll('#pvwiflex input[type=range]')].filter(e=>!e.closest('.field[hidden]')).map(e=>({id:e.id,min:+e.min,max:+e.max,step:+e.step,value:+e.value}))`);
  progress("what-if controls: " + ctrls.map(c => `${c.id} [${c.min},${c.max}] at ${c.value}`).join("; "));
  for (const c of ctrls) {
    await ev(`document.getElementById('pvreset').click()`);
    await idle(3000);
    const span = c.max - c.min;
    const vals = [...new Set([c.min, c.min + 0.25 * span, c.value, c.min + 0.75 * span, c.max].map(v => +(Math.round(v / c.step) * c.step).toFixed(4)))].sort((a, b) => a - b);
    let prev = null;
    for (const v of vals) {
      const t0 = Date.now();
      await ev(`(()=>{const e=document.getElementById('${c.id}');e.focus();e.value='${v}';e.dispatchEvent(new Event('input',{bubbles:true}))})()`);
      await sleep(300);
      const w = await idle(2500, 120000);
      const r = await ev(READ);
      const ms = Date.now() - t0 - 2500;
      const stale = r.req !== lastPlanBody();
      const row = {ctrl: c.id, set: v, ms: w < 0 ? -1 : ms, ttft: r.ttft, tpot: r.tpot, kpis: r.kpis.slice(0, 300), need: r.need.slice(0, 200), status: r.status.slice(0, 200), stale, v: r.v, fleet: r.fleet};
      res.push(row);
      fs.writeFileSync(path.join(out, "sweep.json"), JSON.stringify(res, null, 1));
      const where = `what-if ${c.id}=${v}`;
      if (w < 0) dev("w", where, "still pricing after 120 s", "re-priced", 1);
      else if (ms > slowS * 1000) dev("w", where, `re-priced in ${(ms / 1000).toFixed(0)} s`, `under ${slowS} s`, 3);
      if (stale) dev("w", where, "the figures shown are for an older slider state", "the answer to the sliders shown", 1);
      if (/Failed to fetch|Could not|NaN|undefined/.test(r.kpis + r.need + r.status)) dev("w", where, (r.status + " " + r.kpis).slice(0, 200), "a figure, 'saturated' or 'refused'", 1);
      if (/Headroom \| saturated/.test(r.kpis) && /Predicted TPOT [a-z0-9]+ \| [\d.,]+ ms/.test(r.kpis))
        dev("w", where, "Headroom says saturated while the TPOT card shows " + (/Predicted TPOT [a-z0-9]+ \| [\d.,]+ ms/.exec(r.kpis) || [""])[0], "the TPOT card says saturated too", 2);
      if (prev) direction(c.id, prev, row);
      prev = row;
    }
    await ev(`document.getElementById('pvreset').click()`);
  }
  // Fast drag: ten moves 50 ms apart, then the last must land.
  const d = ctrls.find(c => c.id === "pvrd");
  if (d) {
    await idle(3000);
    for (let i = 0; i < 10; i++) { const v = d.min + ((i * 3) % (d.max - d.min + 1)); await ev(`(()=>{const e=document.getElementById('pvrd');e.value='${v}';e.dispatchEvent(new Event('input',{bubbles:true}))})()`); await sleep(50); }
    await sleep(300);
    await idle(3000, 120000);
    const r = await ev(READ);
    const stale = r.req !== lastPlanBody();
    res.push({ctrl: "pvrd fast drag", set: r.fleet.decode, stale, ttft: r.ttft, tpot: r.tpot});
    if (stale) dev("w", "what-if fast drag of decode", "after the drag the figures are an older move's", "the last move's answer", 1);
  }
  return res;
}

// dayMaxO moves the O slider to the most O the window's buckets measured
// (the morning's, from an evening start) and checks it gets there and is
// priced; then types twice that beside it, past the slider, and checks it
// is priced with the warning that it is beyond the measured range.
async function dayMaxO() {
  const READ = `(()=>{const x=document.getElementById('pvwextrap');return {v:pv.wi&&pv.wi.v,fresh:!!pvWiFresh(),kpis:document.getElementById('pvwkpis').innerText.replace(/\\n/g,' | '),
    extrap:x&&!x.hidden?x.innerText:'',err:[...document.querySelectorAll('#pvsliders .serr')].map(e=>e.innerText).join(' ')}})()`;
  await ev(`document.getElementById('pvreset').click()`);
  await idle(3000);
  const day = await ev(`(()=>{const os=((pv.live&&pv.live.traffic)||[]).filter(r=>r.lambda>0&&r.O>0).map(r=>r.O);const e=document.getElementById('pvs-O');
    return {max:os.length?Math.max(...os):null,live:pv.wi&&pv.wi.live.O,sliderMax:e?+e.max:null,step:e?+e.step:null}})()`);
  const res = {day};
  if (!day || !(day.max > 0)) { dev("w", "what-if O to the day's max", "no bucket measured O", "a window with O", 2); return res; }
  if (!(day.sliderMax >= day.max)) dev("w", "what-if O to the day's max", `the O slider stops at ${day.sliderMax}; the window measured O up to ${day.max} (live ${day.live})`, "the slider spans the day's measured O", 1);
  await ev(`(()=>{const e=document.getElementById('pvs-O');e.focus();e.value='${day.max}';e.dispatchEvent(new Event('input',{bubbles:true}))})()`);
  await sleep(300);
  const w1 = await idle(2500, 120000);
  const atMax = await ev(READ);
  res.atMax = atMax;
  if (w1 < 0) dev("w", "what-if O = " + day.max, "still pricing after 120 s", "re-priced", 1);
  if (!atMax || !atMax.v || Math.abs(atMax.v.O - day.max) > Math.max(1, day.step)) dev("w", "what-if O = " + day.max, `O is ${atMax && atMax.v && atMax.v.O}`, "O at the day's max", 1);
  if (!atMax || !atMax.fresh || /NaN|undefined|Could not/.test(atMax.kpis)) dev("w", "what-if O = " + day.max, (atMax && atMax.kpis || "").slice(0, 200), "an answer for O at the day's max", 1);
  const typed = Math.round(2 * day.max);
  await ev(`(()=>{const e=document.getElementById('pvs-O-n');e.focus();e.value='${typed}';e.dispatchEvent(new Event('change',{bubbles:true}));e.blur()})()`);
  await sleep(300);
  const w2 = await idle(2500, 120000);
  const past = await ev(READ);
  res.typed = past;
  if (w2 < 0) dev("w", "what-if O typed " + typed, "still pricing after 120 s", "re-priced", 1);
  if (!past || !past.v || past.v.O !== typed) dev("w", "what-if O typed " + typed, `O is ${past && past.v && past.v.O}; ${past && past.err}`, "O at the typed value, past the slider", 1);
  else if (!past.fresh || /NaN|undefined|Could not/.test(past.kpis)) dev("w", "what-if O typed " + typed, (past.kpis || "").slice(0, 200), "an answer for the typed O", 1);
  if (past && !/beyond the measured range .*extrapolated/.test(past.extrap || "")) dev("w", "what-if O typed " + typed, `warning: "${past.extrap}"`, "beyond the measured range: extrapolated", 1);
  await ev(`document.getElementById('pvreset').click()`);
  fs.writeFileSync(path.join(out, "daymax.json"), JSON.stringify(res, null, 1));
  progress(`what-if O to the day's max ${day.max} (live ${day.live}, slider max ${day.sliderMax}): O ${atMax && atMax.v && atMax.v.O}; typed ${typed}: O ${past && past.v && past.v.O}, ${past && past.extrap}`);
  return res;
}

// direction says a move moved each figure the way the physics does: more
// decode never raises TPOT, more prefill never raises TTFT, more rate,
// input or output never lowers either, more hit never raises TTFT.
function direction(id, a, b) {
  const up = (x, y) => x != null && y != null && y > x * 1.005;
  const dn = (x, y) => x != null && y != null && y < x / 1.005;
  const moved = k => b.v[k] - a.v[k];
  const bad = [];
  if (id === "pvrd" && up(a.tpot, b.tpot)) bad.push("more decode raised TPOT");
  if (id === "pvrp" && up(a.ttft, b.ttft)) bad.push("more prefill raised TTFT");
  const sat = r => /Predicted TTFT [^|]*\| saturated/.test(r.kpis || "");
  if (moved("lambda") > 0 && b.fleet.decode === a.fleet.decode && !sat(b) && (dn(a.ttft, b.ttft) || dn(a.tpot, b.tpot))) bad.push("more rate lowered a latency");
  if (id === "pvs-h" && moved("h") > 0 && moved("I") === 0 && up(a.ttft, b.ttft)) bad.push("more hit raised TTFT");
  if (id === "pvs-O" && moved("O") > 0 && moved("lambda") === 0 && dn(a.tpot, b.tpot)) bad.push("longer output lowered TPOT");
  // More uncached input a request (I up at the same hit, or U up at the
  // same rate) never lowers TTFT.
  if ((id === "pvs-I" || id === "pvs-U") && moved("lambda") === 0 && b.v.I * (1 - b.v.h) > a.v.I * (1 - a.v.h) * 1.005 && !sat(b) && dn(a.ttft, b.ttft)) bad.push("more uncached input lowered TTFT");
  // A figure that disappears (null) where the one before had a value, with
  // no word on the page, is checked by textChecks; here: a value that
  // stays fixed across a 2x move is a bound, not a prediction.
  if (!sat(a) && !sat(b) && a.ttft != null && a.ttft === b.ttft && Math.abs(moved("lambda")) + Math.abs(moved("I")) > 0 && b.v.lambda * b.v.I > 1.5 * a.v.lambda * a.v.I) bad.push("TTFT did not move across a 1.5x load move (a bound shown as a figure)");
  for (const w of bad) dev("w", `what-if ${id} ${a.set} -> ${b.set}`, `${w}: TTFT ${a.ttft} -> ${b.ttft}, TPOT ${a.tpot} -> ${b.tpot}`, "the direction the physics gives", 2);
}

// ---- network: failures and slow requests ----
const calls = api();
report.network = calls.map(r => ({url: r.url, status: r.status, ms: r.ms, error: r.error}));
for (const r of calls) {
  if (r.error && !r.canceled) dev("d", "request " + r.method + " " + r.url, r.error + " after " + r.ms + " ms", "an answer", 1);
  else if (r.status >= 400) dev("d", "request " + r.method + " " + r.url, "HTTP " + r.status, "an answer", 1);
}
const byUrl = {};
for (const r of calls) { (byUrl[r.url] ||= []).push(r.ms || 0); }
report.requests = Object.fromEntries(Object.entries(byUrl).map(([u, ms]) => [u, {n: ms.length, maxMs: Math.max(...ms), p50Ms: ms.sort((a, b) => a - b)[Math.floor(ms.length / 2)]}]));
report.console = consoleLog;
for (const l of consoleLog) dev("d", "console", l, "no script error", 2);
report.early = (early.wiwait || "").slice(0, 200);

devs.sort((a, b) => a.rank - b.rank);
report.deviations = devs;
fs.writeFileSync(path.join(out, "report.json"), JSON.stringify(report, null, 1));
console.log(`\n${devs.length} deviation(s) on ${server}/panel (report ${path.join(out, "report.json")})`);
for (const d of devs) console.log(`[${d.cls}] r${d.rank} ${d.where}: ${d.shows}\n      want: ${d.want}`);
ws.close();
proc.kill();
process.exit(devs.length ? 1 : 0);
