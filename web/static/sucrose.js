"use strict";
(() => {
/* ---------- server ----------
   range(from, to): unix seconds, from inclusive, to exclusive. Resolves to
     { glucose: [[t, mg/dL], ...], carbs: [[t, g], ...], bolus: [[t, U], ...], smb: [[t, U], ...] }, sorted by time.
   status(): { iob, cob, loop (unix s), reservoir, pumpBattery, phoneBattery, trend? }. Leave out what you don't have.
   trend is optional and takes the usual CGM names, such as "FortyFiveUp"; without it the arrow is worked out here. */
const getJSON = async url => { const r = await fetch(url); if (!r.ok) throw new Error(`The server answered ${r.status}`); return r.json() };
// sucrose serves these next to the page (its /api/ belongs to the Nightscout API).
const API = window.SAMPLE || {
  range: (from, to) => getJSON(`/data?from=${Math.floor(from)}&to=${Math.ceil(to)}`),
  status: () => getJSON("/status"),
  ranges: () => getJSON("/ranges"),   // { veryLow, low, target, high, veryHigh } in mg/dL
  profile: () => getJSON("/profile"), // the same answer the Admin page uses; only active and switches are read here
  days: () => getJSON(`/days?tz=${encodeURIComponent(zone())}`), // { days: ["2026-03-01", ...] }: the local dates with data
};
// basal: segments [from, to, rate U/h, scheduled U/h (-1 unknown), temp 0|1]; the others [time, value].
const NONE = { glucose: [], carbs: [], bolus: [], smb: [], basal: [] };
const loadRange = async (from, to) => { const d = await API.range(from, to), out = {}; for (const k in NONE) out[k] = (d[k] || []).map(p => k === "basal" ? p.map(Number) : [+p[0], +p[1]]); return out };

/* ---------- settings ---------- */
const STALE = 10, LOOP_LATE = 15, RESERVOIR_LOW = 20, BATTERY_LOW = 20; // minutes, minutes, units, percent
const LIM = { vlow: 54, low: 70, target: 100, high: 180, vhigh: 250 };  // mg/dL, replaced by /ranges
const CONSENSUS = [54, 70, 180, 250];
async function loadRanges() { // an answer that is missing or out of order leaves the values as they are
  const r = await API.ranges().catch(() => null); if (!r) return;
  units = oneOf(["mgdl", "mmol"], r.units, units); // the unit is a server setting, sent with the ranges
  const v = [r.veryLow, r.low, r.target ?? 100, r.high, r.veryHigh].map(Number);
  if (v.every((x, i) => x > 0 && (!i || x > v[i - 1]))) [LIM.vlow, LIM.low, LIM.target, LIM.high, LIM.vhigh] = v;
}
const LEVELS = ["very-low", "low", "target", "high", "very-high"];
const NAMES = { "very-low": "Very low", low: "Low", target: "In range", high: "High", "very-high": "Very high" };
const level = v => v < LIM.vlow ? "very-low" : v < LIM.low ? "low" : v <= LIM.high ? "target" : v <= LIM.vhigh ? "high" : "very-high";

/* ---------- helpers ---------- */
const $ = id => document.getElementById(id);
const store = { get(k) { try { return localStorage.getItem(k) } catch { return null } }, set(k, v) { try { localStorage.setItem(k, v) } catch {} } };
const oneOf = (list, v, dflt) => list.includes(v) ? v : dflt;
let units = "mgdl"; // until /ranges says (loadRanges)
const unitName = () => units === "mmol" ? "mmol/L" : "mg/dL";
const gl = v => units === "mmol" ? (v / 18.0182).toFixed(1) : String(Math.round(v)); // 18.0182 as Nightscout
const u1 = v => (Math.round(v * 10) / 10).toFixed(1), u2 = v => String(Math.round(v * 100) / 100), r0 = v => String(Math.round(v));
const pct = v => v > 0 && v < 1 ? "<1%" : Math.round(v) + "%";
const dur = min => { min = Math.round(min); const h = Math.floor(min / 60), m = min % 60; return h && m ? `${h}h ${m}m` : h ? `${h}h` : `${m}m` };
const h12 = new Intl.DateTimeFormat([], { hour: "numeric" }).resolvedOptions().hour12;
const clock = t => new Date(t * 1000).toLocaleTimeString([], { hour: h12 ? "numeric" : "2-digit", minute: "2-digit" });
const dateText = (d, o) => d.toLocaleDateString([], o);
const midnight = (d = new Date(), add = 0) => new Date(d.getFullYear(), d.getMonth(), d.getDate() + add);
const iso = d => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
const sec = d => d.getTime() / 1000, nowSec = () => Date.now() / 1000;
const sum = a => a.reduce((s, p) => s + p[1], 0);
// monthGrid: month m (0 = January) of year y as weeks from Sunday (Israel); each
// cell is null (another month) or { date, state }, state = stateOf(date).
const monthGrid = (y, m, stateOf) => {
  const cells = Array(new Date(y, m, 1).getDay()).fill(null);
  for (let d = 1; d <= new Date(y, m + 1, 0).getDate(); d++) { const date = new Date(y, m, d); cells.push({ date, state: stateOf(date) }) }
  while (cells.length % 7) cells.push(null);
  return Array.from({ length: cells.length / 7 }, (_, i) => cells.slice(i * 7, i * 7 + 7));
};
// dayState: "data" (something stored that day), "empty" (nothing stored, but
// between the first stored day and today: shown gray, can be chosen to see the
// gap) or "off" (before the first stored day, or to come: can't be chosen).
// has: the Set of dates with data, null when unknown (then every past day is "data").
const dayState = (d, has, first, today) => d > today ? "off" : !has ? "data" : has.has(iso(d)) ? "data" : first && d >= first ? "empty" : "off";
// within cuts d to [a, b): points inside it, and basal segments cut at its edges.
const within = (d, a, b) => { const o = {}; for (const k in NONE) o[k] = k === "basal" ? d[k].filter(s => s[1] > a && s[0] < b).map(s => [Math.max(s[0], a), Math.min(s[1], b), s[2], s[3], s[4]]) : d[k].filter(p => p[0] >= a && p[0] < b); return o };
// basalUnits: the insulin of basal segments, U.
const basalUnits = segs => segs.reduce((u, s) => u + s[2] * (s[1] - s[0]) / 3600, 0);
// basalText: "Basal 0.85 U/h", "Basal 1.20 U/h temp".
const basalText = (rate, temp) => `Basal ${rate.toFixed(2)} U/h${temp ? " temp" : ""}`;
const nearest = (list, t, reach) => { let best = null; for (const p of list) if (Math.abs(p[0] - t) <= reach && (!best || Math.abs(p[0] - t) < Math.abs(best[0] - t))) best = p; return best };

// Text only, so nothing from the server is read as HTML. Sizes go through .style (CSSOM), which the CSP allows.
const el = (tag, props = {}, ...kids) => {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) k === "css" ? Object.assign(e.style, v) : k.startsWith("aria-") || k === "role" ? e.setAttribute(k, v) : e[k] = v;
  e.append(...kids.filter(k => k != null && k !== false));
  return e;
};
// tdd: the insulin per day of a period: bolus, SMB and basal.
const tdd = st => st.bolusPerDay + st.smbPerDay + (st.basalPerDay || 0);
const fig = (label, value, unit, sub, key) => el("div", {}, el("dt", {}, key && el("i", { className: "key " + key }), label), el("dd", {}, value, unit && el("small", {}, unit)), sub && el("dd", { className: "sub" }, sub));
const press = (id, v) => { for (const b of $(id).children) b.setAttribute("aria-pressed", b.dataset.v === String(v)) };

let C = {};
const readColors = () => { const s = getComputedStyle(document.documentElement); for (const k of ["bg", "fg", "mute", "field", "grid", "band", "carbs", "insulin", ...LEVELS]) C[k] = s.getPropertyValue("--" + k).trim() };

/* ---------- statistics ---------- */
function stats(g) {
  const n = g.length; if (!n) return null;
  const share = Object.fromEntries(LEVELS.map(k => [k, 0]));
  let s = 0, lo = g[0], hi = g[0];
  for (const p of g) { share[level(p[1])] += 100 / n; s += p[1]; if (p[1] < lo[1]) lo = p; if (p[1] > hi[1]) hi = p }
  const mean = s / n, sd = Math.sqrt(g.reduce((a, p) => a + (p[1] - mean) ** 2, 0) / n);
  for (const k of LEVELS) if (share[k] < 1e-9) share[k] = 0;
  return { n, mean, sd, cv: sd / mean * 100, gmi: 3.31 + .02392 * mean, share, lo, hi };
}
const quantile = (a, q) => { const i = (a.length - 1) * q, f = Math.floor(i); return a[f] + ((a[f + 1] ?? a[f]) - a[f]) * (i - f) };

/* ---------- forecast (the latest loop run's curves, sent with /status) ----------
   status.forecast: { at: unix s, iob: [mg/dL every 5 min from at], cob, uam, zt }, only the curves AAPS sent.
   status.curves: { iob: { on, color }, ... } from the Admin page. */
const CURVES = { // AAPS's colors, light and dark
  iob: { name: "IOB", light: "#1e88e5", dark: "#64b5f6" }, cob: { name: "COB", light: "#fb8c00", dark: "#ffb74d" },
  uam: { name: "UAM", light: "#c9bd60", dark: "#e6d39a" }, zt: { name: "ZT", light: "#00d2d2", dark: "#4dd4d4" },
};
const FORECAST_AGE = 15 * 60; // seconds: an older forecast is not drawn (the server leaves it out too)
const aheadOf = w => Math.min(w / 3, 4 * 3600); // room after now: a third of the view, at most 4 hours
// curvesOf: the curves to draw, [{ key, name, color, at, values }]. A color left at
// AAPS's default takes AAPS's lighter one in dark mode; a chosen color stays.
const curvesOf = (status, dark, now) => {
  const f = status && status.forecast, set = status && status.curves;
  if (!f || !set || !(now - f.at <= FORECAST_AGE)) return [];
  return Object.keys(CURVES).filter(k => set[k] && set[k].on && Array.isArray(f[k]) && f[k].length).map(k => {
    const d = CURVES[k], color = !set[k].color || set[k].color === d.light ? (dark ? d.dark : d.light) : set[k].color;
    return { key: k, name: d.name, color, at: f.at, values: f[k] };
  });
};
// keepAt: the window w seconds wide that shows time t at fraction f of its width
// (0 the left edge, 1 the right), moved left only as far as needed not to end
// after end. A range change uses it to keep the picked time where it was.
const keepAt = (t, f, w, end) => { const to = Math.min(t + (1 - f) * w, end); return { from: to - w, to } };
// forecastEnd: the time of the last step of the longest curve (0 without curves).
const forecastEnd = list => Math.max(0, ...list.map(c => c.at + (c.values.length - 1) * 300));
// forecastAt: a curve's value at t (unix s), from the nearest 5-minute step; null outside it.
const forecastAt = (c, t) => { const i = Math.round((t - c.at) / 300); return i >= 0 && i < c.values.length ? c.values[i] : null };

// Loaded by the Node tests (web/js_test.mjs), which have no page: hand over the
// pure functions and stop here.
if (typeof document === "undefined") { globalThis.sucroseLib = { stats, quantile, level, trendOf, nearest, LIM, monthGrid, dayState, iso, aheadOf, curvesOf, forecastAt, forecastEnd, keepAt, within, basalUnits }; return }
function tirBar(node, st) {
  node.replaceChildren(...(st ? LEVELS.filter(k => st.share[k]).map(k => el("i", { className: k, css: { flex: st.share[k] }, title: `${NAMES[k]} ${pct(st.share[k])}` })) : [el("i", { className: "none", css: { flex: 1 } })]));
  node.setAttribute("aria-label", st ? LEVELS.map(k => `${NAMES[k]} ${pct(st.share[k])}`).join(", ") : "No readings");
}

/* A phone has no hover, so the hover texts (title) also show on a tap: on a
   time-in-range bar every part (its parts can be too thin to hit, so the one
   tapped is bold), elsewhere the element's own text. Another tap, scrolling or
   4 seconds hide it. A mouse keeps the browser's own hover text. */
const tip = el("div", { className: "tip", role: "status", hidden: true });
let tipTimer;
const hideTip = () => { tip.hidden = true; clearTimeout(tipTimer) };
document.addEventListener("pointerup", e => {
  if (e.pointerType === "mouse") return;
  const bar = e.target.closest(".tir"), one = e.target.closest("[title]");
  const parts = bar ? [...bar.children].filter(i => i.title) : one && one.title ? [one] : [];
  if (!parts.length) return hideTip();
  tip.replaceChildren(...parts.map(i => el(i === e.target && parts.length > 1 ? "b" : "span", {}, i.title)));
  if (!tip.isConnected) document.body.append(tip);
  tip.hidden = false;
  const r = (bar || one).getBoundingClientRect(), w = tip.offsetWidth;
  Object.assign(tip.style, { left: scrollX + Math.max(8, Math.min(r.left + r.width / 2 - w / 2, innerWidth - w - 8)) + "px", top: scrollY + r.bottom + 8 + "px" });
  clearTimeout(tipTimer); tipTimer = setTimeout(hideTip, 4000);
});
addEventListener("scroll", hideTip, { passive: true });

/* ---------- drawing shared by all charts ---------- */
const FONT = "system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif", dpr = () => devicePixelRatio || 1;

// Hard-stop vertical gradient: the line takes the colour of the range it is in.
function rangeStroke(u) {
  const top = u.bbox.top, h = u.bbox.height, grad = u.ctx.createLinearGradient(0, top, 0, top + h);
  let last = 0;
  for (const [limit, k] of [[LIM.vhigh, "very-high"], [LIM.high, "high"], [LIM.low, "target"], [LIM.vlow, "low"], [-1e4, "very-low"]]) {
    const p = Math.min(1, Math.max(0, (u.valToPos(limit, "y", true) - top) / h));
    grad.addColorStop(last, C[k]); grad.addColorStop(p, C[k]); last = p;
  }
  return grad;
}
function paintBand(u) {
  const { ctx, bbox: b } = u, y = u.valToPos(LIM.high, "y", true);
  ctx.save(); ctx.fillStyle = C.band; ctx.fillRect(b.left, y, b.width, u.valToPos(LIM.low, "y", true) - y);
  const t = Math.round(u.valToPos(LIM.target, "y", true)); // the target level
  ctx.strokeStyle = C.target; ctx.globalAlpha = .9; ctx.lineWidth = 1.25 * dpr(); ctx.setLineDash([5 * dpr(), 4 * dpr()]);
  ctx.beginPath(); ctx.moveTo(b.left, t); ctx.lineTo(b.left + b.width, t); ctx.stroke(); ctx.restore();
}
// Fill the area where glucose leaves the target band, so the size of a high or low can be seen at a glance.
function paintExcursions(u) {
  const { ctx, bbox: b } = u, [X, Y] = u.data, x = v => u.valToPos(v, "x", true), y = v => u.valToPos(v, "y", true);
  for (const [limit, col, top, bot] of [[LIM.high, C.high, b.top, y(LIM.high)], [LIM.low, C.low, y(LIM.low), b.top + b.height]]) {
    ctx.save(); ctx.beginPath(); ctx.rect(b.left, top, b.width, bot - top); ctx.clip(); ctx.beginPath();
    const base = y(limit); let open = false, px = 0;
    for (let i = 0; i <= X.length; i++) {
      if (i < X.length && Y[i] != null) { px = x(X[i]); if (!open) { ctx.moveTo(px, base); open = true } ctx.lineTo(px, y(Y[i])) }
      else if (open) { ctx.lineTo(px, base); ctx.closePath(); open = false }
    }
    ctx.globalAlpha = .26; ctx.fillStyle = col; ctx.fill(); ctx.restore();
  }
}
// uPlot rows. The line breaks wherever readings are more than 16 minutes apart.
function toSeries(g) {
  const X = [], Y = []; let prev = 0;
  for (const [t, v] of g) { if (prev && t - prev > 960) { X.push(prev + 1); Y.push(null) } if (t > prev) { X.push(t); Y.push(v); prev = t } }
  return [X, Y];
}
// Ticks on local clock hours, as many as fit; midnight shows the date.
function xSplits(u) {
  const { min, max } = u.scales.x, room = u.bbox.width / dpr() / (h12 ? 62 : 56), hours = (max - min) / 3600;
  const step = [.25, .5, 1, 2, 3, 6, 12, 24, 48].find(s => hours / s <= room) || 48, out = [], d = midnight(new Date(min * 1000));
  for (let h = 0; ; h += step) { const t = sec(new Date(d.getFullYear(), d.getMonth(), d.getDate(), Math.floor(h), h % 1 * 60)); if (t > max) break; if (t >= min) out.push(t) }
  return out;
}
const xText = dates => (u, v) => v.map(t => { const d = new Date(t * 1000), h = d.getHours(); return d.getMinutes() || (!h12 && (h || !dates)) ? clock(t) : h || !dates ? `${h % 12 || 12} ${h < 12 ? "AM" : "PM"}` : dateText(d, { weekday: "short", day: "numeric" }) });
// The limits first, then the target and round numbers wherever a label still fits.
const yTicks = top => u => {
  const out = [], px = v => u.valToPos(v, "y");
  for (const v of [LIM.low, LIM.high, LIM.vhigh, LIM.target, LIM.vlow, 300, 350, 400]) if (v <= top && out.every(o => Math.abs(px(o) - px(v)) >= 13)) out.push(v);
  return out.sort((a, b) => a - b);
};
const axes = (top, dates) => {
  const base = { font: `13px ${FONT}`, stroke: () => C.mute, grid: { stroke: () => C.grid, width: 1 }, ticks: { show: false } };
  return [{ ...base, size: 28, gap: 7, splits: xSplits, values: xText(dates) },
    { ...base, scale: "y", size: 38, gap: 6, splits: yTicks(top), values: (u, v) => v.map(gl), grid: { ...base.grid, filter: (u, v) => v.map(x => x === LIM.target ? null : x) } }]; // the target has its own dashed line
};
const quiet = { stroke: "transparent", width: 0, points: { show: false } };
// The dot on the reading under the cursor; none when the cursor is after now (over the forecast).
const inFuture = u => u.cursor.left >= 0 && u.posToVal(u.cursor.left, "x") > nowSec();
const cursorDot = { size: 11, width: 2, stroke: u => inFuture(u) ? "transparent" : C.bg, fill: u => { const v = u.data[1][u.cursor.idx]; return v == null || inFuture(u) ? "transparent" : C[level(v)] } };
const setX = (u, px) => u.setCursor({ left: Math.min(u.over.clientWidth - 1, Math.max(0, px)), top: 10 });
const hideX = u => u.setCursor({ left: -10, top: -10 });
function arrowKeys(box, u) {
  box.onkeydown = e => {
    if (e.key === "Escape") { picked = null; return hideX(u) }
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
    e.preventDefault();
    const { min, max } = u.scales.x, stepBy = Math.max(300, (max - min) / 288) * (e.key === "ArrowLeft" ? -1 : 1);
    picked = (u.cursor.left >= 0 ? u.posToVal(u.cursor.left, "x") : (min + max) / 2) + stepBy;
    setX(u, u.valToPos(picked, "x"));
  };
}

/* ---------- now: current value and status ---------- */
const ARROWS = { DoubleUp: [-90, 2, "rising very fast"], SingleUp: [-90, 1, "rising fast"], FortyFiveUp: [-45, 1, "rising"], Flat: [0, 1, "steady"], FortyFiveDown: [45, 1, "falling"], SingleDown: [90, 1, "falling fast"], DoubleDown: [90, 2, "falling very fast"] };
function trendOf(g) {
  const last = g[g.length - 1], back = nearest(g.slice(0, -1), last[0] - 900, 330); if (!back) return null;
  const r = (last[1] - back[1]) / ((last[0] - back[0]) / 60), a = Math.abs(r), up = r > 0; // mg/dL per minute
  return a < 1 ? "Flat" : (a < 2 ? "FortyFive" : a < 3 ? "Single" : "Double") + (up ? "Up" : "Down");
}
let recent = [], status = {};
async function loadNow() {
  const t = nowSec();
  // A failed call keeps the last known value on screen; its age keeps counting and it turns stale.
  await Promise.all([
    loadRange(t - 3600, t + 60).then(d => { if (d.glucose.length) recent = d.glucose }).catch(() => {}),
    API.status().then(s => status = s || {}).catch(() => {}),
  ]);
  drawNow();
}
// The alarms in force (from /status), as the phones get them; no sound.
function drawAlarms() {
  const list = (status && status.alarms) || [];
  $("alarms").hidden = !list.length;
  $("alarms").replaceChildren(...list.map(a => el("p", { className: (a.level === 2 ? "urgent" : "warn") + (a.snoozed ? " snoozed" : "") }, a.title, a.snoozed ? el("small", {}, "snoozed on a phone") : "")));
}
function drawNow() {
  drawAlarms();
  const last = recent[recent.length - 1], box = $("sg");
  if (!last) { box.className = "sg empty"; $("sgValue").textContent = "–"; $("arrow").replaceChildren(); $("sgNote").replaceChildren("No reading", el("span", {}, "in the last hour")) }
  else {
    const age = Math.max(0, Math.floor((nowSec() - last[0]) / 60)), stale = age >= STALE, prev = recent[recent.length - 2];
    const diff = prev && last[0] - prev[0] < 960 ? last[1] - prev[1] : null, a = stale ? null : ARROWS[status.trend] || ARROWS[trendOf(recent)];
    box.className = "sg " + (stale ? "stale" : "is-" + level(last[1]));
    $("sgValue").textContent = gl(last[1]);
    $("arrow").replaceChildren(...(a ? Array.from({ length: a[1] }, () => {
      const s = document.createElementNS("http://www.w3.org/2000/svg", "svg"), p = document.createElementNS(s.namespaceURI, "path");
      s.setAttribute("viewBox", "0 0 24 24"); s.setAttribute("aria-hidden", "true"); p.setAttribute("d", "M4 12h16M13 5l7 7-7 7"); p.setAttribute("transform", `rotate(${a[0]} 12 12)`); s.append(p); return s;
    }) : []));
    const change = diff == null ? unitName() : `${diff > 0 ? "+" : diff < 0 ? "−" : "±"}${gl(Math.abs(diff))} ${unitName()}`;
    $("sgNote").replaceChildren(stale ? "Old reading" : change, el("span", {}, age < 1 ? "just now" : `${age > 59 ? dur(age) : age + " min"} ago`));
    box.setAttribute("aria-label", `${gl(last[1])} ${unitName()}, ${a ? a[2] : ""}`);
  }
  const s = status, has = v => v != null && Number.isFinite(+v), loop = has(s.loop) ? Math.max(0, Math.floor((nowSec() - s.loop) / 60)) : null;
  const item = (name, rest, value, warn) => el("div", { className: warn ? "warn" : "", title: warn || "" }, el("dt", {}, name, rest && el("span", { className: "full" }, " " + rest)), el("dd", {}, value));
  $("status").replaceChildren(
    item("IOB", "", has(s.iob) ? (+s.iob).toFixed(2) + " U" : "–"),
    item("COB", "", has(s.cob) ? r0(s.cob) + " g" : "–"),
    item("Loop", "", loop == null ? "–" : loop < 1 ? "now" : loop > 59 ? Math.floor(loop / 60) + " h" : loop + " min", loop >= LOOP_LATE && "The loop has not run lately"),
    item("Reservoir", "", has(s.reservoir) ? r0(s.reservoir) + " U" : "–", has(s.reservoir) && s.reservoir < RESERVOIR_LOW && "Reservoir is low"),
    item("Pump", "battery", has(s.pumpBattery) ? r0(s.pumpBattery) + "%" : "–", has(s.pumpBattery) && s.pumpBattery < BATTERY_LOW && "Pump battery is low"),
    item("Phone", "battery", has(s.phoneBattery) ? r0(s.phoneBattery) + "%" : "–", has(s.phoneBattery) && s.phoneBattery < BATTERY_LOW && "Phone battery is low"));
}

/* ---------- now: chart ---------- */
// picked: the time (unix s) chosen by a tap, a click or the arrow keys; null for
// none. It stays picked through range changes and redraws while it is in view.
let picked = null;
let hours = oneOf([3, 6, 12, 24, 48, 168], +store.get("hours"), 12), live = true, win = { from: 0, to: 0 }, data = NONE, shown = NONE, chart, panning = false, ticket = 0, failed = "";
const isDark = () => matchMedia("(prefers-color-scheme: dark)").matches;
const curves = () => curvesOf(status, isDark(), nowSec());
// liveEnd: where the live view of w seconds ends: now, or with a forecast to draw,
// a third of the view after now (at most 4 hours). Only the starting position:
// rightEnd is as far as dragging and the › button go, the end of the forecast.
const liveEnd = w => nowSec() + (curves().length ? aheadOf(w) : 0);
const rightEnd = w => Math.max(liveEnd(w), forecastEnd(curves()));
const atLive = w => Math.abs(win.to - liveEnd(w)) < 60;
// The area after now, faintly shaded, and the forecast curves as dashed lines.
function paintFuture(u) {
  const { ctx, bbox: b } = u, x = u.valToPos(nowSec(), "x", true);
  if (x >= b.left + b.width) return;
  ctx.save(); ctx.fillStyle = C.field; ctx.globalAlpha = .7; ctx.fillRect(Math.max(b.left, x), b.top, b.left + b.width - Math.max(b.left, x), b.height); ctx.restore();
}
function paintForecast(u) {
  const { ctx, bbox: b } = u, r = dpr();
  ctx.save(); ctx.beginPath(); ctx.rect(b.left, b.top, b.width, b.height); ctx.clip();
  ctx.lineWidth = 2 * r; ctx.setLineDash([7 * r, 5 * r]); ctx.lineJoin = "round";
  for (const c of curves()) {
    ctx.strokeStyle = c.color; ctx.beginPath();
    c.values.forEach((v, i) => { const x = u.valToPos(c.at + i * 300, "x", true), y = u.valToPos(v, "y", true); i ? ctx.lineTo(x, y) : ctx.moveTo(x, y) });
    ctx.stroke();
  }
  ctx.restore();
}
const LANES = [
  { key: "carbs", name: "Carbs", unit: "g", fmt: r0 },
  { key: "bolus", name: "Bolus", unit: "U", fmt: u2 },
  { key: "smb", name: "SMB", unit: "U", fmt: u2 },
];

// Carbs, bolus and SMB share the glucose plot, drawn behind the trace. Insulin rises from the time axis. SMBs
// have their own scale (square root, so 0.1 U is still a visible line) and every bolus stands taller than any SMB. Carbs are circles just above the insulin, low enough that the trace rarely reaches them.
const STRIP = 58, SMB_H = 26, BOLUS_H = 40, CARBS_Y = 67; // px: room under 40 mg/dL, tallest SMB and bolus, height of the carb circles
function paintTreatments(u) {
  const { ctx, bbox: b } = u, r = dpr(), dense = (u.scales.x.max - u.scales.x.min) / 3600 / (b.width / r), label = dense < .1;
  const base = b.top + b.height, x = t => u.valToPos(t, "x", true), inView = px => px >= b.left && px <= b.left + b.width;
  const maxB = Math.max(4, ...shown.bolus.map(p => p[1])), maxS = Math.max(.3, ...shown.smb.map(p => p[1])), slim = dense > .1 ? .5 : dense > .05 ? .7 : 1;
  const tall = { smb: v => SMB_H * Math.sqrt(Math.min(1, v / maxS)), bolus: v => SMB_H + 3 + (BOLUS_H - SMB_H - 3) * Math.min(1, v / maxB) };
  ctx.save(); ctx.textAlign = "center"; ctx.textBaseline = "alphabetic"; ctx.lineJoin = "round";
  // The basal: a pale area as tall as the bolus strip, the scheduled rate dashed.
  const maxR = Math.max(.5, ...shown.basal.flatMap(s => [s[2], s[3]])), bh = v => BOLUS_H * Math.min(1, v / maxR) * r;
  ctx.save(); ctx.beginPath(); ctx.rect(b.left, b.top, b.width, b.height); ctx.clip();
  ctx.fillStyle = C.insulin; ctx.globalAlpha = .18;
  for (const [a, z, rate] of data.basal) if (rate > 0) { const x0 = x(a), x1 = x(z); ctx.fillRect(x0, base - bh(rate), x1 - x0, bh(rate)) }
  ctx.globalAlpha = .75; ctx.strokeStyle = C.insulin; ctx.lineWidth = 1.25 * r; ctx.setLineDash([4 * r, 3 * r]); ctx.beginPath();
  let end = null;
  for (const [a, z, , sched] of data.basal) {
    if (sched < 0) { end = null; continue }
    const x0 = x(a), x1 = x(z), y = base - bh(sched);
    end === a ? ctx.lineTo(x0, y) : ctx.moveTo(x0, y); ctx.lineTo(x1, y); end = z;
  }
  ctx.stroke(); ctx.restore();
  ctx.fillStyle = C.insulin;
  for (const [key, w] of [["smb", 3], ["bolus", 5.5]]) for (const [t, v] of data[key]) {
    const px = x(t), bw = Math.max(1.25, w * slim) * r, h = tall[key](v) * r;
    if (inView(px)) { ctx.beginPath(); ctx.roundRect(px - bw / 2, base - h, bw, h, [bw / 2, bw / 2, 0, 0]); ctx.fill() }
  }
  if (label) {
    ctx.font = `600 ${12.5 * r}px ${FONT}`; ctx.strokeStyle = C.bg; ctx.lineWidth = 3 * r; ctx.fillStyle = C.fg;
    let end = -1e9;
    for (const [t, v] of data.bolus) {
      const px = x(t); if (!inView(px)) continue;
      const text = u2(v), half = ctx.measureText(text).width / 2, tx = Math.min(b.left + b.width - half - 2 * r, Math.max(b.left + half + 2 * r, px));
      if (tx - half < end + 4 * r) continue;
      const ty = base - (tall.bolus(v) + 4) * r;
      ctx.strokeText(text, tx, ty); ctx.fillText(text, tx, ty); end = tx + half;
    }
  }
  const R = (label ? 10.5 : 3) * r; let lastX = -1e9;
  ctx.font = `650 ${11.5 * r}px ${FONT}`; ctx.textBaseline = "middle"; ctx.lineWidth = 1.5 * r; ctx.strokeStyle = C.bg;
  for (const [t, v] of data.carbs) {
    const px = x(t); if (!inView(px)) continue;
    let cx = Math.min(b.left + b.width - R, Math.max(b.left + R, px)); const cy = base - CARBS_Y * r;
    if (label) cx = Math.max(cx, lastX + 1.9 * R); // entries close together sit side by side; the readout has exact times
    lastX = cx;
    ctx.beginPath(); ctx.arc(cx, cy, R, 0, 7); ctx.fillStyle = C.carbs; ctx.fill(); if (label) ctx.stroke();
    if (label) { ctx.fillStyle = "#10262b"; ctx.fillText(r0(v), cx, cy + .5 * r) }
  }
  ctx.restore();
}
// The profile in force along the top edge, as AAPS picks it: a timed switch that is still running wins,
// otherwise the latest one without an end.
const STRIP_TOP = 22;
let switches = [], profileAt = 0;
async function loadProfile() {
  if (Date.now() - profileAt < 300000) return;
  try {
    const p = await API.profile(), a = p.active, list = (p.switches || []).map(s => ({ ...s }));
    if (a && !list.some(s => s.t === a.since)) list.push({ ...a, t: a.since }); // switched on more than 30 days ago
    switches = list.sort((x, y) => y.t - x.t); profileAt = Date.now(); chart?.redraw();
  } catch { /* the strip stays as it was */ }
}
const switchAt = t => switches.find(s => s.duration > 0 && s.t <= t && s.t + s.duration * 60 > t) || switches.find(s => !(s.duration > 0) && s.t <= t);
const switchName = s => s.profile + (+(s.percentage ?? 100) !== 100 || s.timeshift ? ` ${s.percentage ?? 100}%` : "") + (s.timeshift ? ` ${s.timeshift > 0 ? "+" : "−"}${Math.abs(s.timeshift)} h` : "");
function paintProfile(u) {
  const { ctx, bbox: b } = u, r = dpr(), { min, max } = u.scales.x, end = Math.min(max, nowSec());
  const cuts = [min, ...switches.flatMap(s => s.duration > 0 ? [s.t, s.t + s.duration * 60] : [s.t]).filter(t => t > min && t < end).sort((x, y) => x - y), end], parts = [];
  for (let i = 0; i < cuts.length - 1; i++) {
    const s = switchAt(cuts[i]), last = parts[parts.length - 1]; if (!s || cuts[i + 1] <= cuts[i]) continue;
    if (last && last.to === cuts[i] && switchName(last.s) === switchName(s)) last.to = cuts[i + 1]; else parts.push({ s, from: cuts[i], to: cuts[i + 1] });
  }
  const top = b.top - (STRIP_TOP + 2) * r, h = 18 * r;
  ctx.save(); ctx.font = `600 ${12 * r}px ${FONT}`; ctx.textBaseline = "middle"; ctx.textAlign = "left";
  for (const { s, from, to } of parts) {
    const x0 = u.valToPos(from, "x", true), w = Math.max(r, u.valToPos(to, "x", true) - x0 - (to < end ? 2 * r : 0)), name = switchName(s), p = `${s.percentage ?? 100}%`;
    ctx.fillStyle = +(s.percentage ?? 100) !== 100 || s.timeshift ? C.grid : C.field;
    ctx.beginPath(); ctx.roundRect(x0, top, w, h, 4 * r); ctx.fill();
    const text = [name, p].find(t => ctx.measureText(t).width + 10 * r <= w);
    if (text) { ctx.fillStyle = C.fg; ctx.fillText(text, x0 + 6 * r, top + h / 2 + .5 * r) }
  }
  ctx.restore();
}
function paintExtremes(u) { // number on the highest and lowest reading in view
  const st = stats(shown.glucose); if (!st || panning) return;
  const { ctx, bbox: b } = u, r = dpr();
  ctx.save(); ctx.font = `650 ${14 * r}px ${FONT}`; ctx.textAlign = "center"; ctx.textBaseline = "alphabetic"; ctx.lineJoin = "round"; ctx.strokeStyle = C.bg;
  for (const p of [st.hi, st.lo]) {
    const x = u.valToPos(p[0], "x", true), y = u.valToPos(p[1], "y", true), text = gl(p[1]), half = ctx.measureText(text).width / 2;
    ctx.beginPath(); ctx.arc(x, y, 4.5 * r, 0, 7); ctx.fillStyle = C[level(p[1])]; ctx.fill(); ctx.lineWidth = 2 * r; ctx.stroke();
    const tx = Math.min(b.left + b.width - half - 3 * r, Math.max(b.left + half + 3 * r, x)), ty = y - 10 * r;
    ctx.lineWidth = 4 * r; ctx.strokeText(text, tx, ty); ctx.fillStyle = C.fg; ctx.fillText(text, tx, ty);
  }
  ctx.restore();
}
function winLabel() {
  if (live) {
    const ahead = curves().length ? aheadOf(hours * 3600) / 3600 : 0, past = hours - ahead;
    return `Last ${past % 24 && past > 48 ? `${Math.floor(past / 24)} days ${past % 24} hours` : past > 48 ? past / 24 + " days" : past + " hours"}` + (ahead ? ", and the forecast" : "");
  }
  const a = new Date(win.from * 1000), b = new Date(win.to * 1000), o = { weekday: "short", month: "short", day: "numeric" };
  if (+a === +midnight(a) && +b === +midnight(a, 1)) return dateText(a, { weekday: "long", month: "long", day: "numeric" });
  return `${dateText(a, o)}, ${clock(win.from)} to ${iso(a) === iso(b) ? "" : dateText(b, o) + ", "}${clock(win.to)}`;
}
function drawReadout(u) {
  const out = $("readout");
  if (failed) return out.replaceChildren(failed);
  // Nothing picked: the window, and the basal running now.
  if (!u || panning || !(u.cursor.left >= 0)) return out.replaceChildren(winLabel(), !shown.glucose.length ? el("span", {}, "No glucose readings") : "", status.basal ? el("span", {}, basalText(status.basal.rate, status.basal.temp)) : "");
  const t = u.posToVal(u.cursor.left, "x");
  if (t > nowSec()) { // over the forecast
    const vals = curves().map(c => [c, forecastAt(c, t)]).filter(p => p[1] != null);
    return out.replaceChildren(vals.length ? `Forecast ${clock(t)}` : "No forecast this far", ...vals.map(([c, v]) => el("span", {}, `${c.name} ${gl(v)} ${unitName()}`)));
  }
  const g = nearest(data.glucose, t, 480), reach = Math.max(300, (win.to - win.from) / u.over.clientWidth * 7);
  const parts = LANES.map(L => { const near = data[L.key].filter(p => Math.abs(p[0] - t) <= reach); return near.length ? `${L.name} ${L.fmt(sum(near))} ${L.unit}` + (near.length > 1 ? ` (${near.length})` : "") : null }).filter(Boolean);
  const seg = data.basal.find(s => s[0] <= t && t < s[1]);
  if (seg) parts.push(basalText(seg[2], seg[4])); // the basal at the picked time
  const when = g ? g[0] : t;
  out.replaceChildren(g ? `${gl(g[1])} ${unitName()}` : "No reading", el("span", {}, (hours > 24 ? dateText(new Date(when * 1000), { weekday: "short" }) + " " : "") + clock(when)), ...parts.map(p => el("span", {}, p)), switchAt(t) ? el("span", {}, switchName(switchAt(t))) : "");
}
function drawChart() {
  const box = $("chart"), width = box.clientWidth; if (!width) return;
  const small = width < 640, glH = small ? 235 : Math.min(400, Math.max(270, innerHeight * .4));
  if (picked != null && !(picked >= win.from && picked <= win.to)) picked = null; // out of view: no longer picked
  const at = chart && chart.cursor.left >= 0 ? chart.cursor.left : null, top = Math.max(260, ...shown.glucose.map(p => p[1] + 25), ...curves().flatMap(c => c.values.map(v => v + 25))), bottom = 40;
  chart?.destroy(); box.replaceChildren();
  const series = toSeries(data.glucose); if (!series[0].length) { series[0].push(win.from); series[1].push(null) }
  const u = chart = new uPlot({
    width, height: glH + STRIP + STRIP_TOP + 36, padding: [8 + STRIP_TOP, 14, 0, 0], legend: { show: false },
    cursor: { y: false, points: cursorDot, drag: { x: false, y: false, setScale: false } },
    scales: { x: { time: false, range: () => [win.from, win.to] }, y: { range: () => [bottom - (top - bottom) * STRIP / glH, top] } },
    axes: axes(top, true), series: [{}, { stroke: rangeStroke, width: 2.5, points: { show: false } }],
    hooks: { drawClear: [paintFuture, paintBand], drawAxes: [paintExcursions, paintTreatments], draw: [paintForecast, paintProfile, paintExtremes], setCursor: [drawReadout],
      // The marker is placed once the chart is ready: uPlot draws its first frame a
      // moment after it is made, and until then it cannot turn a time into a position.
      ready: [u => { if (picked != null) setX(u, u.valToPos(picked, "x")); else if (at != null) setX(u, at); else drawReadout(u) }] },
  }, series, box);
  arrowKeys(box, u); dragToPan(box, u);
  // The mouse leaving the chart hides the cursor (uPlot); show the picked time again.
  u.over.addEventListener("mouseleave", () => { if (picked != null) setX(u, u.valToPos(picked, "x")) });
}
function dragToPan(box, u) {
  let down = null;
  u.over.addEventListener("pointerdown", e => { if (e.button) return; down = { x: e.clientX, from: win.from } });
  u.over.addEventListener("pointermove", e => {
    if (!down) return;
    const dx = e.clientX - down.x, w = win.to - win.from;
    if (!panning && Math.abs(dx) < 8) return;
    if (!panning) { panning = true; box.classList.add("panning"); try { u.over.setPointerCapture(e.pointerId) } catch {} hideX(u) }
    const from = Math.min(rightEnd(w) - w, down.from - dx / u.over.clientWidth * w);
    win = { from, to: from + w }; live = atLive(w); // dragged past the live position into the forecast: no longer following now
    u.setScale("x", { min: win.from, max: win.to }); drawReadout(u);
  });
  const end = e => {
    if (!down) return;
    const was = panning; down = null; panning = false; box.classList.remove("panning");
    if (was) return loadChart();
    if (e.type !== "pointerup") return;
    // A tap or a click picks the time under it (a mouse cursor is already there).
    if (e.pointerType !== "mouse") setX(u, e.clientX - u.over.getBoundingClientRect().left);
    if (u.cursor.left >= 0) picked = u.posToVal(u.cursor.left, "x");
  };
  u.over.addEventListener("pointerup", end); u.over.addEventListener("pointercancel", end);
}
async function loadChart() {
  const mine = ++ticket, w = live ? hours * 3600 : win.to - win.from;
  if (live) { const e = liveEnd(w); win = { from: e - w, to: e } }
  try { // one window extra on each side, so a drag has something to show
    const d = await loadRange(win.from - w, Math.min(nowSec() + 60, win.to + w));
    if (mine !== ticket || panning) return;
    data = d; failed = "";
  } catch (e) { if (mine !== ticket || panning) return; data = NONE; failed = `Could not load. ${e.message}.` } // never leave other hours under this label
  drawWindow();
}
function drawWindow() {
  shown = within(data, win.from, win.to);
  const st = stats(shown.glucose);
  press("hours", live || win.to - win.from === hours * 3600 ? hours : "");
  $("toNow").disabled = live; $("next").disabled = win.to >= rightEnd(win.to - win.from) - 60;
  $("winTitle").textContent = winLabel();
  $("winFigs").replaceChildren(
    fig("In range", st ? pct(st.share.target) : "–"), fig("Average", st ? gl(st.mean) : "–", unitName()), fig("Variation", st ? pct(st.cv) : "–", "CV"),
    fig("Carbs", r0(sum(shown.carbs)), "g", null, "carbs"), fig("Bolus", u1(sum(shown.bolus)), "U", null, "bolus"), fig("SMB", u1(sum(shown.smb)), "U", null, "smb"), fig("Basal", u1(basalUnits(shown.basal)), "U", null, "basal"));
  tirBar($("winTir"), st);
  $("chart").setAttribute("aria-label", `${winLabel()}. ` + (st ? `Glucose from ${gl(st.lo[1])} to ${gl(st.hi[1])} ${unitName()}. Use the arrow keys to read values.` : "No glucose readings."));
  drawChart(); if ($("log").open) drawLog();
}
function drawLog() {
  const rows = LANES.flatMap(L => shown[L.key].map(p => [p[0], L, p[1]])).sort((a, b) => b[0] - a[0]).slice(0, 300), long = win.to - win.from > 86400;
  $("logRows").replaceChildren(...rows.map(([t, L, v]) => { const g = nearest(shown.glucose, t, 480), c = s => el("td", { className: "num" }, s);
    return el("tr", {}, el("td", {}, (long ? dateText(new Date(t * 1000), { weekday: "short" }) + " " : "") + clock(t)), c(g ? gl(g[1]) : "–"), ...LANES.map(l => c(l === L ? `${L.fmt(v)} ${L.unit}` : ""))) }));
}
const showDate = d => { win = { from: sec(d), to: sec(midnight(d, 1)) }; live = false; hours = 24; loadChart() };
const goNow = () => { live = true; loadChart() };
const shift = dir => {
  const w = win.to - win.from, from0 = win.from + dir * w;
  if (dir > 0 && win.to < liveEnd(w) - 60 && from0 + w >= liveEnd(w)) return goNow(); // from the past, stop at now first
  const from = Math.min(from0, rightEnd(w) - w);
  win = { from, to: from + w }; live = atLive(w); if (live) return goNow();
  loadChart();
};

/* ---------- days ---------- */
let daysShown = 12, daysEnd = null, minis = [], days; // daysEnd: the last day shown; null for today
const splitDays = (d, first, n) => Array.from({ length: n }, (_, i) => { const date = midnight(first, i); return { date, from: sec(date), to: sec(midnight(date, 1)), ...within(d, sec(date), sec(midnight(date, 1))) } });
async function showDays() {
  const last = daysEnd || midnight(), mine = ++ticket, first = midnight(last, 1 - daysShown);
  $("daysToday").disabled = !daysEnd;
  try { const d = await loadRange(sec(first), sec(midnight(last, 1))); if (mine !== ticket) return; days = splitDays(d, first, daysShown).reverse() }
  catch (e) { if (mine !== ticket) return; days = null; $("dayGrid").replaceChildren(el("p", { className: "note" }, `The days could not be loaded. ${e.message}. Reload to try again.`)); return }
  drawDays();
}
function drawDays() {
  if (!days) return;
  minis.forEach(u => u.destroy()); minis = [];
  const top = Math.max(300, ...days.map(d => d.glucose.reduce((m, p) => Math.max(m, p[1]), 0) + 10));
  const slots = days.map(d => { const st = stats(d.glucose), plot = el("div"); return [d, plot, el("a", { className: "day", href: "#" + iso(d.date) },
    el("header", {}, el("b", {}, dateText(d.date, { weekday: "short", month: "short", day: "numeric" })), el("strong", {}, st ? pct(st.share.target) : "–")),
    plot, el("p", { className: "sub" }, (st ? `Average ${gl(st.mean)}, ` : "") + `${r0(sum(d.carbs))} g carbs, ${u1(sum(d.bolus))} U bolus, ${u1(sum(d.smb))} U SMB, ${u1(basalUnits(d.basal))} U basal`))] });
  $("dayGrid").replaceChildren(...slots.map(s => s[2]));
  for (const [d, plot] of slots) { const s = toSeries(d.glucose); if (!s[0].length) { s[0].push(d.from); s[1].push(null) } minis.push(new uPlot({
    width: plot.clientWidth, height: 116, padding: [4, 0, 4, 0], legend: { show: false }, cursor: { show: false },
    scales: { x: { time: false, range: () => [d.from, d.to] }, y: { range: [40, top] } }, axes: [{ show: false }, { show: false }],
    series: [{}, { stroke: rangeStroke, width: 2, points: { show: false } }], hooks: { drawClear: [paintBand], drawAxes: [paintExcursions] },
  }, s, plot)) }
}

/* ---------- date chooser ----------
   A month calendar under a button. Days with nothing stored (GET /days) are gray
   but can be chosen, to see a gap; days before the first stored day and days to
   come are faded and can't. Arrow keys move, Enter chooses, Esc closes. */
let dataDays = null, firstDay = null, cal; // dataDays: a Set of "YYYY-MM-DD"; null when unknown (then every past day can be chosen)
async function openCal(anchor, current, pick) {
  if (cal && !cal.box.hidden) { const again = cal.anchor === anchor; closeCal(); if (again) return }
  try { dataDays = new Set((await API.days()).days); firstDay = [...dataDays][0] } catch { dataDays = firstDay = null } // fresh each time: a day may have started
  if (!cal) {
    const nav = (label, dir) => el("button", { type: "button", className: "btn", "aria-label": label, onclick: () => turnMonth(dir) }, $(dir < 0 ? "prev" : "next").firstElementChild.cloneNode(true));
    cal = { prev: nav("Previous month", -1), next: nav("Next month", 1), title: el("b", { "aria-live": "polite" }), grid: el("div", { className: "calgrid", role: "group" }), note: el("p", { className: "note" }) };
    cal.box = el("div", { className: "cal", role: "dialog", "aria-label": "Choose a date", hidden: true },
      el("div", { className: "calhead" }, cal.prev, cal.title, cal.next),
      el("div", { className: "calgrid calwk", "aria-hidden": "true" }, ...Array.from({ length: 7 }, (_, i) => el("span", {}, dateText(new Date(2023, 0, 1 + i), { weekday: "narrow" })))), // 1 January 2023 was a Sunday
      cal.grid, cal.note);
    cal.box.addEventListener("keydown", calKey);
    document.body.append(cal.box);
  }
  const today = midnight();
  Object.assign(cal, { anchor, pick, focus: current && current <= today ? midnight(current) : today });
  cal.month = new Date(cal.focus.getFullYear(), cal.focus.getMonth(), 1);
  cal.note.textContent = dataDays ? "Gray days have nothing stored." : "Which days have data could not be loaded.";
  cal.box.hidden = false; anchor.setAttribute("aria-expanded", "true");
  drawCal(); placeCal(); focusDay();
}
const stateOf = d => dayState(d, dataDays, earliest(), midnight());
const monthOf = d => new Date(d.getFullYear(), d.getMonth(), 1);
const earliest = () => firstDay ? new Date(+firstDay.slice(0, 4), firstDay.slice(5, 7) - 1, +firstDay.slice(8)) : null;
function drawCal() {
  const { month, focus } = cal, first = earliest(), sameDay = (a, b) => a && b && iso(a) === iso(b);
  cal.title.textContent = dateText(month, { month: "long", year: "numeric" });
  cal.prev.disabled = !!first && month <= monthOf(first);
  cal.next.disabled = month >= monthOf(midnight());
  cal.grid.replaceChildren(...monthGrid(month.getFullYear(), month.getMonth(), stateOf).flat().map(c => !c ? el("span") : el("button", {
    type: "button", tabIndex: sameDay(c.date, focus) ? 0 : -1, className: (c.state === "empty" ? "empty " : "") + (sameDay(c.date, midnight()) ? "today" : ""),
    "aria-disabled": String(c.state === "off"),
    "aria-label": dateText(c.date, { weekday: "long", month: "long", day: "numeric" }) + { data: "", empty: ", nothing stored", off: ", not available" }[c.state],
    onclick: () => { if (c.state !== "off") { const pick = cal.pick; closeCal(); pick(c.date) } },
  }, String(c.date.getDate()))));
}
const focusDay = () => cal.grid.querySelector("[tabindex='0']")?.focus();
function turnMonth(dir) {
  const m = new Date(cal.month.getFullYear(), cal.month.getMonth() + dir, 1), last = new Date(m.getFullYear(), m.getMonth() + 1, 0);
  cal.month = m; cal.focus = new Date(m.getFullYear(), m.getMonth(), Math.min(cal.focus.getDate(), last.getDate()));
  if (cal.focus > midnight()) cal.focus = midnight();
  drawCal();
  if ((dir < 0 ? cal.prev : cal.next).disabled) focusDay(); // the arrow just pressed is off now: keep the focus in the calendar
}
function calKey(e) {
  if (e.key === "Escape") { e.preventDefault(); closeCal(true); return }
  const step = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7 }[e.key];
  if (!step || !cal.grid.contains(e.target)) return;
  e.preventDefault();
  let d = midnight(cal.focus, step); const first = earliest();
  if (d > midnight()) d = midnight(); if (first && d < first) d = first;
  cal.focus = d; cal.month = monthOf(d); drawCal(); focusDay();
}
function placeCal() { // under the button, inside the window; above it when there is no room below
  const r = cal.anchor.getBoundingClientRect(), w = Math.min(320, innerWidth - 32);
  cal.box.style.width = w + "px"; // first, so the height below is the one at this width
  const h = cal.box.offsetHeight, top = r.bottom + 8 + h > innerHeight && r.top - 8 - h > 0 ? r.top - 8 - h : r.bottom + 8;
  Object.assign(cal.box.style, { left: scrollX + Math.max(16, Math.min(r.right - w, innerWidth - w - 16)) + "px", top: scrollY + top + "px" });
}
function closeCal(refocus) {
  if (!cal || cal.box.hidden) return;
  cal.box.hidden = true; cal.anchor.setAttribute("aria-expanded", "false");
  if (refocus) cal.anchor.focus();
}
document.addEventListener("pointerdown", e => { if (cal && !cal.box.hidden && !cal.box.contains(e.target) && !cal.anchor.contains(e.target)) closeCal() });

