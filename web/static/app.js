// sucrose web page: the daily view (home) and the settings form.
// Plain JavaScript, no framework. The pure helpers at the top are tested with
// Node (web/js_test.mjs); everything below them needs a browser.
"use strict";

(function () {
  // ---------------------------------------------------------------- helpers

  const MMOL = 18.0182; // mg/dL per mmol/L, as Nightscout

  // toUnit converts mg/dL to the unit shown: mmol/L with one decimal, or
  // whole mg/dL.
  function toUnit(mgdl, unit) {
    if (unit === "mmol") return Math.round((mgdl / MMOL) * 10) / 10;
    return Math.round(mgdl);
  }

  // formatBG is a glucose value as text in the unit ("6.7" or "121").
  function formatBG(mgdl, unit) {
    if (mgdl == null || !isFinite(mgdl)) return "–";
    const v = toUnit(mgdl, unit);
    return unit === "mmol" ? v.toFixed(1) : String(v);
  }

  function unitLabel(unit) {
    return unit === "mmol" ? "mmol/L" : "mg/dL";
  }

  // rangeOf names the range a value is in, with the limits r (mg/dL).
  function rangeOf(mgdl, r) {
    if (mgdl < r.veryLow) return "veryLow";
    if (mgdl < r.low) return "low";
    if (mgdl > r.veryHigh) return "veryHigh";
    if (mgdl > r.high) return "high";
    return "target";
  }

  const ARROWS = {
    DoubleUp: "⇈", SingleUp: "↑", FortyFiveUp: "↗", Flat: "→",
    FortyFiveDown: "↘", SingleDown: "↓", DoubleDown: "⇊",
    "NOT COMPUTABLE": "?", "RATE OUT OF RANGE": "⇕",
  };

  function arrowOf(direction) {
    return ARROWS[direction] || "";
  }

  // formatDelta is the change since the last reading, with its sign.
  function formatDelta(deltaMgdl, unit) {
    if (deltaMgdl == null || !isFinite(deltaMgdl)) return "";
    const v = unit === "mmol" ? Math.round((deltaMgdl / MMOL) * 10) / 10 : Math.round(deltaMgdl);
    const text = unit === "mmol" ? Math.abs(v).toFixed(1) : String(Math.abs(v));
    return (v < 0 ? "−" : "+") + text;
  }

  // ageText says how long ago ms was, at now.
  function ageText(ms, now) {
    const min = Math.floor((now - ms) / 60000);
    if (min < 1) return "just now";
    if (min < 60) return min + " min ago";
    const h = Math.floor(min / 60);
    if (h < 48) return h + " h ago";
    return Math.floor(h / 24) + " days ago";
  }

  const STALE_MS = 10 * 60 * 1000;
  const HOURS = [3, 6, 12, 24, 48, 168];

  // fetchHours: at least a day is fetched, so the graph can be dragged back.
  function fetchHours(hours) {
    return Math.max(hours, 24);
  }

  // liveView is the shown window (epoch seconds): the last `hours` up to `to`.
  function liveView(to, hours) {
    return { min: to - hours * 3600, max: to };
  }

  // panView moves view by dt seconds, kept inside bounds (the fetched data).
  function panView(view, dt, bounds) {
    const width = view.max - view.min;
    let min = view.min + dt;
    min = Math.max(bounds.min, Math.min(min, bounds.max - width));
    return { min, max: min + width };
  }

  // near returns the indexes of times within tol seconds of t.
  function near(times, t, tol) {
    const out = [];
    for (let i = 0; i < times.length; i++) {
      if (Math.abs(times[i] - t) <= tol) out.push(i);
    }
    return out;
  }

  // readoutText describes the moment t (epoch seconds) for the line under
  // the graph: the glucose there and any carbs, bolus or SMB nearby.
  function readoutText(t, glucose, carbs, bolus, unit, tol, timeText) {
    const parts = [timeText];
    if (glucose != null) parts.push(formatBG(glucose, unit) + " " + unitLabel(unit));
    for (const i of near(carbs.t, t, tol)) parts.push("carbs " + Math.round(carbs.g[i]) + " g");
    for (const i of near(bolus.t, t, tol)) {
      parts.push((bolus.smb[i] ? "SMB " : "bolus ") + Number(bolus.u[i].toFixed(2)) + " U");
    }
    return parts.join(" · ");
  }

  const lib = {
    MMOL, toUnit, formatBG, unitLabel, rangeOf, arrowOf, formatDelta, ageText, HOURS,
    fetchHours, liveView, panView, near, readoutText,
  };
  globalThis.sucroseLib = lib;
  if (typeof document === "undefined") return; // loaded by the Node tests

  // ---------------------------------------------------------------- preferences

  // Per-browser choices. Storage may be unavailable (private mode, blocked);
  // the page then works with the defaults.
  function pref(name, fallback) {
    try {
      return localStorage.getItem("sucrose." + name) || fallback;
    } catch (e) {
      return fallback;
    }
  }

  function setPref(name, value) {
    try {
      localStorage.setItem("sucrose." + name, value);
    } catch (e) {
      // not remembered; fine
    }
  }

  const page = document.body.dataset.page;
  if (page === "settings") {
    settingsPage();
    return;
  }
  if (page !== "home") return;

  // ---------------------------------------------------------------- daily view

  let unit = pref("unit", "mgdl") === "mmol" ? "mmol" : "mgdl";
  let hours = Number(pref("hours", "6"));
  if (HOURS.indexOf(hours) < 0) hours = 6;
  let data = null; // the last /data answer
  let chart = null;
  // view is the shown window (epoch seconds). live: it follows "now"; dragging
  // the graph back stops that, a double click starts it again.
  let view = null;
  let live = true;

  const $ = (id) => document.getElementById(id);

  function css(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  function setText(id, text) {
    $(id).textContent = text; // textContent: shown as text, never as HTML
  }

  async function load() {
    try {
      const resp = await fetch("/data?hours=" + fetchHours(hours), { cache: "no-store" });
      if (!resp.ok) throw new Error("HTTP " + resp.status);
      data = await resp.json();
      setText("error", "");
    } catch (e) {
      setText("error", "Could not load data (" + e.message + ").");
      return;
    }
    render();
  }

  function render() {
    if (!data) return;
    const bounds = { min: data.from / 1000, max: data.to / 1000 };
    const width = hours * 3600;
    if (live || !view || view.max - view.min !== width) {
      view = liveView(bounds.max, hours);
      live = true;
    } else {
      view = panView(view, 0, bounds); // a refresh keeps a dragged view, inside the new data
    }
    renderCurrent();
    renderStatus();
    renderChart();
  }

  function renderCurrent() {
    const c = data.current;
    const box = $("current");
    if (!c) {
      setText("bg", "–");
      setText("arrow", "");
      setText("delta", "");
      setText("age", "no readings");
      return;
    }
    setText("bg", formatBG(c.v, unit));
    setText("arrow", arrowOf(c.direction));
    setText("delta", formatDelta(c.delta, unit));
    setText("unitlabel", unitLabel(unit));
    setText("age", ageText(c.t, Date.now()));
    box.dataset.range = rangeOf(c.v, data.ranges);
    box.classList.toggle("stale", Date.now() - c.t > STALE_MS);
  }

  function renderStatus() {
    const s = data.status || {};
    const num = (v, digits, suffix) => (v == null ? "–" : Number(v).toFixed(digits) + suffix);
    setText("iob", num(s.iob, 2, " U"));
    setText("cob", num(s.cob, 0, " g"));
    setText("loop", s.loopAt ? ageText(s.loopAt, Date.now()) : "–");
    setText("reservoir", num(s.reservoir, 1, " U"));
    setText("pumpbat", num(s.pumpBattery, 0, " %"));
    setText("phonebat", num(s.phoneBattery, 0, " %"));
  }

  function chartSize() {
    const el = $("chart");
    return { width: el.clientWidth, height: Math.max(220, Math.min(420, Math.round(window.innerHeight * 0.5))) };
  }

  // drawBand shades the target range behind everything.
  function drawBand(u) {
    const r = data.ranges;
    const ctx = u.ctx;
    const top = u.valToPos(r.high, "y", true);
    const bottom = u.valToPos(r.low, "y", true);
    ctx.save();
    ctx.fillStyle = css("--band");
    ctx.fillRect(u.bbox.left, top, u.bbox.width, bottom - top);
    ctx.restore();
  }

  // drawDots draws each reading as a dot coloured by its range.
  function drawDots(u) {
    const g = data.glucose;
    const ctx = u.ctx;
    const px = uPlot.pxRatio;
    const colors = {
      veryLow: css("--very-low"), low: css("--low"), target: css("--target"),
      high: css("--high"), veryHigh: css("--very-high"),
    };
    const radius = (hours > 24 ? 1.5 : 2.5) * px;
    ctx.save();
    ctx.beginPath();
    ctx.rect(u.bbox.left, u.bbox.top, u.bbox.width, u.bbox.height);
    ctx.clip();
    const left = u.bbox.left, right = u.bbox.left + u.bbox.width;
    for (let i = 0; i < g.t.length; i++) {
      const x = u.valToPos(g.t[i], "x", true);
      if (x < left - radius || x > right + radius) continue; // outside the shown window
      const y = u.valToPos(g.v[i], "y", true);
      ctx.fillStyle = colors[rangeOf(g.v[i], data.ranges)];
      ctx.beginPath();
      ctx.arc(x, y, radius, 0, 2 * Math.PI);
      ctx.fill();
    }
    ctx.restore();
  }

  // drawMarkers draws carbs at the bottom and boluses at the top of the plot,
  // each with a small label (SMBs smaller, and labelled only up to 6 hours).
  function drawMarkers(u) {
    const ctx = u.ctx;
    const px = uPlot.pxRatio;
    const left = u.bbox.left, right = u.bbox.left + u.bbox.width;
    ctx.save();
    ctx.font = 11 * px + "px system-ui, sans-serif";
    ctx.textAlign = "center";

    const c = data.carbs;
    ctx.fillStyle = css("--carbs");
    const cy = u.bbox.top + u.bbox.height - 8 * px;
    for (let i = 0; i < c.t.length; i++) {
      const x = u.valToPos(c.t[i], "x", true);
      if (x < left || x > right) continue;
      ctx.beginPath();
      ctx.arc(x, cy, 5 * px, 0, 2 * Math.PI);
      ctx.fill();
      ctx.fillText(Math.round(c.g[i]) + "g", x, cy - 9 * px);
    }

    const b = data.bolus;
    ctx.fillStyle = css("--insulin");
    const by = u.bbox.top + 4 * px;
    for (let i = 0; i < b.t.length; i++) {
      const x = u.valToPos(b.t[i], "x", true);
      if (x < left || x > right) continue;
      const size = (b.smb[i] ? 3.5 : 6) * px;
      ctx.beginPath(); // a triangle pointing down
      ctx.moveTo(x - size, by);
      ctx.lineTo(x + size, by);
      ctx.lineTo(x, by + size * 1.6);
      ctx.fill();
      if (!b.smb[i] || hours <= 6) {
        const units = b.u[i] < 1 ? b.u[i].toFixed(2) : b.u[i].toFixed(1);
        ctx.fillText(units.replace(/0$/, "").replace(/\.$/, "") + "U", x, by + size * 1.6 + 11 * px);
      }
    }
    ctx.restore();
  }

  function renderChart() {
    const el = $("chart");
    const opts = {
      ...chartSize(),
      scales: {
        x: { time: true, range: () => [view.min, view.max] },
        y: { range: (u, min, max) => [Math.min(40, min ?? 40), Math.max(300, (max ?? 0) + 20)] },
      },
      axes: [
        { stroke: css("--fg"), grid: { stroke: css("--grid") }, ticks: { stroke: css("--grid") } },
        {
          stroke: css("--fg"), grid: { stroke: css("--grid") }, ticks: { stroke: css("--grid") },
          values: (u, ticks) => ticks.map((v) => formatBG(v, unit)),
        },
      ],
      series: [
        {},
        {
          label: "Glucose (" + unitLabel(unit) + ")",
          stroke: css("--target"),
          paths: () => null, // no line: the dots are drawn by drawDots
          points: { show: false },
          value: (u, v) => formatBG(v, unit),
        },
      ],
      legend: { show: false }, // the readout line under the graph replaces it
      cursor: { points: { show: false }, drag: { x: false, y: false } },
      hooks: { drawClear: [drawBand], draw: [drawDots, drawMarkers], setCursor: [showReadout], ready: [enablePan] },
    };
    if (chart) chart.destroy();
    chart = new uPlot(opts, [data.glucose.t, data.glucose.v], el);
    setText("readout", "Hover or tap the graph for values; drag it sideways to go back.");
  }

  // showReadout names the values under the cursor: glucose, and carbs, bolus
  // or SMB within about 8 pixels (at least 5 minutes) of it.
  function showReadout(u) {
    const idx = u.cursor.idx;
    const left = u.cursor.left;
    if (left == null || left < 0) return;
    const t = u.posToVal(left, "x");
    const tol = Math.max(300, ((view.max - view.min) / u.bbox.width) * uPlot.pxRatio * 8);
    const glucose = idx != null && Math.abs(data.glucose.t[idx] - t) <= tol ? data.glucose.v[idx] : null;
    const at = new Date(t * 1000);
    const time = hours > 24
      ? at.toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" })
      : at.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    setText("readout", readoutText(t, glucose, data.carbs, data.bolus, unit, tol, time));
  }

  // enablePan lets the mouse or a finger drag the graph sideways. Pointer
  // events cover both; "touch-action: pan-y" in the CSS keeps vertical
  // scrolling of the page working on a phone.
  function enablePan(u) {
    const over = u.over; // uPlot's element on top of the plot area
    let startX = null;
    let startView = null;
    over.addEventListener("pointerdown", (e) => {
      startX = e.clientX;
      startView = view;
      over.setPointerCapture(e.pointerId); // keep getting moves outside the element
    });
    over.addEventListener("pointermove", (e) => {
      if (startX == null) return;
      const secondsPerPixel = (startView.max - startView.min) / over.clientWidth;
      const bounds = { min: data.from / 1000, max: data.to / 1000 };
      view = panView(startView, -(e.clientX - startX) * secondsPerPixel, bounds);
      live = view.max >= bounds.max;
      u.setScale("x", { min: view.min, max: view.max });
    });
    const end = () => {
      startX = null;
    };
    over.addEventListener("pointerup", end);
    over.addEventListener("pointercancel", end);
    over.addEventListener("dblclick", () => {
      live = true;
      view = liveView(data.to / 1000, hours);
      u.setScale("x", { min: view.min, max: view.max });
    });
  }

  // ---------------------------------------------------------------- controls

  function markButtons() {
    document.querySelectorAll("[data-hours]").forEach((b) => {
      b.setAttribute("aria-pressed", Number(b.dataset.hours) === hours ? "true" : "false");
    });
    setText("unit", unit === "mmol" ? "mmol/L" : "mg/dL");
  }

  document.querySelectorAll("[data-hours]").forEach((b) => {
    b.addEventListener("click", () => {
      hours = Number(b.dataset.hours);
      live = true;
      setPref("hours", String(hours));
      markButtons();
      load();
    });
  });
  $("unit").addEventListener("click", () => {
    unit = unit === "mmol" ? "mgdl" : "mmol";
    setPref("unit", unit);
    markButtons();
    render();
  });

  window.addEventListener("resize", () => {
    if (chart) chart.setSize(chartSize());
  });
  // Dark mode follows the system: redraw with the new colours.
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", render);
  // Fresh data every minute, and at once when the tab becomes visible again.
  setInterval(() => {
    if (!document.hidden) load();
  }, 60000);
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) load();
  });
  setInterval(() => {
    if (data) renderCurrent(); // keep "minutes ago" current
  }, 30000);

  markButtons();
  load();

  // ---------------------------------------------------------------- settings

  // settingsPage shows the range limits in the browser's unit; the form sends
  // the unit along, and the server converts back to mg/dL.
  function settingsPage() {
    const u = pref("unit", "mgdl") === "mmol" ? "mmol" : "mgdl";
    document.querySelector("input[name=unit]").value = u;
    document.querySelectorAll(".unitname").forEach((el) => {
      el.textContent = unitLabel(u);
    });
    if (u !== "mmol") return;
    document.querySelectorAll("input[data-mgdl]").forEach((input) => {
      input.step = "0.1";
      input.value = toUnit(Number(input.dataset.mgdl), "mmol").toFixed(1);
    });
  }
})();
