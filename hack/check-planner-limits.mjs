// Runs the capacity planner page's hero, Fleet bar and headroom line
// (internal/whatifapi/page/planner.js: renderLimits, barWords) on plans
// whose fleet limit and headroom the model refused, with and without the
// estimates the server sets on them (limits.fleet.estimate,
// limits.chosen.headroom.estimate, docs/guides/capacity-planner/api.md,
// "Limit estimates"). With one, the page prints it in r/s, as the API gives
// it; without one, it says what it said before. Called by
// hack/check-planner-scenarios.sh.
//
// Usage: node hack/check-planner-limits.mjs [scenario.js dayplan.js backtest.js planner.js]
import fs from "node:fs";
import vm from "node:vm";

const files = [
  process.argv[2] || "internal/whatifapi/page/scenario.js",
  process.argv[3] || "internal/whatifapi/page/dayplan.js",
  process.argv[4] || "internal/whatifapi/page/backtest.js",
  process.argv[5] || "internal/whatifapi/page/planner.js",
];

// fakeElement is a DOM element renderLimits may write to: text, HTML and
// classes are kept, so the checks read what the page put there.
function fakeElement(tag) {
  return {tagName: tag, textContent: "", innerHTML: "", className: "", hidden: false, value: "", style: {}, dataset: {}, children: [],
    classList: {set: new Set(), add(c) { this.set.add(c); }, remove(c) { this.set.delete(c); },
      toggle(c, on) { if (on === undefined ? !this.set.has(c) : on) this.set.add(c); else this.set.delete(c); }, contains(c) { return this.set.has(c); }},
    appendChild(c) { return c; }, replaceChildren() {}, querySelector() { return fakeElement("div"); }, querySelectorAll() { return []; },
    addEventListener() {}, setAttribute(k, v) { this[k] = v; }, focus() {}};
}

let byId = new Map();
const document = {getElementById(id) { if (!byId.has(id)) byId.set(id, fakeElement("div")); return byId.get(id); },
  createElement: fakeElement, createTextNode: t => Object.assign(fakeElement("#text"), {textContent: t}), addEventListener() {},
  querySelector() { return fakeElement("div"); }};
const ctx = vm.createContext({document, Option: function () { return fakeElement("option"); }, localStorage: {getItem: () => null, setItem() {}},
  location: {hash: ""}, history: {replaceState() {}}, fetch: async () => ({ok: false, status: 404, json: async () => ({})}),
  AbortController, DOMException, setTimeout, clearTimeout, setInterval, clearInterval, URLSearchParams, performance, console});
for (const f of files) vm.runInContext(fs.readFileSync(f, "utf8"), ctx, {filename: f});
const run = s => vm.runInContext(s, ctx);
// Nothing here may fetch a plan or schedule one.
run("plan = async () => {}; schedule = () => {};");
const state = run("state");

let passed = 0;
const failures = [];
function check(name, ok, detail) {
  if (ok) passed++;
  else failures.push(name + (detail === undefined ? "" : ": " + detail));
}

const refused = {refused: {reason: "PinnedDefaultB"}};
// planOf is a plan whose decode limit, fleet limit and headroom the model
// refused; fleet and head are their estimates (undefined for none).
function planOf(fleet, head) {
  return {scenario: {headroom: 0.8, fleet: {prefill: 3, decode: 6}},
    limits: {prefill: {value: 18.8}, decode: {...refused}, fleet: {...refused, estimate: fleet},
      chosen: {rate: 4.2, headroom: {...refused, estimate: head}}},
    ttft: {statistic: "p90", markers: {}, line: {target: 1, floor: {value: 0.2}, curve: []}}, tpot: {statistic: "mean", curve: []},
    marginal: {prefillPlusOne: {limit: {value: 1}, delta: {value: 0}, fleet: {prefill: 1, decode: 1}},
      decodePlusOne: {limit: {value: 1}, delta: {value: 0}, fleet: {prefill: 1, decode: 1}}}};
}
function render(p) {
  byId = new Map();
  state.inputs = {fleet: {prefill: {replicas: 3}, decode: {replicas: 6}}};
  state.plan = p;
  run("renderLimits()");
  const g = id => document.getElementById(id);
  return {fleet: g("fleet"), fleetn: g("fleetn").innerHTML, chosen: g("chosen").innerHTML, bars: g("barsdesc").textContent};
}