/* ---------- statistics (computed by the server: GET /stats) ---------- */
// The Statistics view shows the server's report; only "All days" draws the raw
// readings, fetched when that mode is chosen. The Now and Days views keep their
// small figures in the browser (stats() above).
let period = oneOf([7, 14, 30, 90], +store.get("period"), 14), mode = "bands", stat, agp;
const zone = () => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC" } catch { return "UTC" } };
const ymd = s => { const [y, m, d] = s.split("-"); return new Date(+y, m - 1, +d) };
async function showStats() {
  const mine = ++ticket;
  $("statTitle").textContent = `Last ${period} days`; press("period", period);
  try { // whole days only, so today's unfinished numbers don't skew the averages
    const r = await getJSON(`/stats?days=${period}&tz=${encodeURIComponent(zone())}`); if (mine !== ticket) return;
    stat = { r, first: ymd(r.first), last: ymd(r.last), ok: r.ok, raw: null };
  } catch (e) { if (mine !== ticket) return; stat = null; $("statBody").hidden = true; $("statNote").textContent = `The statistics could not be loaded. ${e.message}. Reload to try again.`; return }
  drawStats();
}
function drawStats() {
  if (!stat) return;
  const { r, first, last, ok } = stat, st = r.now, old = r.was, short = { month: "short", day: "numeric" };
  $("statBody").hidden = !st;
  if (!st) { $("statNote").textContent = "No glucose readings in this period."; return }
  const vs = (a, b, f, unit = "") => { if (!ok) return null; const t = f(Math.abs(a - b)); return +t === 0 ? "no change" : `${a > b ? "up" : "down"} ${t}${+t === 1 ? unit.replace("points", "point") : unit}` };
  const s = st.share;
  $("statNote").textContent = `${dateText(first, short)} to ${dateText(last, short)}.` + (ok ? ` Changes compare with the ${period} days before.` : "");
  const gmi = fig("GMI", st.gmi.toFixed(1) + "%", "", r.gmiOk ? vs(st.gmi, old?.gmi, v => v.toFixed(1)) || "estimate of A1c" : "needs 14 days and 70% sensor wear");
  if (!r.gmiOk) gmi.classList.add("weak"); // the consensus asks for 14 days with 70% wear
  $("statFigs").replaceChildren(
    fig("In range", pct(s.target), "", ok && vs(s.target, old.share.target, r0, " points")),
    fig("Average", gl(st.mean), unitName(), vs(st.mean, old?.mean, gl)),
    gmi,
    fig("Sensor active", pct(st.sensor), "", st.sensor < 70 ? "under 70%, read with care" : vs(st.sensor, old?.sensor, r0, " points")),
    fig("Variation", pct(st.cv), "CV", Math.round(st.cv) <= 36 ? "steady, 36% or less" : "goal is 36% or less"),
    fig("Std. deviation", gl(st.sd), unitName(), vs(st.sd, old?.sd, gl)),
    // TDD: bolus, SMB and basal, with the basal's share (Nightscout's insulin distribution).
    fig("Insulin per day", u1(tdd(st)), "U", `${u1(st.bolusPerDay)} bolus, ${u1(st.smbPerDay)} SMB, ${u1(st.basalPerDay)} basal` + (tdd(st) > 0 ? ` (${pct(st.basalPerDay / tdd(st) * 100)})` : "")),
    fig("Carbs per day", r0(st.carbsPerDay), "g", vs(st.carbsPerDay, old?.carbsPerDay, r0, " g")));

  tirBar($("statTir"), st);
  const one = units === "mmol" ? 1.8018 : 1, rows = [
    ["very-high", `above ${gl(LIM.vhigh)}`, s["very-high"] < 5, "under 5%"], ["high", `${gl(LIM.high + one)}–${gl(LIM.vhigh)}`, s.high + s["very-high"] < 25, "under 25%, all highs"],
    ["target", `${gl(LIM.low)}–${gl(LIM.high)}`, s.target > 70, "over 70%"],
    ["low", `${gl(LIM.vlow)}–${gl(LIM.low - one)}`, s.low + s["very-low"] < 4, "under 4%, all lows"], ["very-low", `below ${gl(LIM.vlow)}`, s["very-low"] < 1, "under 1%"]];
  // The goals belong to the consensus ranges, so they say nothing about ranges you changed.
  const own = [LIM.vlow, LIM.low, LIM.high, LIM.vhigh].some((v, i) => Math.abs(v - CONSENSUS[i]) > .6);
  $("goalNote").textContent = own ? "Your ranges differ from the consensus ones, so the consensus goals are left out." : "Goals are the international consensus targets for most adults with type 1 or type 2 diabetes. Yours may differ.";
  const num = (...k) => el("td", { className: "num" }, ...k), sub = t => el("div", { className: "sub" }, t);
  $("rangeRows").replaceChildren(...rows.map(([k, span, met, goal]) => el("tr", { className: k === "target" ? "main" : "" }, el("td", {}, el("i", { className: "key " + k }), NAMES[k], sub(span)),
    num(s[k] > 0 && s[k] < 10 ? s[k].toFixed(1) + "%" : pct(s[k])), num(dur(s[k] * 14.4)), own ? num("–") : num(met ? "Met" : "Not met", sub(goal)))));

  const ap = h => h % 24 < 12 ? "am" : "pm", span = (a, b) => h12 ? `${a % 12 || 12}${ap(a) === ap(b) ? "" : ap(a)}–${b % 12 || 12}${ap(b)}` : `${a}–${b}`;
  // Events: at least 15 minutes beyond a limit (international consensus).
  const ev = r.events, eventRows = [["very-low", `below ${gl(LIM.vlow)}`], ["low", `below ${gl(LIM.low)}, very lows included`], ["high", `above ${gl(LIM.high)}, very highs included`], ["very-high", `above ${gl(LIM.vhigh)}`]];
  $("eventRows").replaceChildren(...eventRows.map(([k, limit]) => { const e = ev[k]; return el("tr", {}, el("td", {}, el("i", { className: "key " + k }), NAMES[k], sub(limit)),
    num(String(e.count)), num(e.count ? (e.count / period * 7).toFixed(1) : "0"), num(e.count ? dur(e.avgMinutes) : "–"), num(e.block >= 0 ? span(e.block * 4, e.block * 4 + 4) : "–")) }));

  const groupRows = (list, nameOf) => list.map(gr => { const g = gr.summary, bar = el("div", { className: "tir", role: "img" }); tirBar(bar, g);
    return el("div", { className: "r" }, el("span", {}, nameOf(gr.key), el("span", { className: "sub" }, g ? `avg ${gl(g.mean)}` : "no data")), bar, el("span", {}, g ? pct(g.share.target) : "–")) });
  $("byHour").replaceChildren(...groupRows(r.byHour, h => span(h, h + 4)));
  $("byWeekday").replaceChildren(...groupRows(r.byWeekday, w => dateText(new Date(2024, 0, 7 + w), { weekday: "long" })));

  const all = r.daily.map(d => ({ ...d, date: ymd(d.date) }));
  const maxI = Math.max(1, ...all.map(d => d.bolus + d.smb + d.basal)), maxC = Math.max(1, ...all.map(d => d.carbs));
  const tell = d => { const g = d.summary; return `${dateText(d.date, { weekday: "short", ...short })}: ${g ? pct(g.share.target) + " in range, average " + gl(g.mean) : "no readings"}, ${u1(d.bolus)} U bolus, ${u1(d.smb)} U SMB, ${u1(d.basal)} U basal, ${r0(d.carbs)} g carbs` };
  const columns = (id, parts) => $(id).replaceChildren(...all.map(d => { const say = () => $("colPick").textContent = tell(d);
    return el("button", { onclick: () => location.hash = iso(d.date), onpointerenter: say, onfocus: say, "aria-label": tell(d) }, ...parts(d).filter(p => p[1] > 0).map(([k, v]) => el("i", { className: k, css: { height: v + "%" } }))) }));
  columns("cTir", d => d.summary ? [...LEVELS].reverse().map(k => [k, d.summary.share[k]]) : []);
  columns("cIns", d => [["smb", d.smb / maxI * 100], ["bolus", d.bolus / maxI * 100], ["basal", d.basal / maxI * 100]]);
  columns("cCarb", d => [["carbs", d.carbs / maxC * 100]]);
  $("insKey").replaceChildren(el("i", { className: "key bolus" }), "bolus", el("i", { className: "key smb" }), "SMB", el("i", { className: "key basal" }), `basal, most ${u1(maxI)} U`);
  $("carbKey").textContent = `most ${r0(maxC)} g`; $("colPick").textContent = "";
  $("colDates").replaceChildren(el("span", {}, dateText(first, short)), el("span", {}, dateText(last, short)));
  drawAgp();
}

