// Runs the capacity planner page's day plan drawing
// (internal/whatifapi/page/dayplan.js) on the day plans the CLI's goldens
// hold, and on those plans cut into pieces: the charts share one time axis,
// every series is drawn, a gap breaks the lines, a bucket short of what it
// needed is washed, a bucket beyond the bound is hatched in the panel of the
// role short only, a role the source cannot price says so and draws no
// needed line, and everything taken from a plan is escaped. Called by
// hack/check-planner-scenarios.sh.
//
// Usage: node hack/check-planner-dayplan.mjs [scenario.js dayplan.js plan.json decode-only-plan.json]
import fs from "node:fs";
import vm from "node:vm";

const [scen, day, golden, decodeOnly] = [
  process.argv[2] || "internal/whatifapi/page/scenario.js",
  process.argv[3] || "internal/whatifapi/page/dayplan.js",
  process.argv[4] || "cmd/capacity-planner/testdata/day-plan-ols-sweep-json.golden",
  process.argv[5] || "cmd/capacity-planner/testdata/day-plan-staircase-b-on-json.golden",
];
const ctx = vm.createContext({URLSearchParams});
for (const f of [scen, day]) vm.runInContext(fs.readFileSync(f, "utf8"), ctx, {filename: f});
const {dayPlanSVG, dayBucketAt, dayTip, dayTipHTML, dayHoursTable, dayBucketsTable, dayRefusedHTML, daySummaryText, dayLegend, dayModelsText} = ctx;
const plan = JSON.parse(fs.readFileSync(golden, "utf8"));
// The b-on staircase golden prices prefill in some buckets (partly): half is
// it made decode-only, every bucket's prefill not sized, as a plan whose
// source priced no prefill at all reads.
const partly = JSON.parse(fs.readFileSync(decodeOnly, "utf8"));
const half = JSON.parse(fs.readFileSync(decodeOnly, "utf8"));
half.buckets.forEach(b => { if (b.needed && b.needed.prefill != null) { delete b.needed.prefill; b.scope = "decode only"; } });
delete half.summary.peakNeeded.prefill;
half.refused[0].buckets = half.summary.counts.sized;
half.summary.counts.prefillNotPriced = half.summary.counts.sized;
const copy = x => JSON.parse(JSON.stringify(x));

let passed = 0;
const failures = [];
function check(name, ok, detail) {
  if (ok) passed++;
  else failures.push(name + (detail === undefined ? "" : ": " + detail));
}

// attrs is every element of tag in markup, as its attributes.
function attrs(markup, tag) {
  const out = [];
  for (const m of markup.matchAll(new RegExp(`<${tag}\\b([^>]*)>`, "g"))) {
    const a = {};
    for (const p of m[1].matchAll(/([\w-]+)="([^"]*)"/g)) a[p[1]] = p[2];
    out.push(a);
  }
  return out;
}

// xs is every x coordinate of a path's d.
function xs(d) {
  return [...d.matchAll(/[ML](-?[\d.]+),/g)].map(m => +m[1]);
}

// texts is every text element's content.
function texts(markup) {
  return [...markup.matchAll(/<text\b[^>]*>([^<]*)<\/text>/g)].map(m => m[1]);
}

