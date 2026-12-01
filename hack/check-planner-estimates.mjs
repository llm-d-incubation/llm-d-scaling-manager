// Runs the capacity planner page's display of a latency figure's estimate
// (internal/whatifapi/page/planner.js: figPlain, estimatePlain,
// estimateBandPlain) on estimates made to stand for each case the server's
// field contract names (Figure.estimate, docs/guides/capacity-planner/api.md,
// latency estimates): a point's two-sided band is "±", a bound is "≥ x" or
// "≤ x" with the one side its band reaches and never a "±", a band whose
// factor is over 3 says it is too wide to plan on in place of the number, an
// untested band says so, and a TTFT near an uncertain knee reads as a bound
// from below, never as a point with a "±". Called by
// hack/check-planner-scenarios.sh.
//
// Usage: node hack/check-planner-estimates.mjs [scenario.js dayplan.js backtest.js planner.js]
import fs from "node:fs";
import vm from "node:vm";

const files = [
  process.argv[2] || "internal/whatifapi/page/scenario.js",
  process.argv[3] || "internal/whatifapi/page/dayplan.js",
  process.argv[4] || "internal/whatifapi/page/backtest.js",
  process.argv[5] || "internal/whatifapi/page/planner.js",
];

// fake is an object any page code may touch at load: every property is
// another fake, callable, so the page's set-up runs and does nothing.
function fake() {
  const f = function () { return fake(); };
  return new Proxy(f, {
    get(t, k) {
      if (k === Symbol.toPrimitive) return () => "";
      if (k === "length") return 0;
      if (k === Symbol.iterator) return function* () {};
      if (k === "then") return undefined;
      return fake();
    },
    set() { return true; },
  });
}

const ctx = vm.createContext({document: fake(), window: fake(), location: {hash: ""}, localStorage: fake(), fetch: fake(),
  AbortController, DOMException, setTimeout, clearTimeout, setInterval, clearInterval, URLSearchParams, performance, console});
for (const f of files) vm.runInContext(fs.readFileSync(f, "utf8"), ctx, {filename: f});
const {figPlain, estimatePlain, estimateBandPlain, fmtSec} = ctx;

let passed = 0;
const failures = [];
function check(name, ok, detail) {
  if (ok) passed++;
  else failures.push(name + (detail === undefined ? "" : ": " + detail));
}

try {
  check("the page's display functions load", [figPlain, estimatePlain, estimateBandPlain, fmtSec].every(f => typeof f === "function"));

  // A point: a two-sided band, printed as "±".
  const point = {value: 1.2, unit: "s", source: "model", band: {lo: 0.8, hi: 1.8, factor: 1.5, spread: 0.5, coverage: 0.8, calibration: "class", clusters: 7}};
  check("a point's band is a ±", estimateBandPlain(point) === " ±50 %", JSON.stringify(estimateBandPlain(point)));
  check("a priced figure prints its value and the ±", figPlain({value: 1.2, estimate: point}, fmtSec) === "1.20 s ±50 %", figPlain({value: 1.2, estimate: point}, fmtSec));

  // A bound from below: "≥ x", the side it reaches, never a "±".
  const atLeast = {value: 3.1, unit: "s", source: "bound", bound: "atLeast", modelRefused: "Saturated",
    band: {lo: 2.2, factor: 1.4, coverage: 0.8, calibration: "pooled", clusters: 9}};
  const al = estimatePlain(atLeast, fmtSec);
  check("a bound from below is ≥ x", al.startsWith("≥ 3.10 s"), al);
  check("its band reaches down only", /at least 2\.20 s/.test(al) && !/±/.test(al), al);
  // A bound from above: "≤ x", the side it reaches.
  const atMost = {value: 0.4, unit: "s", source: "bound", bound: "atMost", band: {lo: 0, hi: 0.6, factor: 1.5, coverage: 0.8, calibration: "pooled"}};
  const am = estimatePlain(atMost, fmtSec);
  check("a bound from above is ≤ x", am.startsWith("≤ 400 ms"), am);
  check("its band reaches up only", /at most 600 ms/.test(am) && !/±/.test(am), am);
  // A refused figure shows its estimate in place of its value.
  check("a refused figure shows its estimate", figPlain({refused: {reason: "Saturated"}, estimate: atLeast}, fmtSec).startsWith("≥ 3.10 s"),
    figPlain({refused: {reason: "Saturated"}, estimate: atLeast}, fmtSec));

  // A band too wide to plan on (factor over 3) says so, in place of the ±.
  const wide = {value: 1, unit: "s", source: "trend", band: {lo: 0.25, hi: 4, factor: 4, spread: 3, wide: true, coverage: 0.8, calibration: "own-fit"}};
  const w = estimatePlain(wide, fmtSec);
  check("a wide band says it is too wide to plan on", /too wide to plan on/.test(w), w);
  check("and prints no ±", !/±/.test(w), w);
  const wideMost = {...atMost, band: {...atMost.band, factor: 4, hi: 1.6, wide: true}};
  check("a wide bound from above is not reliable", /not reliable/.test(estimatePlain(wideMost, fmtSec)), estimatePlain(wideMost, fmtSec));

  // An untested band says so; an own-fit band says what it rests on.
  const untested = {...point, band: {...point.band, calibration: "untested"}};
  check("an untested band says so", /band not yet tested on held-out recordings/.test(estimatePlain(untested, fmtSec)), estimatePlain(untested, fmtSec));
  check("an own-fit band says so", /band from the recording's own steps only/.test(w), w);
  check("a class band carries neither note", !/not yet tested|own steps only/.test(estimatePlain(point, fmtSec)), estimatePlain(point, fmtSec));

  // A TTFT near an uncertain knee: a bound from below at its no-queue
  // floor, no band. It reads "≥ x" near an uncertain knee, never a ±.
  const knee = {value: 0.93, unit: "s", source: "model-near-knee", bound: "atLeast",
    reason: "near an uncertain knee (at 0.85 or more of the knee the model's queue term is not reliable); no band calibrated for it: at least its no-queue floor"};
  const k = estimatePlain(knee, fmtSec);
  check("a near-knee TTFT is ≥ its floor", k.startsWith("≥ 930 ms"), k);
  check("near an uncertain knee", /near an uncertain knee/.test(k), k);
  check("with no band and no ±", /no calibrated band/.test(k) && !/±/.test(k), k);
  const kf = figPlain({value: 1.82, floor: 0.93, estimate: knee}, fmtSec);
  check("a priced near-knee figure is the bound, not its own value", kf.startsWith("≥ 930 ms") && /near an uncertain knee/.test(kf) && !/1\.82/.test(kf) && !/±/.test(kf), kf);
} catch (e) {
  failures.push("threw: " + (e.stack || e));
}

if (failures.length) {
  console.error(`check-planner-estimates: ${failures.length} failed, ${passed} passed`);
  for (const f of failures) console.error("  FAIL " + f);
  process.exit(1);
}
console.log(`check-planner-estimates: ${passed} checks passed`);
