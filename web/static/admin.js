"use strict";
(() => {
/* ---------- server ---------- */
const getJSON = async url => { const r = await fetch(url); if (!r.ok) throw new Error(`The server answered ${r.status}`); return r.json() };
const API = window.SAMPLE || {
  ranges: () => getJSON("/ranges"),   // { veryLow, low, target, high, veryHigh } in mg/dL
  profile: () => getJSON("/profile"),
  log: (before, kind) => getJSON(`/log?limit=50${before ? `&before=${encodeURIComponent(before)}` : ""}${kind ? `&kind=${kind}` : ""}`),
};

/* ---------- helpers (the same few as in sucrose.js) ---------- */
const $ = id => document.getElementById(id);
// The glucose unit: a server setting for every browser (it also writes the alarm
// texts), sent with /ranges.
const MMOL = 18.0182;
let mmol, unitName;
const setUnit = v => { mmol = v === "mmol"; unitName = mmol ? "mmol/L" : "mg/dL" };
setUnit("mgdl");
const gl = v => mmol ? (v / MMOL).toFixed(1) : String(Math.round(v));
const trim = (v, n = 2) => String(+(+v).toFixed(n));
const h12 = new Intl.DateTimeFormat([], { hour: "numeric" }).resolvedOptions().hour12;
const clock = d => d.toLocaleTimeString([], { hour: h12 ? "numeric" : "2-digit", minute: "2-digit" });
const dayText = d => d.toLocaleDateString([], { weekday: "short", month: "short", day: "numeric" });
const dur = min => { min = Math.round(min); const d = Math.floor(min / 1440), h = Math.floor(min % 1440 / 60), m = min % 60; return [d && `${d}d`, h && `${h}h`, m && `${m}m`].filter(Boolean).join(" ") || "0m" };
// Text only, so nothing from the server is ever read as HTML.
const el = (tag, props = {}, ...kids) => {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) k === "css" ? Object.assign(e.style, v) : k.startsWith("aria-") || k === "role" ? e.setAttribute(k, v) : e[k] = v;
  e.append(...kids.filter(k => k != null && k !== false && k !== ""));
  return e;
};
const press = (id, v) => { for (const b of $(id).children) b.setAttribute("aria-pressed", b.dataset.v === String(v)) };
const choose = (id, fn) => $(id).addEventListener("click", e => { const v = e.target.dataset.v; if (v != null) fn(v) });
const num = (...k) => el("td", { className: "num" }, ...k);

/* ---------- ranges ---------- */
const DEFAULTS = { veryLow: 54, low: 70, target: 100, high: 180, veryHigh: 250 }, ORDER = Object.keys(DEFAULTS);
const LABEL = { veryLow: "very low", low: "low", target: "the target level", high: "high", veryHigh: "very high" };
const form = $("rangeForm"), field = k => form.elements[k];
function fill(v) { for (const k of ORDER) field(k).value = gl(v[k]); check() }
function check() { // each limit must be above the one before; also redraws the little scale
  let last = null;
  for (const k of ORDER) {
    const f = field(k), v = f.valueAsNumber;
    f.setCustomValidity(last && v <= last.v ? `This must be higher than ${LABEL[last.k]} (${last.v}).` : "");
    if (Number.isFinite(v)) last = { k, v };
  }
  const f = mmol ? MMOL : 1, v = ORDER.map(k => field(k).valueAsNumber * f), ok = v.every((x, i) => Number.isFinite(x) && (!i || x > v[i - 1])), a = 40, b = Math.max(320, v[4] + 40);
  $("scale").hidden = !ok || v[0] <= a; if ($("scale").hidden) return;
  const edges = [a, v[0], v[1], v[3], v[4], b];
  $("scale").replaceChildren(...["very-low", "low", "target", "high", "very-high"].map((c, i) => el("i", { className: c, css: { flex: edges[i + 1] - edges[i] } })), el("b", { css: { left: (v[2] - a) / (b - a) * 100 + "%" } }));
}
function labelRanges() { // the form in the chosen unit
  field("unit").value = mmol ? "mmol" : "mgdl";
  for (const l of form.querySelectorAll("label")) {
    const f = l.querySelector("input"); f.step = mmol ? .1 : 1; f.min = gl(20); f.max = gl(500);
    l.querySelector(".unit").textContent = unitName; l.querySelector("small").textContent = `default ${gl(DEFAULTS[f.name])}`;
  }
}
async function showRanges() {
  labelRanges();
  let r;
  try { r = await API.ranges() }
  catch (e) { $("message").textContent = `Your saved ranges could not be loaded. ${e.message}. Reload before you change anything.`; return check() }
  setUnit(r.units); press("units", mmol ? "mmol" : "mgdl"); labelRanges();
  // Fields the server already filled in (after an error, say) are kept.
  if (ORDER.some(k => field(k).value)) return check();
  fill({ ...DEFAULTS, ...r });
}
form.addEventListener("input", check);
// The ranges also set the alarms the phones get, so saving asks first.
form.addEventListener("submit", e => { if (!confirm("These limits also set the alarms on the follower phones. Save?")) e.preventDefault() });
$("defaults").addEventListener("click", () => fill(DEFAULTS));
// The forecast curves: "Use default colors" fills them in; Save sends them.
$("curveDefaults").addEventListener("click", () => { for (const c of $("curveForm").querySelectorAll("input[type=color]")) c.value = c.dataset.default });

/* ---------- profile ---------- */
let P, which = "", plots = [];
const DAY = 1440;
// AAPS reads timeAsSeconds first and "time" only when that is missing or zero.
const startOf = e => { if (+e.timeAsSeconds) return e.timeAsSeconds / 60; const m = /(\d+):(\d+)/.exec(e.time || ""); return m ? m[1] * 60 + +m[2] : 0 };
/* One schedule as [[minute, value], ...] from 00:00, after percentage and timeshift.
   A timeshift of +2 runs everything two hours later: at 08:00 AAPS uses the value written for 06:00. */
function schedule(list, factor = 1, shift = 0) {
  const a = (list || []).map(e => [startOf(e), +e.value * factor]).filter(p => Number.isFinite(p[1])).sort((x, y) => x[0] - y[0]);
  if (!a.length) return [];
  const at = m => { m = ((m - shift * 60) % DAY + DAY) % DAY; let v = a[a.length - 1][1]; for (const p of a) if (p[0] <= m) v = p[1]; return v };
  const out = [];
  for (const t of [...new Set([0, ...a.map(p => ((p[0] + shift * 60) % DAY + DAY) % DAY)])].sort((x, y) => x - y)) { const v = at(t); if (!out.length || Math.abs(out[out.length - 1][1] - v) > 1e-9) out.push([t, v]) }
  return out;
}
const valueAt = (s, m) => { let v = s[0]?.[1]; for (const p of s) if (p[0] <= m) v = p[1]; return v };
const minuteText = m => { const h = Math.floor(m / 60), mm = String(m % 60).padStart(2, "0"); return h12 ? `${h % 12 || 12}:${mm} ${h < 12 ? "AM" : "PM"}` : `${String(h).padStart(2, "0")}:${mm}` };
function minuteNow(tz) { // the schedules follow the profile's own time zone
  try { const p = new Intl.DateTimeFormat("en-GB", { timeZone: tz, hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).formatToParts(new Date()), g = t => +p.find(x => x.type === t).value; return g("hour") * 60 + g("minute") }
  catch { const d = new Date(); return d.getHours() * 60 + d.getMinutes() }
}
function insulinOf(p) { // AAPS 3 keeps "dia" in the profile, AAPS 4 an insulin with times in milliseconds
  const c = p.iCfg || p.icfg || (which === "" && P.active?.iCfg);
  if (c && c.insulinEndTime > 0) return { dia: c.insulinEndTime / 36e5, peak: c.insulinPeakTime / 6e4, name: c.insulinLabel };
  return p.dia > 0 ? { dia: +p.dia } : null;
}
// Later versions of AAPS name a switch "Default (110%)"; fall back to the bare name.
const stored = name => P.profiles[name] || P.profiles[String(name || "").replace(/ \(\d+%.*\)$/, "")];
const pick = p => JSON.stringify(["basal", "carbratio", "sens", "target_low", "target_high"].map(k => schedule(p[k]))) + /mmol/i.test(p.units);

async function showProfile() {
  $("profileNote").textContent = P ? "" : "Loading…";
  try { P = await API.profile() } catch (e) { P = null; $("profileBody").hidden = true; $("profileNote").textContent = `The profile could not be loaded. ${e.message}. Reload to try again.`; return }
  const names = Object.keys(P.profiles || {}), a = P.active;
  P.profiles ||= {};
  $("profileBody").hidden = !names.length && !a?.values;
  if ($("profileBody").hidden) { $("profileNote").textContent = "No profile uploaded yet. AAPS sends it with its next sync."; return }
  $("profileNote").textContent = "";
  P.running = a && (a.values || stored(a.profile)); // values = what the switch itself carried, when the server sends it
  $("activeBox").hidden = !a;
  if (a) {
    const pct = +(a.percentage ?? 100), shift = +(a.timeshift || 0), since = new Date(a.since * 1000), end = a.duration > 0 ? new Date((a.since + a.duration * 60) * 1000) : null;
    $("activeName").textContent = a.profile; $("activePct").textContent = `${pct}%`; $("activePct").className = pct === 100 ? "" : "changed";
    $("activeSince").textContent = `Active since ${dayText(since)}, ${clock(since)}. ` + (end ? `Ends ${dayText(end)}, ${clock(end)}.` : "No end set.");
    const effect = [];
    if (pct !== 100) effect.push(`Basal is ${pct > 100 ? "raised" : "lowered"} to ${pct}%. Carb ratio and ISF are divided by ${trim(pct / 100)}, so each unit is taken to cover ${pct > 100 ? "less" : "more"}.`);
    if (shift) effect.push(`Every schedule runs ${trim(Math.abs(shift))} h ${shift > 0 ? "later" : "earlier"}.`);
    $("activeEffect").textContent = effect.join(" ") || "Running at 100%, with no time shift.";
    const now = stored(a.profile); $("edited").hidden = !(a.values && now && pick(a.values) !== pick(now));
  }
  $("which").replaceChildren(...[...(P.running ? [["", "Running now"]] : []), ...names.map(n => [n, n])].map(([v, t]) => { const b = el("button", {}, t); b.dataset.v = v; return b }));
  if (which === "" ? !P.running : !P.profiles[which]) which = P.running ? "" : names.includes(P.defaultProfile) ? P.defaultProfile : names[0];
  $("switchNote").textContent = P.switches?.length ? "The last 30 days, newest first." : "None in the last 30 days.";
  $("switchRows").replaceChildren(...(P.switches || []).map(s => { const d = new Date(s.t * 1000); return el("tr", {}, el("td", {}, dayText(d), el("span", { className: "sub" }, " " + clock(d))), el("td", {}, s.profile), num(`${s.percentage ?? 100}%`), num(s.timeshift ? `${s.timeshift > 0 ? "+" : "−"}${trim(Math.abs(s.timeshift))} h` : "–"), num(s.duration > 0 ? dur(s.duration) : "no end")) }));
  $("switchRows").parentNode.hidden = !P.switches?.length;
  drawProfile();
}
function drawProfile() {
  const p = which === "" ? P.running : P.profiles[which]; if (!p) return;
  const run = which === "" && P.active, pct = run ? +(P.active.percentage ?? 100) / 100 : 1, shift = run ? +(P.active.timeshift || 0) : 0;
  const toMg = /mmol/i.test(p.units) ? MMOL : 1; // sens and targets are written in the profile's own unit
  const S = { basal: schedule(p.basal, pct, shift), ic: schedule(p.carbratio, 1 / pct, shift), isf: schedule(p.sens, toMg / pct, shift), lo: schedule(p.target_low, toMg, shift), hi: schedule(p.target_high, toMg, shift) };
  const now = minuteNow(p.timezone), ins = insulinOf(p), total = S.basal.reduce((s, [t, v], i) => s + v * ((S.basal[i + 1]?.[0] ?? DAY) - t) / 60, 0);
  press("which", which);
  const fig = (l, v, unit, sub) => el("div", {}, el("dt", {}, l), el("dd", {}, v, unit && el("small", {}, unit)), sub && el("dd", { className: "sub" }, sub));
  const range = (a, b) => a == null ? "–" : gl(a) === gl(b) ? gl(a) : `${gl(a)}–${gl(b)}`, val = (s, f) => s.length ? f(valueAt(s, now)) : "–", over = (list, f) => { // the current value alone would hide that the schedule changes through the day
      const v = list.flatMap(s => s.map(p => p[1])); if (!v.length) return "";
      const a = f(Math.min(...v)), b = f(Math.max(...v)); return a === b ? "all day" : `now, ${a}–${b} over the day`;
    };
  $("profileFigs").replaceChildren(
    fig("Basal", val(S.basal, trim), "U/h", over([S.basal], trim)), fig("Carb ratio", val(S.ic, v => trim(v, 1)), "g/U", over([S.ic], v => trim(v, 1))), fig("ISF", val(S.isf, gl), unitName, over([S.isf], gl)), fig("Target", range(valueAt(S.lo, now), valueAt(S.hi, now)), unitName, over([S.lo, S.hi], gl)),
    fig("Basal per day", trim(total), "U", "whole schedule"), fig("DIA", ins ? trim(ins.dia, 1) : "–", ins && "h", ins ? [ins.name, ins.peak > 0 && `peak ${Math.round(ins.peak)} min`].filter(Boolean).join(", ") : "not in this profile"));
  plots.forEach(u => u.destroy()); plots = [];
  const css = getComputedStyle(document.documentElement), c = k => css.getPropertyValue("--" + k).trim();
  const times = [...new Set([...S.lo, ...S.hi].map(x => x[0]))].sort((a, b) => a - b), targets = times.map(t => [t, valueAt(S.lo, t), valueAt(S.hi, t)]);
  const cards = [["Basal", "U/h", S.basal, trim, "insulin", true], ["Carb ratio", "g per U", S.ic, v => trim(v, 1), "carbs"], ["ISF", `${unitName} per U`, S.isf, gl, "fg"], ["Target", unitName, targets, gl, "target"]];
  const holders = cards.map(([name, unit, s, f]) => {
    const plot = el("div", { className: "mini" }); plot.setAttribute("aria-hidden", "true"); // the table under it says the same
    const cur = s.reduce((k, r, i) => r[0] <= now ? i : k, 0);
    return [plot, el("section", {}, el("h3", {}, name, el("span", { className: "sub" }, unit)), plot,
      s.length ? el("table", {}, el("tbody", {}, ...s.map((r, i) => el("tr", { className: i === cur ? "cur" : "" }, el("td", {}, `${minuteText(r[0])} to ${minuteText(s[i + 1]?.[0] ?? 0)}`, i === cur && el("span", { className: "sub" }, " now")), num(r.length > 2 ? range(r[1], r[2]) : f(r[1])))))) : el("p", { className: "note" }, "Not in this profile."))];
  });
  $("scheds").replaceChildren(...holders.map(h => h[1]));
  cards.forEach(([, , s, f, color, zero], i) => {
    if (!s.length) return;
    const X = [...s.map(r => r[0]), DAY], col = k => [...s.map(r => r[k]), s[s.length - 1][k]], two = s[0].length > 2, all = s.flatMap(r => r.slice(1)), hi = Math.max(...all), lo = Math.min(...all);
    const line = { stroke: c(color), width: 2, points: { show: false }, paths: uPlot.paths.stepped({ align: 1 }) }, yr = zero ? [0, hi * 1.15 || 1] : [lo * .8, hi * 1.12], box = holders[i][0], font = "13px system-ui, sans-serif";
    plots.push(new uPlot({
      width: box.clientWidth, height: 130, padding: [10, 24, 0, 0], legend: { show: false }, cursor: { show: false },
      scales: { x: { time: false, range: [0, DAY] }, y: { range: yr } },
      axes: [{ size: 26, gap: 6, font, stroke: c("mute"), splits: () => [0, 360, 720, 1080, 1440], values: (u, v) => v.map(m => h12 ? `${m / 60 % 12 || 12} ${m % DAY < 720 ? "AM" : "PM"}` : `${String(m / 60).padStart(2, "0")}:00`), grid: { stroke: c("grid"), width: 1 }, ticks: { show: false } },
        { size: 42, gap: 6, font, stroke: c("mute"), splits: () => [...new Set([lo, hi])].filter((v, k, a) => !k || (v - a[0]) / (yr[1] - yr[0]) > .16), values: (u, v) => v.map(x => f(x)), grid: { stroke: c("grid"), width: 1 }, ticks: { show: false } }],
      series: [{}, { ...line, fill: zero ? c(color) + "33" : null }, ...(two ? [{ ...line }] : [])], bands: two ? [{ series: [2, 1], fill: c("band") }] : [],
      hooks: { draw: [u => { const x = u.valToPos(now, "x", true); u.ctx.save(); u.ctx.strokeStyle = c("fg"); u.ctx.globalAlpha = .6; u.ctx.lineWidth = devicePixelRatio; u.ctx.setLineDash([3 * devicePixelRatio, 3 * devicePixelRatio]); u.ctx.beginPath(); u.ctx.moveTo(x, u.bbox.top); u.ctx.lineTo(x, u.bbox.top + u.bbox.height); u.ctx.stroke(); u.ctx.restore() }] },
    }, two ? [X, col(1), col(2)] : [X, col(1)], box));
  });
  const up = P.startDate ? new Date(P.startDate) : null;
  $("tz").textContent = `Times are in ${p.timezone || "the phone's time zone"}. The dashed line is now.` + (up && !isNaN(up) ? ` Profiles last uploaded ${dayText(up)}, ${clock(up)}.` : "");
}

/* ---------- log ---------- */
let kind = "", lastId = null, lastDay = "", ticket = 0;
const isObj = v => v && typeof v === "object", an = s => (/^[aeiou]/i.test(s) ? "an " : "a ") + s;
const VERB = { "doc.replace": "re-uploaded", "doc.update": "replaced", "doc.patch": "edited", "doc.delete": "deleted", "doc.purge": "permanently removed" };
function docName(e) { // "a Meal Bolus treatment (4.2 U, 45 g)"
  const d = { ...(e.before || {}), ...(e.after || {}) }, has = [];
  if (+d.insulin) has.push(`${trim(d.insulin)} U`); if (+d.carbs) has.push(`${trim(d.carbs)} g`);
  const glu = d.sgv ?? d.mbg; if (e.collection === "entries" && +glu) has.push(`${gl(+glu * (/mmol/i.test(d.units) ? MMOL : 1))} ${unitName}`);
  if (d.eventType === "Profile Switch") has.push(d.originalProfileName ? `${d.originalProfileName} ${d.percentage ?? 100}%` : d.profile);
  const what = { treatments: `${d.eventType || ""} treatment`.trim(), entries: "glucose reading", devicestatus: "device status", profile: "profile set", food: "food entry", settings: "settings document" }[e.collection] || `${e.collection || "unknown"} document`;
  return an(what) + (has.filter(Boolean).length ? ` (${has.filter(Boolean).join(", ")})` : "");
}
function sentence(e) {
  const d = { ...(e.before || {}), ...(e.after || {}) }, n = d.name || d.subject || d.user || e.identifier || "someone", role = d.role ? ` (${d.role})` : "";
  if (VERB[e.action]) return `${VERB[e.action]} ${docName(e)}`;
  return { "user.add": `added the web user ${n}${role}`, "user.password": `changed the password of ${n}`, "user.delete": `deleted the web user ${n}`, "subject.add": `added the API user ${n}${role}`, "subject.token": `gave ${n} a new token`, "subject.delete": `deleted the API user ${n}`,
    "secret.set": "set the v1 secret", "secret.clear": "removed the v1 secret", "key.create": "created the server key", "config.ranges": "changed the glucose ranges", "config.forecast": "changed the forecast curves", "config.units": "changed the glucose unit", "config.alarms": "changed the alarms", "alarm.snooze": `snoozed the ${{ 1: "", 2: "urgent " }[d.level] ?? ""}${{ default: "glucose", "Time Ago": "no-data", Loop: "loop", Reservoir: "reservoir", "Pump battery": "pump battery", "Phone battery": "phone battery" }[d.group] || d.group} alarm for ${d.minutes} min` }[e.action] || `did ${e.action}`;
}
// A document as path → text, looking inside nested objects and JSON kept as text (profileJson and the like).
function flat(v, path = "", out = new Map()) {
  if (typeof v === "string" && /^\s*[[{]/.test(v)) try { v = JSON.parse(v) } catch { /* plain text after all */ }
  if (isObj(v) && Object.keys(v).length) for (const k of Object.keys(v)) flat(v[k], path ? `${path} › ${k}` : k, out);
  else if (path) out.set(path, isObj(v) ? (Array.isArray(v) ? "[]" : "{}") : v === null ? "null" : String(v));
  return out;
}
const HOUSEKEEPING = /^(srvModified|srvCreated|modifiedBy|subject)$/;
const cell = v => v == null || v === "" ? el("td", { className: "gone" }, v == null ? "–" : "empty") : v.length > 160 ? el("td", {}, el("details", {}, el("summary", {}, v.slice(0, 80) + "…"), v)) : el("td", {}, v);
function changes(e) {
  const a = flat(e.before), b = flat(e.after), keys = [...new Set([...a.keys(), ...b.keys()])], diff = keys.filter(k => a.get(k) !== b.get(k)), main = diff.filter(k => !HOUSEKEEPING.test(k)), rest = keys.filter(k => !main.includes(k));
  const table = (list, limit) => el("table", { className: "diff" }, el("thead", {}, el("tr", {}, el("th", {}, "Field"), e.before && el("th", {}, "Before"), e.after && el("th", {}, "After"))),
    el("tbody", {}, ...list.slice(0, limit).map(k => el("tr", {}, el("th", {}, k), e.before && cell(a.get(k)), e.after && cell(b.get(k))))));
  const box = el("div", { className: "changes" }, el("p", { className: "sub" }, [new Date(e.at).toLocaleString(), e.action, e.identifier].filter(Boolean).join(", ")));
  if (!keys.length) box.append(el("p", { className: "note" }, "Nothing more was recorded."));
  else if (main.length) box.append(table(main, 200));
  else box.append(el("p", { className: "note" }, "No field changed."));
  if (main.length > 200) box.append(el("p", { className: "note" }, `${main.length - 200} more changed fields are not shown.`));
  if (rest.length) {
    const more = el("details", {}, el("summary", {}, `${rest.length} other ${rest.length === 1 ? "field" : "fields"}`));
    more.addEventListener("toggle", () => { if (more.open && !more.querySelector("table")) more.append(table(rest, 400)) });
    box.append(more);
  }
  return box;
}
function row(e) {
  const d = el("details", { className: "entry" }, el("summary", {}, el("time", {}, clock(new Date(e.at))), el("span", {}, el("b", {}, e.who || "Someone"), " " + sentence(e))));
  d.addEventListener("toggle", () => { if (d.open && !d.querySelector(".changes")) d.append(changes(e)) }); // built only when opened
  return d;
}
async function loadLog(fresh) {
  const mine = ++ticket; press("kind", kind);
  if (fresh) { lastId = null; lastDay = "" }
  $("logNote").textContent = "Loading…"; $("older").disabled = true;
  let r;
  try { r = await API.log(lastId, kind) }
  catch (e) { if (mine !== ticket) return; if (fresh) { $("logList").replaceChildren(); $("older").hidden = true } $("older").disabled = false; $("logNote").textContent = `The log could not be loaded. ${e.message}. ${fresh ? "Reload" : "Choose Show older"} to try again.`; return }
  if (mine !== ticket) return;
  if (fresh) $("logList").replaceChildren();
  for (const e of r.entries || []) {
    const day = new Date(e.at).toLocaleDateString([], { weekday: "long", month: "long", day: "numeric" });
    if (day !== lastDay) { $("logList").append(el("h2", {}, day)); lastDay = day }
    $("logList").append(row(e)); lastId = e.id;
  }
  $("older").hidden = !r.more; $("older").disabled = false;
  $("logNote").textContent = lastId == null ? (kind ? "Nothing of this kind has been changed yet." : "Nothing has been changed yet.") : r.more ? "" : "That is everything.";
}

/* ---------- sections: #ranges, #profile, #log ---------- */
let view;
function route() {
  const h = location.hash.slice(1); view = h === "profile" || h === "log" ? h : "ranges";
  for (const v of ["ranges", "profile", "log"]) $("view-" + v).hidden = v !== view;
  press("tabs", view);
  if (view === "profile") showProfile(); else if (view === "log") loadLog(true);
}
choose("tabs", v => location.hash = v);
// The unit is saved on the server, after a question: the phones' alarm texts use it.
choose("units", v => {
  if (v === (mmol ? "mmol" : "mgdl") || !confirm("Units should be consistent with connected phones. Save?")) return;
  $("unitForm").elements.unit.value = v; $("unitForm").submit();
});
choose("which", v => { which = v; drawProfile() });
choose("kind", v => { kind = v; loadLog(true) });
$("older").addEventListener("click", () => loadLog(false));
addEventListener("hashchange", route);
const redraw = () => { if (view === "profile" && P && !$("profileBody").hidden) drawProfile() };
matchMedia("(prefers-color-scheme: dark)").addEventListener("change", redraw);
let lastW = innerWidth, timer;
addEventListener("resize", () => { if (innerWidth === lastW) return; lastW = innerWidth; clearTimeout(timer); timer = setTimeout(redraw, 80) });

$("sampleNote").hidden = !window.SAMPLE;
showRanges(); route();
})();