const AGP_NOTE = {
  bands: () => "Half of all readings fall in the inner band, nine in ten in the outer one. The line is the median.",
  overlay: () => "Every day as its own line, with the median on top.",
  compare: () => stat.ok ? `The median now, with the ${period} days before as a dashed line.` : "There are not enough earlier readings to compare with.",
};
// loadRaw fetches the period's readings for "All days", once per report.
async function loadRaw() {
  const mine = stat, today = midnight(stat.last, 1);
  try { const d = await loadRange(sec(stat.first), sec(today)); if (stat !== mine) return; stat.raw = splitDays(d, stat.first, period) }
  catch { if (stat === mine) stat.raw = [] }
  drawAgp();
}
function drawAgp() {
  const box = $("agp"), width = box.clientWidth; if (!width || !stat?.r.now) return;
  if (mode === "overlay" && !stat.raw) { loadRaw(); return }
  press("agpMode", mode); $("agpNote").textContent = AGP_NOTE[mode]();
  const Q = stat.r.profile, before = mode === "compare" && stat.ok ? stat.r.profileWas : null;
  const base = sec(new Date(2024, 0, 10)), X = Array.from({ length: 97 }, (_, i) => base + i * 900), nums = a => a.filter(v => v != null);
  const top = Math.max(260, ...nums(Q[4]).map(v => v + 15), mode === "overlay" ? stat.r.now.hi[1] + 10 : 0), names = ["5%", "25%", "50%", "75%", "95%"], small = width < 640;
  agp?.destroy(); box.replaceChildren();
  const median = { stroke: rangeStroke, width: 3.5, points: { show: false } };
  const u = agp = new uPlot({
    width, height: small ? 270 : 360, padding: [8, mode === "bands" ? 38 : 26, 0, 0], legend: { show: false },
    cursor: { y: false, drag: { x: false, y: false, setScale: false }, points: { show: false } },
    scales: { x: { time: false, range: () => [base, base + 86400] }, y: { range: [40, top] } }, axes: axes(top, false),
    bands: mode === "bands" ? [{ series: [5, 1], fill: () => C.fg + "1a" }, { series: [4, 2], fill: () => C.fg + "2b" }] : [],
    series: mode === "bands" ? [{}, quiet, { ...quiet }, median, { ...quiet }, { ...quiet }] : [{}, before ? { stroke: () => C.fg, width: 2, dash: [6, 5], points: { show: false } } : quiet, median],
    hooks: {
      drawClear: [paintBand],
      drawAxes: [u => { // all days
        if (mode !== "overlay") return;
        const { ctx, bbox: b } = u; ctx.save(); ctx.beginPath(); ctx.rect(b.left, b.top, b.width, b.height); ctx.clip();
        ctx.strokeStyle = C.fg; ctx.globalAlpha = period > 30 ? .1 : period > 14 ? .18 : .3; ctx.lineWidth = 1.2 * dpr();
        for (const d of stat.raw) { ctx.beginPath(); let prev = 0; for (const [t, v] of d.glucose) { const c = new Date(t * 1000), x = u.valToPos(base + c.getHours() * 3600 + c.getMinutes() * 60, "x", true), y = u.valToPos(v, "y", true); t - prev > 960 ? ctx.moveTo(x, y) : ctx.lineTo(x, y); prev = t } ctx.stroke() }
        ctx.restore();
      }],
      draw: [u => { // name each percentile at the right edge, nudged apart where they crowd
        if (mode !== "bands" || Q.some(q => q[96] == null)) return;
        const r = dpr(), { ctx, bbox: b } = u, ys = Q.map(q => u.valToPos(q[96], "y", true)), gap = 14 * r;
        for (const i of [1, 0]) ys[i] = Math.max(ys[i], ys[i + 1] + gap); for (const i of [3, 4]) ys[i] = Math.min(ys[i], ys[i - 1] - gap);
        const over = Math.max(0, ys[0] - (b.top + b.height - 6 * r));
        ctx.save(); ctx.font = `${12.5 * r}px ${FONT}`; ctx.fillStyle = C.mute; ctx.textBaseline = "middle"; ctx.textAlign = "left";
        ys.forEach((y, i) => ctx.fillText(names[i], b.left + b.width + 6 * r, y - over)); ctx.restore();
      }],
      setCursor: [u => { const i = u.cursor.idx, on = u.cursor.left >= 0 && i != null && Q[2][i] != null, s = t => el("span", {}, t);
        $("agpReadout").replaceChildren(...(on ? [`${gl(Q[2][i])} ${unitName()}`, s(`median at ${clock(X[i])}`), before && before[i] != null ? s(`${gl(before[i])} before`) : s(`half between ${gl(Q[1][i])} and ${gl(Q[3][i])}`)] : [""])) }],
    },
  }, mode === "bands" ? [X, ...Q] : [X, before || X.map(() => null), Q[2]], box);
  arrowKeys(box, u);
  const touch = e => { if (e.pointerType !== "mouse") setX(u, e.clientX - u.over.getBoundingClientRect().left) };
  u.over.addEventListener("pointerdown", touch); u.over.addEventListener("pointermove", touch);
}

