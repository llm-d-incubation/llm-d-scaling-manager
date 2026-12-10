// The planner page's Live tab and its tied traffic boxes: the DOM part of
// the capacity panel. What it reads and draws is panelcore.js's, which the
// capacity panel at /panel (panelview.js) shares.

// ---- The DOM: the Live view and the tied sliders ----

// panel is the Live view's state: the answers it draws, the traffic mode,
// the crosshair, and the tied sliders' quantities.
const panel = {day: null, bt: null, grid: null, mode: "requests", running: false, tie: null, lastHeader: "", lastMs: 0};

// runLive asks the day plan (traffic, provided and suggested replicas) and
// the check of the planner (measured against predicted), then the grid's
// plans at the latest rate, and draws each as it lands (panelReadLive).
async function runLive() {
  if (!state.inputs || panel.running) return;
  panel.running = true;
  const inputsId = state.inputs.inputsId, t0 = performance.now();
  el("liverun").disabled = true;
  el("liveout").classList.add("stale");
  setStatus("Reading the live window: the day plan, then the check of the planner...");
  try {
    // In replay mode the check is the planner at the snapshot every view
    // prices on, predicting each step (replay.js): no refit of the source.
    const replayed = typeof replayActive === "function" && replayActive();
    const base = planRequest();
    delete base.views;
    delete base.bucketEdges;
    const read = await panelReadLive({
      ask: api, dayReq: dayRequest(), planBase: base, hasPrefill: !!state.inputs.fleet.prefill,
      btReq: replayed ? replayBacktestRequest(inputsId) : {inputsId, step: "5m", split: (el("btsplit").value || "50") + "%"},
      win: panelWin(state.inputs), ctx: panelCtx(null, state.inputs),
      clip: typeof replayActive === "function" && replayActive() ? live => replayClip(live, replayWindow(replay.st)) : null,
      current: () => !!state.inputs && inputsId === state.inputs.inputsId,
      day: day => { panel.day = day; renderLive(); },
      bt: (bt, err) => {
        panel.bt = bt;
        renderLive();
        if (err) el("livelatnote").textContent = "Measured against predicted: the check of the planner could not run (" + err.message + ").";
      },
      grid: grid => { panel.grid = grid; renderLiveGrid(); },
    });
    if (read) setStatus(`Read the live window in ${((performance.now() - t0) / 1000).toFixed(1)} s.`);
  } catch (e) {
    setStatus("Could not read the live window: " + e.message, true);
  } finally {
    panel.running = false;
    el("liverun").disabled = !state.inputs;
    el("liveout").classList.remove("stale");
  }
}

// renderLive draws the Live view from the answers held.
function renderLive() {
  const box = el("liveout");
  if (!panel.day) { box.hidden = true; return; }
  box.hidden = false;
  let live = panelLive(panel.day, panel.bt, panelWin(state.inputs));
  // In replay mode the window ends at the cursor (replay.js).
  const replayed = typeof replayActive === "function" && replayActive();
  if (replayed) live = replayClip(live, replayWindow(replay.st));
  panel.live = live;
  const ctx = panelCtx(panel.bt, state.inputs);
  for (const m of ["requests", "tokens"]) el("livemode-" + m).setAttribute("aria-pressed", String(panel.mode === m));
  el("livetraffic").innerHTML = panelTrafficCharts(live, panel.mode).map(c =>
    `<figure class="pcell" data-key="${esc(c.key)}"><figcaption>${esc(c.title)} <span class="hint">${esc(c.from)}</span>` +
    ` <span class="pval" data-val="${esc(c.key)}"></span></figcaption>${c.markup}</figure>`).join("");
  const k = state.k || {};
  const lat = [["ttft", k.ttftStat, k.ttftTarget], ["tpot", k.tpotStat, k.tpotTarget]];
  el("livelatency").innerHTML = lat.map(([kind, stat, target]) => {
    const s = PANEL_STATS.includes(stat) ? stat : "p90";
    const now = panel.bt ? panelLatencyNow(live, kind, s, ctx) : null;
    const buttons = PANEL_STATS.map(x => `<button type="button" class="pstat" data-kind="${kind}" data-stat="${x}" aria-pressed="${x === s}">${x}</button>`).join("");
    const note = PANEL_STATS.includes(stat) ? "" : `<span class="hint">the SLO's ${esc(stat)} is not one the check scores; ${s} is drawn</span>`;
    const fig = now ? `predicted now ${panelFigureHTML(now.prov)} · measured ${esc(panelSec(now.measured))}` :
      panel.bt ? "no step of the check was judged" : "the check of the planner has not run";
    return `<figure class="pcell plat" data-kind="${kind}"><figcaption>${kind.toUpperCase()} ${esc(s)} <span class="pstats">${buttons}</span> ${note}` +
      `<div class="pnow">${fig}</div></figcaption>` +
      (panel.bt ? panelLatencyChart(live, kind, s, target) : "") +
      `<div class="hint">measured (solid) · predicted by the planner (dashed) · the SLO target (line). Controller: ${esc(PANEL_CONTROLLER_NOTE)}</div></figure>`;
  }).join("");
  const roles = state.inputs.fleet.prefill ? ["prefill", "decode"] : ["decode"];
  el("livereplicas").innerHTML = roles.map(r => `<figure class="pcell" data-role="${r}"><figcaption>${r[0].toUpperCase() + r.slice(1)} replicas` +
    ` <span class="hint">provided (solid) · ${esc(panelSuggestedLabel(live))} (dashed)` +
    (live.controller ? ` · ${esc(PANEL_PLANNER_LINE)} at this SLO (faint)` : "") + `</span> <span class="pval" data-role-val="${r}"></span></figcaption>` +
    panelReplicaChart(live, r) + `<div class="pwhyline">${esc(panelWhy(live, r))}</div></figure>`).join("");
  el("livelatnote").textContent = !panel.bt ? "" : replayed ? replayFitNote(replay.st) :
    `Measured against predicted over the check's test steps (${panel.bt.split || "split"}): the planner fitted on the part before them.`;
  wireCrosshair();
  renderLiveGrid();
}