try {
  const fleet = {value: 18.8, unit: "r/s", source: "model", bound: "atMost", modelRefused: "PinnedDefaultB",
    band: {lo: 0, hi: 22, factor: 1.2, coverage: 0.8, calibration: "span"}};
  const head = {value: 14.6, unit: "r/s", source: "model", bound: "atMost", modelRefused: "PinnedDefaultB",
    band: {lo: -4.2, hi: 17.8, factor: 1.2, coverage: 0.8, calibration: "span"}};
  const r = render(planOf(fleet, head));
  check("the hero is the fleet's estimate in r/s", r.fleet.textContent.startsWith("≤ 18.8 r/s"), r.fleet.textContent);
  check("never 'prefill unmeasured'", !/prefill unmeasured/.test(r.fleet.textContent), r.fleet.textContent);
  check("the hero is a sentence", r.fleet.classList.contains("vsentence"));
  check("its note says it is an estimate", /an estimate: the model refused/.test(r.fleetn), r.fleetn);
  check("the headroom line is the headroom's estimate", /estimated headroom ≤ 14\.6 r\/s/.test(r.chosen), r.chosen);
  check("never 'the margin is not known'", !/margin is not known/.test(r.chosen), r.chosen);
  check("the Fleet bar is the estimate", /Fleet limit ≤ 18\.8 r\/s/.test(r.bars), r.bars);
  check("its band is in r/s", /at most 22\.0 r\/s/.test(r.fleet.textContent) && !/ ms\b/.test(r.fleet.textContent), r.fleet.textContent);

  const neg = {value: -1.5, unit: "r/s", source: "trend", modelRefused: "PinnedDefaultB",
    band: {lo: -3, hi: 0.5, factor: 1.25, coverage: 0.8, calibration: "class"}};
  const n = render(planOf(fleet, neg));
  check("a negative estimated headroom reads as a miss", /class="miss"/.test(n.chosen) && /likely missed/.test(n.chosen), n.chosen);
  check("with its two ends", /between -3\.00 r\/s and 0\.50 r\/s/.test(n.chosen), n.chosen);

  // Without estimates the page says what it said before.
  const o = render(planOf(undefined, undefined));
  check("no estimate: the hero says what decode allows or is unmeasured", !/r\/s \(/.test(o.fleet.textContent), o.fleet.textContent);
  check("no estimate: the margin is not known", /margin is not known/.test(o.chosen), o.chosen);

  // A rate at a TPOT target within the error under the measured floor says
  // so in words on the main planner, the floor priced against the target,
  // never as met.
  const within = run(`tpotFloorWords({flags: ["TargetWithinFloorError"], floorAtCount: 0.01107}, 0.0107)`);
  check("floor: within the error, priced against the target", within.startsWith("The lowest TPOT this fleet has been measured at is 11.07 ms; adding decode will not lower it according to the data. The 10.70 ms target is within the measurement error of it, and not met as priced"), within);
  check("floor: extrapolated below it says nothing", run(`tpotFloorWords({flags: ["ExtrapolatedBelowFloor"], floorAtCount: 0.01065}, 0.0105)`) === "");
  check("floor: a target met says nothing", run(`tpotFloorWords({flags: ["BelowFittedBand"], floorAtCount: 0.011}, 0.012)`) === "");
} catch (e) {
  failures.push("threw: " + (e.stack || e));
}

const want = 15;
if (passed + failures.length !== want) failures.push(`ran ${passed + failures.length} checks, want ${want}`);
if (failures.length) {
  console.error(`check-planner-limits: ${failures.length} failed, ${passed} passed`);
  for (const f of failures) console.error("  FAIL " + f);
  process.exit(1);
}
console.log(`check-planner-limits: ${passed} checks passed`);