/* ---------- views: #timeline (the "now" view; also #now), #2026-12-27, #days, #days/2026-12-27, #stats ---------- */
let view;
const dayOf = m => m && new Date(+m[1], m[2] - 1, +m[3]);
function route() {
  closeCal();
  const h = location.hash.slice(1), m = /^(\d{4})-(\d\d)-(\d\d)$/.exec(h), dm = /^days\/(\d{4})-(\d\d)-(\d\d)$/.exec(h);
  view = h === "days" || dm ? "days" : h === "stats" ? h : "now";
  for (const v of ["now", "days", "stats"]) $("view-" + v).hidden = v !== view;
  for (const a of document.querySelectorAll("[data-nav]")) a.dataset.nav === view ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current");
  if (view === "days") {
    const end = dayOf(dm), last = end && end < midnight() ? end : null;
    if (String(last) !== String(daysEnd)) daysShown = 12; // another day chosen: start again with 12
    daysEnd = last; return showDays();
  }
  if (view === "stats") return showStats();
  const ready = loadNow(); loadProfile();
  const d = dayOf(m);
  if (d && d < midnight()) showDate(d); else { hours = oneOf([3, 6, 12, 24, 48, 168], +store.get("hours"), 12); ready.then(goNow) } // the status first: it holds the forecast
}
const redraw = () => { if (view === "now") { drawNow(); drawWindow() } else if (view === "days") drawDays(); else drawStats() };
const choose = (id, fn) => $(id).addEventListener("click", e => { const v = e.target.dataset.v; if (v) fn(v) });
// The unit and ranges are chosen on the Admin page. Coming back to this page (the
// back button restores it as it was): ask the server again.
addEventListener("pageshow", e => { if (e.persisted) loadRanges().then(redraw) });
// A range change keeps the picked time at its place on the chart; without one, a
// live view stays live and any other keeps its middle in the middle.
choose("hours", v => {
  const w0 = win.to - win.from, w = +v * 3600;
  hours = +v; store.set("hours", v);
  if (picked != null || !live) {
    const t = picked != null ? picked : (win.from + win.to) / 2;
    win = keepAt(t, (t - win.from) / w0, w, rightEnd(w)); live = atLive(w);
  }
  loadChart();
});
choose("period", v => { period = +v; store.set("period", v); showStats() });
choose("agpMode", v => { mode = v; drawAgp() });
$("prev").addEventListener("click", () => shift(-1));
$("next").addEventListener("click", () => shift(1));
$("toNow").addEventListener("click", goNow);
$("date").addEventListener("click", () => openCal($("date"), live ? midnight() : new Date(win.to * 1000 - 1000), d => d < midnight() ? showDate(d) : goNow()));
$("daysDate").addEventListener("click", () => openCal($("daysDate"), daysEnd || midnight(), d => { location.hash = d < midnight() ? "#days/" + iso(d) : "#days" }));
$("daysToday").addEventListener("click", () => { location.hash = "#days" });
addEventListener("resize", () => { if (cal && !cal.box.hidden) placeCal() });
$("log").addEventListener("toggle", () => { if ($("log").open) drawLog() });
$("more").addEventListener("click", () => { daysShown += 12; showDays() });
matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => { readColors(); redraw() });
let lastW = innerWidth, timer;
addEventListener("resize", () => { if (innerWidth === lastW) return; lastW = innerWidth; clearTimeout(timer); timer = setTimeout(redraw, 80) });
addEventListener("hashchange", () => { scrollTo(0, 0); loadRanges().then(route) });
const tick = () => { if (view !== "now" || document.hidden) return; loadProfile(); loadNow().then(() => { if ((live || win.to > nowSec()) && !panning) loadChart() }) }; // the status first: it holds the forecast; a view into the forecast is redrawn too
setInterval(tick, 30000); document.addEventListener("visibilitychange", tick); // fresh as soon as the phone is unlocked

$("sampleNote").hidden = !window.SAMPLE;
readColors(); loadRanges().then(route);
})();