// renderLiveGrid draws the candidate-fleet grid.
function renderLiveGrid() {
  const g = panel.grid;
  const box = el("livegrid");
  if (!g) { box.innerHTML = ""; return; }
  if (g.rate == null) { box.innerHTML = `<p class="hint">No bucket of the window served traffic: nothing to price the fleets at.</p>`; return; }
  const k = state.k || {};
  // Each reason is said once, in a footnote under the table, and marked
  // on every row it applies to.
  const foot = panelFoot();
  let m = `<table class="ptable"><caption>Each fleet at ${esc(panelNum(g.rate, "r/s"))} r/s, the latest bucket's rate</caption>` +
    `<thead><tr><th>Replicas P / D</th><th>TTFT ${esc(k.ttftStat || "")}</th><th>TPOT ${esc(k.tpotStat || "")}</th><th>Most at the SLO, r/s</th><th>Verdict</th></tr></thead><tbody>`;
  for (const r of g.rows) {
    const name = `${r.cand.fleet.prefill} / ${r.cand.fleet.decode}` + (r.cand.labels.length ? ` <span class="hint">${esc(r.cand.labels.join(", "))}</span>` : "");
    if (r.error) { m += `<tr><td>${name}</td><td colspan="4">could not price: ${esc(r.error)}</td></tr>`; continue; }
    m += `<tr class="${r.meets ? "pmeets" : "pmisses"}"><td>${name}</td><td>${panelFigureHTML(r.ttft, foot)}</td><td>${r.tpot ? panelFigureHTML(r.tpot, foot) : "no TPOT asked"}</td>` +
      `<td>${esc(r.maxText)}</td><td>${esc(r.verdict)}</td></tr>`;
  }
  const cut = panelGridCutWords(g);
  box.innerHTML = m + "</tbody></table>" + (cut ? `<p class="hint">${esc(cut)}</p>` : "") + foot.html();
}

// wireCrosshair makes one crosshair across every Live chart: a pointer
// over any of them moves the line on all and reads each one's value there.
function wireCrosshair() {
  const view = el("liveout");
  const charts = () => [...view.querySelectorAll("svg.pchart")];
  const move = e => {
    const svg = e.currentTarget, live = panel.live;
    if (!live) return;
    const r = svg.getBoundingClientRect();
    const x = (e.clientX - r.left) / r.width * PANEL_W;
    const t = live.t0 + (x - PANEL_PAD.l) / (PANEL_W - PANEL_PAD.l - PANEL_PAD.r) * (live.t1 - live.t0);
    showCrosshair(t);
  };
  for (const svg of charts()) {
    svg.onpointermove = move;
    svg.onpointerleave = () => showCrosshair(null);
  }
}