try {
  check("the golden plan has buckets", plan.buckets && plan.buckets.length > 5, plan.buckets && plan.buckets.length);
  const sized = plan.buckets.filter(b => b.status === "sized");
  check("the golden plan sizes some buckets", sized.length > 0);
  const g = dayPlanSVG(plan);
  // The golden's own buckets beyond the bound (a golden may have some: the
  // ols-sweep plan prices 22:30 past the 32-replica bound). The checks below
  // count from them, so a golden that moves does not need the harness edited.
  const offBound = new Set([...(plan.summary.unreachable || []), ...(plan.summary.unresolved || [])]);
  const ownBeyond = plan.buckets.filter(b => b.status === "unmet" && !offBound.has(b.start));
  const ownRects = (key, role) => attrs(g.markup, "rect").filter(a => a[key] === role).length;
  const panels = attrs(g.markup, "g").filter(a => a.class === "panel");
  check("three panels", panels.length === 3, panels.map(p => p["data-panel"]).join(","));
  check("panels in order", panels.map(p => p["data-panel"]).join(",") === "rate,prefill,decode");
  const x0 = Date.parse(plan.from) / 1000, x1 = Date.parse(plan.to) / 1000;
  for (const p of panels) {
    check(`${p["data-panel"]} shares the x domain`, +p["data-x0"] === x0 && +p["data-x1"] === x1, `${p["data-x0"]}..${p["data-x1"]}`);
  }
  const series = new Set(attrs(g.markup, "path").map(a => a["data-series"]).concat(attrs(g.markup, "polygon").map(a => a["data-series"])));
  for (const s of ["rate-mean", "rate-p95", "prefill-needed", "prefill-actual", "decode-needed", "decode-actual"]) {
    check(`draws ${s}`, series.has(s), [...series].join(","));
  }
  // Every mark sits inside the plot, between the left margin and the labels.
  const L = g.L, R = g.L + g.pw;
  for (const p of attrs(g.markup, "path")) {
    const x = xs(p.d);
    check(`${p["data-series"]} inside the plot`, x.length > 0 && Math.min(...x) >= L - 0.1 && Math.max(...x) <= R + 0.1, `${Math.min(...x)}..${Math.max(...x)}`);
  }
  // The red wash follows the verdict, the fleet it had judged whole: one
  // rectangle per sized bucket under, in the panel of each role it sized.
  for (const role of ["prefill", "decode"]) {
    const want = plan.buckets.filter(b => b.status === "sized" && b.verdict === "under" && b.needed[role] != null).length;
    const got = attrs(g.markup, "rect").filter(a => a["data-under"] === role).length;
    check(`${role} washed where short`, got === want, `${got} washed, ${want} short`);
  }
  // A bucket whose prefill reads short, but whose fleet serves the rate
  // whole, is not washed.
  const fine = copy(plan);
  const fb = fine.buckets.find(b => b.status === "sized" && b.needed.prefill != null);
  fb.needed.prefill = fb.actual.prefill + 2;
  fb.verdict = "match";
  check("a fleet that serves whole is not washed", attrs(dayPlanSVG(fine).markup, "rect").filter(a => a["data-under"]).length ===
    attrs(g.markup, "rect").filter(a => a["data-under"]).length - (plan.buckets.find(b => b.start === fb.start).verdict === "under" ? (fb.needed.prefill != null ? 2 : 1) : 0));

  // The hatch: only in the panel of the role short (both for the fleet).
  // Three sized buckets are put beyond the bound, one short of prefill, one
  // of decode, one of both; each adds one hatch to the golden's own.
  const bound = copy(plan);
  const made = bound.buckets.filter(b => b.status === "sized").slice(0, 3);
  check("three sized buckets to put beyond the bound", made.length === 3);
  made.forEach((b, i) => {
    b.status = "unmet";
    b.unmetRole = ["prefill", "decode", "fleet"][i];
    b.unmet = {reason: "ReplicaBoundReached", detail: "At 32 prefill and 32 decode replicas, the bound searched"};
    delete b.needed;
    delete b.verdict;
  });
  const unmet = bound.buckets.filter(b => b.status === "unmet");
  const bg = dayPlanSVG(bound).markup;
  for (const role of ["prefill", "decode"]) {
    const got = attrs(bg, "rect").filter(a => a["data-unmet"] === role).length;
    const want = 2 + ownRects("data-unmet", role);
    check(`${role} hatched only where it is short`, got === want, `${got} hatched, want ${want}`);
  }
  for (const role of ["prefill", "decode"]) {
    const got = attrs(bg, "rect").filter(a => a["data-under-unmet"] === role).length;
    const want = 2 + ownRects("data-under-unmet", role);
    check(`${role} washed red where beyond the bound too`, got === want, `${got}, want ${want}`);
  }
  check("the hatch is the pattern", attrs(bg, "rect").filter(a => a["data-unmet"]).every(a => a.fill === "url(#dayhatch)") && bg.includes('<pattern id="dayhatch"'));
  // On the golden: a hatch for each role its own beyond-the-bound buckets are
  // short of (both for the fleet), and none where nothing is beyond the bound.
  const ownWant = ownBeyond.reduce((n, b) => n + (b.unmetRole === "fleet" ? 2 : 1), 0);
  check("no hatch where nothing is beyond the bound", attrs(g.markup, "rect").filter(a => a["data-unmet"]).length === ownWant,
    `${attrs(g.markup, "rect").filter(a => a["data-unmet"]).length} hatched, want ${ownWant} (${ownBeyond.map(b => b.start.slice(11, 16) + " " + b.unmetRole).join(", ")})`);
  // The labels name the series, never a value.
  const labels = attrs(g.markup, "text").filter(a => a.class === "lbl");
  const names = texts(g.markup).filter(t => /^(mean|p95|needed|had)(, (mean|p95|needed|had))*$/.test(t));
  check("every direct label is a series name", labels.length > 0 && names.length === labels.length, texts(g.markup).join("|"));
  check("no label is a number", !texts(g.markup).some(t => /^(mean|p95|needed|had) [\d.]/.test(t)));
  // No label sits on another.
  const ls = labels.map(a => ({x: +a.x, y: +a.y}));
  for (let i = 0; i < ls.length; i++) {
    for (let j = i + 1; j < ls.length; j++) {
      check(`labels ${i} and ${j} apart`, ls[i].x !== ls[j].x || Math.abs(ls[i].y - ls[j].y) >= 11.9, JSON.stringify([ls[i], ls[j]]));
    }
  }
  // The legend has a swatch for every mark, the hatch with its own pattern.
  const legend = dayLegend();
  for (const cls of ["c-rate", "dband", "c-need", "c-had", "dunder", "dunmet"]) check(`the legend shows ${cls}`, legend.includes(`class="${cls}"`) || legend.includes(`class="line ${cls}"`));
  check("the legend's hatch is filled", legend.includes('fill="url(#dayhatch-l)"') && legend.includes('<pattern id="dayhatch-l"'));

  // Needed is drawn first, wide, and had over it, so that where they are
  // equal both show.
  for (const role of ["prefill", "decode"]) {
    check(`${role} had drawn over needed`, g.markup.indexOf(`data-series="${role}-actual"`) > g.markup.indexOf(`data-series="${role}-needed"`));
  }

  // A gap: a bucket with no data in the middle breaks the needed line into two.
  const gap = copy(plan);
  const mid = gap.buckets.findIndex((b, i) => i > 0 && b.status === "sized" && gap.buckets[i - 1].status === "sized" &&
    gap.buckets[i + 1] && gap.buckets[i + 1].status === "sized");
  check("the golden has three sized buckets in a row", mid > 0);
  const runs = s => attrs(dayPlanSVG(s).markup, "path").filter(a => a["data-series"] === "decode-needed").length;
  const before = runs(gap);
  gap.buckets[mid] = {start: gap.buckets[mid].start, samples: 0, requests: 0, shape: {source: "window"}, status: "noData"};
  check("a gap breaks the line", runs(gap) === before + 1, `${before} then ${runs(gap)}`);

  // A plan whose prefill the source cannot price: decode alone, and the
  // prefill panel says why, with no needed line and no hatch.
  check("the decode-only golden refuses prefill", (half.refused || []).some(r => r.term === "ttft"));
  const hg = dayPlanSVG(half).markup;
  const hs = new Set(attrs(hg, "path").map(a => a["data-series"]));
  check("decode-only draws decode needed", hs.has("decode-needed"));
  check("decode-only draws no prefill needed", !hs.has("prefill-needed"));
  check("decode-only draws what prefill had", hs.has("prefill-actual"));
  check("the prefill panel says it is not sized", attrs(hg, "text").some(a => a["data-refused"] === "prefill") &&
    texts(hg).some(t => t.includes("Prefill replicas not sized") && t.includes("not learned") && !t.includes(half.refused[0].reason)));
  check("the decode panel says its need is a lower bound", attrs(hg, "text").some(a => a["data-lower-bound"] === "decode") &&
    texts(hg).some(t => t.includes("needed is at least")));
  const priced = copy(plan);
  priced.refused = [];
  priced.buckets.forEach(k => { if (k.needed && k.needed.prefill == null) { delete k.needed; k.status = "tooLittleData"; } });
  check("a fully priced plan has no lower-bound note", !attrs(dayPlanSVG(priced).markup, "text").some(a => a["data-lower-bound"]));
  check("a plan that priced prefill somewhere says nothing of it refused", !attrs(g.markup, "text").some(a => a["data-refused"] === "prefill"));
  check("but the decode panel says its lower bound", attrs(g.markup, "text").some(a => a["data-lower-bound"] === "decode"));
  check("the tip says at least", dayTip(half, half.buckets.find(x => x.needed)).rows.some(r => r[0] === "needed" && r[1].startsWith("at least")));
  check("no hatch for a refusal of the source", attrs(hg, "rect").filter(a => a["data-unmet"]).length === 0);
  // The b-on staircase's prefill pods never queued: V_P is the served peak, a
  // lower bound (prefill-vp-served-unqueued), and a is what it lacks. The
  // TTFT fallback stands in for that refusal (NoFixedLatency), and no rate
  // meets the target on it where prefill is not sized: TargetBelowFloor,
  // naming the refusal it stood in for.
  check("the decode-only golden lacks a", half.refused[0].reason === "TargetBelowFloor" && half.refused[0].detail.includes("NoFixedLatency"),
    `${half.refused[0].reason}: ${half.refused[0].detail}`);
  // Unmodified, the golden prices prefill in some buckets: the prefill needed
  // line is drawn where it is, the summary says prefill is not sized in some
  // buckets, and nothing says the plan is no fleet recommendation.
  check("the golden prices prefill in some buckets, not all", partly.buckets.some(b => b.needed && b.needed.prefill != null) &&
    partly.buckets.some(b => b.needed && b.needed.prefill == null));
  check("partly priced: the prefill needed line is drawn",
    new Set(attrs(dayPlanSVG(partly).markup, "path").map(a => a["data-series"])).has("prefill-needed"));
  check("partly priced: the summary says prefill not sized in some buckets",
    daySummaryText(partly).some(l => l.startsWith("Needed to hold") && l.includes("(prefill not sized in some buckets)")), daySummaryText(partly).join(" | "));
  check("partly priced: no fleet-recommendation line", !daySummaryText(partly).some(l => l.includes("not a fleet recommendation")),
    daySummaryText(partly).join(" | "));
  check("the refusals say what to do", dayRefusedHTML(half).includes("--assume-a"));
  check("decode-only summary names no prefill figure", daySummaryText(half).some(l => l.startsWith("Needed to hold") && l.includes("prefill not sized")));
  const nothing = copy(half);
  nothing.buckets.forEach(b => { if (b.status === "sized") { b.status = "refused"; delete b.needed; b.verdict = "refused"; } });
  nothing.summary.peakNeeded = null;
  check("a plan with nothing sized says so", daySummaryText(nothing).some(l => l.startsWith("No bucket was sized")));
  // Prefill was not sized: decode is judged alone, and nothing says waste.
  // The golden's decode-only overs stand though their TTFT was measured over
  // its target: decode has a replica to spare, which is no fleet's.
  const spare = half;
  const over = half.buckets.find(x => x.verdict === "over");
  check("the decode-only golden has a decode-only over", !!over && over.scope === "decode only" && !(over.flags || []).includes("MeasuredTTFTOverTarget"),
    JSON.stringify(over && [over.scope, over.flags]));
  check("a decode-only over is a decode replica to spare", dayTip(spare, over).rows.some(r => r[0] === "verdict" && r[1] === "decode only: a decode replica to spare"));
  const missed = copy(half);
  const mb = missed.buckets.find(x => x.verdict === "over");
  delete mb.verdict;
  delete mb.scope;
  mb.flags = (mb.flags || []).concat("MeasuredTTFTOverTarget");
  // A bucket held to its measured TPOT says by how much and at what count
  // (DayBucket.tpotScaled): unsaid, needed decode moved 3 to 21 between
  // neighbours with nothing to say why.
  const scaledB = Object.assign(copy(mb), {tpotScaled: {scale: 0.82, decode: 10, measured: 0.0109, statistic: "mean"}});
  const scaledRow = dayTip(missed, scaledB).rows.find(r => r[0] === "TPOT held to measured");
  check("a scaled bucket's tip says the scale and the count", !!scaledRow && scaledRow[1] ===
    "decode steps priced 0.82 times the line's, so 10 decode replicas read the mean TPOT measured here, 10.9 ms", JSON.stringify(scaledRow));
  check("an unscaled bucket's tip says nothing of it", !dayTip(missed, mb).rows.some(r => r[0] === "TPOT held to measured"));
  // A bucket whose TPOT target is within the error under the lowest TPOT
  // measured (DayBucket.tpotFloor), says so in its tip and in the summary, in words,
  // with the TPOT priced against the target: never one raw flag among many.
  const words = "The lowest TPOT this fleet has been measured at is 11.07 ms; adding decode will not lower it according to the data. The 10.70 ms target is within the measurement error of it, and not met as priced.";
  const flooredB = Object.assign(copy(mb), {tpotFloor: {target: 0.0107, floor: 0.01107, words}});
  const floored = Object.assign(copy(missed), {buckets: [flooredB]});
  check("a bucket at the TPOT floor says so in its tip", dayTip(floored, flooredB).rows.some(r => r[0] === "TPOT target" && r[1] === words),
    JSON.stringify(dayTip(floored, flooredB).rows));
  check("the summary says the TPOT target is not met as priced", daySummaryText(floored).some(l => l.startsWith("TPOT target not met as priced in 1 bucket(s)") && l.includes(words)),
    daySummaryText(floored).join(" | "));
  check("a bucket off the floor says nothing of it", !dayTip(missed, mb).rows.some(r => r[0] === "TPOT target") &&
    !daySummaryText(missed).some(l => l.startsWith("TPOT target not met")));
  check("a whole fleet's over withheld on a measured TTFT miss says so", dayTip(missed, mb).rows.some(r => r[0] === "verdict" && r[1] === "not judged: measured TTFT over target"));
  check("the summary leads with the measured TTFT misses, as risk", /^SLO risk: measured TTFT p95 was over 0\.19 s in every interval measured \(prefill not sized\)\.$/.test(daySummaryText(half)[0]),
    daySummaryText(half).join(" | "));
  for (const [name, text] of [["the bucket table", dayBucketsTable(spare)], ["the hour table", dayHoursTable(spare)], ["the summary", daySummaryText(spare).join(" ")]]) {
    check(`${name} of a decode-only plan says no waste`, !text.includes("waste"), text.slice(0, 160));
  }
  check("the decode-only summary is no fleet recommendation", daySummaryText(half).some(l => l.includes("Prefill was not sized, so this is not a fleet recommendation.")));
  const fleetOver = copy(spare);
  fleetOver.buckets.forEach(x => { delete x.scope; });
  check("the same over on a whole fleet is waste", dayTip(fleetOver, fleetOver.buckets.find(x => x.verdict === "over")).rows.some(r => r[0] === "verdict" && r[1] === "over: waste"));

  // The tooltip names every value of the bucket under the pointer.
  const b = sized[0], t = Date.parse(b.start) / 1000 + plan.step / 2;
  check("the bucket at a time", dayBucketAt(plan, t) === b);
  check("no bucket past the end", dayBucketAt(plan, x1 + 1) === null);
  const tip = dayTip(plan, b).rows.map(r => r[0]);
  for (const k of ["rate mean", "rate p95", "sized for", "needed", "had", "verdict"]) check(`the tip has ${k}`, tip.includes(k), tip.join(","));
  check("the hour table has every hour", (dayHoursTable(plan).match(/<tr>/g) || []).length === plan.hours.length + 1);
  check("the bucket table has every bucket", (dayBucketsTable(plan).match(/<tr>/g) || []).length === plan.buckets.length + 1);
  check("the bucket table says why a bucket was not sized", dayBucketsTable(bound).includes("prefill: ReplicaBoundReached"));
  check("the tip says the bound", dayTip(bound, unmet[1]).rows.some(r => r[0] === "beyond the bound" && r[1] === "decode: ReplicaBoundReached"));
  // A bucket whose TPOT target is under the measured floor by more than the
  // error is unmet on decode, TargetBelowFloor: it says no count reaches it,
  // never a bound or a count.
  const floorB = Object.assign(copy(unmet[1]), {unmetRole: "decode", unmet: {reason: "TargetBelowFloor", detail: "stub"}});
  const floorPlan = Object.assign(copy(bound), {buckets: [floorB]});
  const unreachable = "target below the measured TPOT floor: not reachable by adding replicas";
  check("the tip says a TPOT target under the floor is not reachable", dayTip(floorPlan, floorB).rows.some(r => r[0] === "not reachable" && r[1] === unreachable),
    JSON.stringify(dayTip(floorPlan, floorB).rows));
  check("its status is not reachable, not beyond the bound", dayTip(floorPlan, floorB).rows.some(r => r[0] === "status" && r[1] === "not reachable"));
  check("the bucket table says it too",dayBucketsTable(floorPlan).includes(unreachable) && !dayBucketsTable(floorPlan).includes("decode: TargetBelowFloor"));
  // 9q review MAJ-2: a bucket no count reaches is said before the peak,
  // which is then "every sized bucket", never "every bucket"; it is
  // counted apart from "beyond the bound", and the GPU-hours say they
  // leave it out. A TPOT percentile the histogram cannot resolve is said
  // as that, never "not reachable".
  {
    const sp = copy(plan);
    const sb = sp.buckets.find(x => x.status === "sized");
    Object.assign(sb, {status: "unmet", unmetRole: "decode", unmet: {reason: "TargetBelowFloor", detail: "target below the measured TPOT floor: not reachable by adding replicas (target 10.69 ms)"}});
    delete sb.needed;
    sp.summary.counts.unmet = (sp.summary.counts.unmet || 0) + 1;
    sp.summary.unreachable = [sb.start];
    const lines = daySummaryText(sp);
    const iU = lines.findIndex(l => l.startsWith("Not reachable at this TPOT target in 1 bucket(s)")), iP = lines.findIndex(l => /^Needed to hold every/.test(l));
    check("MAJ-2: the unreachable bucket is said, before the peak", iU >= 0 && iP > iU, lines.join(" | "));
    check("MAJ-2: the peak no longer says every bucket", iP >= 0 && lines[iP].startsWith("Needed to hold every sized bucket"), lines[iP]);
    // The bucket made unreachable is not added to the golden's own beyond the bound.
    const notOne = new RegExp(`\\b${ownBeyond.length + 1} beyond the bound`);
    check("MAJ-2: counted apart from beyond the bound", lines.some(l => /1 not reachable \(TPOT floor\)/.test(l)) && !lines.some(l => notOne.test(l)) &&
      (ownBeyond.length === 0 || lines.some(l => new RegExp(`\\b${ownBeyond.length} beyond the bound`).test(l))),
      lines.filter(l => /beyond the bound/.test(l)).join(" | "));
    check("MAJ-2: the GPU-hours say they leave it out", sp.summary.neededGpuHours == null || lines.some(l => /GPU-hours needed .*the 1 bucket\(s\) no count is shown to meet are not in it/.test(l)),
      lines.filter(l => /GPU-hours/.test(l)).join(" | "));
    check("MAJ-2: the legend names the TPOT target too", /none reaches the TPOT target/.test(dayLegend()));
    const rp = copy(sp);
    const rb = rp.buckets.find(x => x.start === sb.start);
    rb.unmet = {reason: "TargetBelowFloor", flags: ["TPOTPercentileUnresolved"], detail: "the TPOT percentile cannot be resolved this low with this histogram"};
    rp.summary.unreachable = [];
    rp.summary.unresolved = [sb.start];
    rp.tpot = {statistic: "p90", target: 0.012};
    const rl = daySummaryText(rp);
    check("P4: an unresolved percentile is said as not resolvable, never not reachable", rl.some(l => /^TPOT p90 not resolvable at this target in 1 bucket\(s\)/.test(l)) &&
      !rl.some(l => /^Not reachable/.test(l)), rl.join(" | "));
    check("P4: its tip says the histogram cannot tell", dayTip(rp, rb).rows.some(r => r[0] === "status" && r[1] === "not resolvable") &&
      !dayTip(rp, rb).rows.some(r => /not reachable by adding replicas/.test(r[1] || "")), JSON.stringify(dayTip(rp, rb).rows));
    // 9q review m2: a target within the error over the floor is not
    // resolvable either, and says why, never a raw reason.
    rb.unmet = {reason: "TargetNearFloor", detail: "x"};
    check("m2: a target near the floor is not resolvable, in words", dayTip(rp, rb).rows.some(r => r[0] === "status" && r[1] === "not resolvable") &&
      dayTip(rp, rb).rows.some(r => /within the measurement error/.test(r[1] || "")) && !/TargetNearFloor/.test(dayBucketsTable(rp)), JSON.stringify(dayTip(rp, rb).rows));
  }
  // A golden with a bucket beyond the bound says "every sized bucket" (MAJ-2).
  const holdsAll = ownBeyond.length || offBound.size ? "Needed to hold every sized bucket" : "Needed to hold every bucket";
  check("the summary says the need that holds every bucket", daySummaryText(plan)[0].startsWith(holdsAll), daySummaryText(plan)[0]);
  check("and the busiest bucket's own", daySummaryText(plan)[0].includes("the busiest bucket alone"));
  check("the hour table has the busiest bucket's fleet", dayHoursTable(plan).includes("<th>busiest bucket</th>"));

  // Replicas asked for and not serving show beside had: in the tip and the
  // hour table, and nowhere when there are none.
  const asked = copy(plan);
  const ab = asked.buckets.find(x => x.status === "sized");
  ab.notServing = {prefill: 0, decode: 1};
  asked.hours[0].notServing = {prefill: 0, decode: 1};
  check("the tip says what was asked and not serving", dayTip(asked, ab).rows.some(r => r[0] === "asked, not serving" && r[1] === "0 prefill, 1 decode"));
  check("the hour table says it beside had D", dayHoursTable(asked).includes(`<td>${asked.hours[0].actual.decode}(+1)</td>`));
  check("but not beside had P, at 0", !dayHoursTable(asked).includes(`<td>${asked.hours[0].actual.prefill}(+0)</td>`));
  check("none asked, none said", !dayHoursTable(plan).includes("(+") && !dayTip(plan, b).rows.some(r => r[0] === "asked, not serving"));

  // What the self-check says of a bucket's verdict is beside it: in the
  // tip, both tables and the summary; nothing where it says nothing.
  const judged = copy(plan);
  const jb = judged.buckets.find(x => x.status === "sized");
  const jh = judged.hours.find(h => h.start.slice(0, 13) === jb.start.slice(0, 13));
  jb.trust = "not trusted: the self-check found this recording's TTFT and TPOT figures inconsistent with it, and this verdict rests on them";
  jh.trust = "not trusted";
  judged.summary.counts.untrusted = 1;
  judged.summary.counts.notCovered = 2;
  check("the tip says the self-check's trust", dayTip(judged, jb).rows.some(r => r[0] === "self-check" && r[1] === jb.trust));
  check("the bucket table says not trusted, its opening words", dayBucketsTable(judged).includes("; not trusted</td>"));
  jb.trust = "not covered by the self-check: it tested the recorded traffic, not this shape";
  check("the bucket table says not covered", dayBucketsTable(judged).includes("; not covered by the self-check</td>"));
  jb.trust = "not trusted: the self-check found this recording's TTFT and TPOT figures inconsistent with it, and this verdict rests on them";
  check("the hour table says not trusted", dayHoursTable(judged).includes("; not trusted</td>"));
  check("the summary counts the buckets not trusted", daySummaryText(judged).some(l => l.startsWith("Self-check: 1 bucket(s) not trusted")));
  check("the summary counts the buckets not covered", daySummaryText(judged).some(l => l.startsWith("Self-check: 2 bucket(s) not covered")));
  check("no trust, no word of it", !dayBucketsTable(plan).includes("trusted") && !dayHoursTable(plan).includes("trusted") &&
    !dayBucketsTable(plan).includes("covered") && !daySummaryText(plan).some(l => l.startsWith("Self-check")));

  // Everything a plan carries is text, never markup: a flag, a reason, a
  // refusal's words, the hour's verdict.
  const evil = copy(half);
  const tag = "<img src=x onerror=1>";
  const eb = evil.buckets.find(x => x.status === "sized");
  eb.flags = [tag];
  eb.sizedFor = tag;
  evil.refused[0].detail = tag;
  evil.refused[0].hint = tag;
  evil.hours[0].verdict = "x" + tag;
  for (const [name, html] of [["the tooltip", dayTipHTML(evil, eb)], ["the bucket table", dayBucketsTable(evil)],
    ["the refusals", dayRefusedHTML(evil)]]) {
    check(`${name} escapes`, html.includes("&lt;img") && !html.includes("<img"), html.slice(0, 120));
  }
  const hours = dayHoursTable(evil);
  check("the hour table writes no markup of a plan", !hours.includes("<img"));

  // A fleet with no prefill role (plan.aggregated): one count, the pods',
  // in one replicas panel titled so, no prefill panel and no prefill words;
  // a need priced without its TTFT says at least, and why.
  const agg = copy(half);
  agg.aggregated = {role: "aggregated", provisional: true, ttft: "not priced: the aggregated TTFT model abstained", tpot: "the aggregated TPOT line (seq axis) on 3",
    knee: "the aggregated TPOT line's", podLoad: ""};
  for (const b of agg.buckets) {
    if (b.needed) b.needed = {decode: b.needed.decode, atLeast: true};
    if (b.actual) b.actual = {prefill: 0, decode: b.actual.decode};
  }
  agg.refused = [];
  const aggSVG = dayPlanSVG(agg).markup;
  const aggPanels = attrs(aggSVG, "g").filter(a => a["data-panel"]).map(a => a["data-panel"]);
  check("aggregated: no prefill panel, one pods panel", !aggPanels.includes("prefill") && aggPanels.includes("decode") && aggPanels.includes("rate"), aggPanels.join(","));
  check("aggregated: the pods panel says aggregated and provisional", aggSVG.includes("Aggregated pods (prefill and decode on one engine), provisional"));
  check("aggregated: a lower bound says TTFT not priced, not prefill", aggSVG.includes("TTFT not priced") && !aggSVG.includes("prefill not sized"));
  const aggB = agg.buckets.find(x => x.needed);
  const aggTip = dayTip(agg, aggB).rows;
  check("aggregated: the tip counts pods", aggTip.some(r => r[0] === "needed" && /^at least \d+ pods \(TTFT not priced\)$/.test(r[1])) &&
    aggTip.some(r => r[0] === "had" && /^\d+ pods$/.test(r[1])), JSON.stringify(aggTip));
  const aggSum = daySummaryText(agg);
  check("aggregated: the summary names the pods and the pricing, provisional", aggSum.some(l => l.startsWith("Needed to hold every bucket at least")) &&
    aggSum.some(l => l.startsWith("Provisional: a fleet with no prefill role (aggregated)")), aggSum.join(" | "));
  check("aggregated: the summary says nothing of prefill", !aggSum.some(l => /prefill (is )?not sized|Prefill was not sized/.test(l)), aggSum.join(" | "));
  const decodePanels = attrs(dayPlanSVG(half).markup, "g").filter(a => a["data-panel"]).map(a => a["data-panel"]);
  check("negative control: a P/D plan keeps its prefill panel", decodePanels.includes("prefill"), decodePanels.join(","));
  const dOnly = copy(agg);
  dOnly.aggregated.role = "decode-only";
  check("decode-only: its own title", dayPlanSVG(dOnly).markup.includes("Decode pods (no prefill variant), provisional"));
} catch (e) {
  failures.push("threw: " + (e && e.stack || e));
}

// A plan priced with an experimental model marks each bucket whose limit
// it set with the dagger, in the needed cells, and says so; an abstained
// model is said, and marks nothing; a plan with none says nothing.
{
  const v2 = copy(plan);
  const sized = v2.buckets.filter(b => b.needed && b.limit);
  sized[0].limit.flags = (sized[0].limit.flags || []).concat(["RankMixtureTTFT"]);
  v2.ttftModel = {model: "rank-mixture", label: "Experimental TTFT model"};
  const table = dayBucketsTable(v2);
  check("a bucket the model sized is marked", (table.match(/\u2020/g) || []).length === 2, (table.match(/\u2020/g) || []).length);
  check("the model is said, with what it priced", typeof dayModelsText === "function" && new RegExp(`Experimental TTFT model: priced 1 of the ${v2.summary.counts.sized} sized buckets, each marked †`).test(dayModelsText(v2)),
    typeof dayModelsText === "function" ? dayModelsText(v2) : "no dayModelsText");
  v2.ttftModel.abstained = "spread not calibrated";
  check("an abstained model is said", typeof dayModelsText === "function" && /abstained \(spread not calibrated\); the planner's own/.test(dayModelsText(v2)));
  // The golden's class takes a model from the class table: take it off.
  const none = copy(plan);
  delete none.ttftModel;
  delete none.tpotModel;
  delete none.models;
  check("no model, nothing said or marked", typeof dayModelsText === "function" && dayModelsText(none) === "" && !/\u2020/.test(dayBucketsTable(none)));
  // Another experimental flag (a plateau V_P) is no model the plan was
  // asked for: named in the flags column, not marked, as the command's
  // hours table does not mark it.
  const vp = copy(plan);
  vp.buckets.filter(b => b.needed && b.limit)[0].limit.flags = ["VPFromPlateau"];
  check("a plateau V_P is not a model's mark", !/\u2020/.test(dayBucketsTable(vp)));
}

if (failures.length) {
  console.error(`FAIL: ${failures.length} of ${passed + failures.length} day plan checks failed:`);
  for (const f of failures) console.error("  " + f);
  process.exit(1);
}
if (passed < 40) {
  console.error(`FAIL: only ${passed} day plan checks ran`);
  process.exit(1);
}
console.log(`ok: ${passed} day plan checks passed`);