// showCrosshair puts the crosshair at t on every chart (null hides it) and
// writes each chart's value there.
function showCrosshair(t) {
  const live = panel.live, view = el("liveout");
  for (const svg of view.querySelectorAll("svg.pchart")) {
    const line = svg.querySelector(".pcross");
    if (t == null) { line.setAttribute("visibility", "hidden"); continue; }
    const x = panelX(t, live.t0, live.t1).toFixed(1);
    line.setAttribute("x1", x);
    line.setAttribute("x2", x);
    line.setAttribute("visibility", "visible");
  }
  const row = t == null ? null : panelNearest(live.traffic, t);
  for (const span of view.querySelectorAll("[data-val]")) {
    const c = PANEL_TRAFFIC[panel.mode].find(x => x.key === span.dataset.val);
    span.textContent = row && c ? panelNum(row[c.key], c.unit) + (c.unit ? " " + c.unit : "") : "";
  }
  for (const span of view.querySelectorAll("[data-role-val]")) {
    const role = span.dataset.roleVal;
    span.textContent = row ? `${panelCounts(row.provided, role) ?? "-"} → ${panelCounts(row.suggested, role) ?? "-"}` : "";
  }
  el("liveat").textContent = row ? new Date(row.t * 1000).toISOString().slice(0, 16).replace("T", " ") + " UTC" : "";
}

// wireLive wires the Live view's buttons.
function wireLive() {
  el("liverun").onclick = runLive;
  for (const m of ["requests", "tokens"]) el("livemode-" + m).onclick = () => { panel.mode = m; renderLive(); };
  // A statistic picked on a chart is the SLO's: the bar above the tabs and
  // the What-if view move with it.
  el("livelatency").onclick = e => {
    const b = e.target.closest("button.pstat");
    if (!b) return;
    const sel = el(b.dataset.kind + "stat");
    if (![...sel.options].some(o => o.value === b.dataset.stat)) return;
    sel.value = b.dataset.stat;
    sel.onchange();
    renderLive();
  };
  wireTie();
}

// panelTieReset starts the tied sliders from the source's own traffic and
// the rate the knobs hold.
function panelTieReset(inputs, k) {
  const w = panelWin(inputs);
  panel.tie = {v: {lambda: k && k.rate > 0 ? k.rate : 1, I: w.I > 0 ? w.I : 1000, h: w.h != null ? Math.min(w.h, 0.99) : 0, O: w.O > 0 ? w.O : 200},
    touched: {}, locks: {O: true, lambda: false}, note: w.h == null ? "h: the source states no prefix hit; 0 is assumed until moved" : ""};
}

// renderTie writes the tied sliders' values from panel.tie.
function renderTie() {
  const tie = panel.tie;
  if (!tie) return;
  if (state.k && state.k.rate > 0 && Math.abs(state.k.rate - tie.v.lambda) > 1e-9) tie.v.lambda = state.k.rate;
  if (state.k && state.k.outputTokens > 0 && Math.abs(state.k.outputTokens - tie.v.O) > 0.5) tie.v.O = state.k.outputTokens;
  const t = panelTied(tie.v);
  for (const key of PANEL_TIE_KEYS) {
    const box = el("tie-" + key);
    if (!box || document.activeElement === box) continue;
    box.value = key === "h" ? t[key].toFixed(4) : String(Math.round(t[key] * 100) / 100);
  }
  el("tie-lock-lambda").checked = !!tie.locks.lambda;
  el("tie-lock-o").checked = !!tie.locks.O;
  el("tienote").textContent = [tie.note, tie.why || "", panel.lastMs ? panelTiming(panel.lastMs, panel.lastHeader) : ""].filter(Boolean).join(" · ");
}

// wireTie moves the tied quantities as a box changes, and asks a plan.
function wireTie() {
  for (const key of PANEL_TIE_KEYS) {
    const box = el("tie-" + key);
    box.onchange = () => {
      const tie = panel.tie, x = +box.value;
      if (!tie || !state.k || !isFinite(x)) return;
      const r = panelTieMove(tie.v, key, x, tie.locks);
      tie.why = r.v ? (r.stopped ? r.why : "") : r.why;
      if (r.v) {
        for (const q of ["I", "h"]) if (Math.abs(r.v[q] - tie.v[q]) > 1e-9) tie.touched[q] = true;
        tie.v = r.v;
        state.k.rate = r.v.lambda;
        state.k.concurrency = null;
        state.k.outputTokens = r.v.O;
        el("outtok").value = Math.round(r.v.O);
        schedule(150);
      }
      renderTie();
    };
  }
  el("tie-lock-lambda").onchange = () => { if (panel.tie) { panel.tie.locks.lambda = el("tie-lock-lambda").checked; renderTie(); } };
  el("tie-lock-o").onchange = () => { if (panel.tie) { panel.tie.locks.O = el("tie-lock-o").checked; renderTie(); } };
  el("tie-reset").onclick = () => { if (state.inputs) { panelTieReset(state.inputs, state.k); schedule(0); renderTie(); } };
}
