// Tests for the pure parts of the page scripts. Run: node --test web/js_test.mjs
// The scripts are loaded into a context without a page, where they only hand
// over their pure functions (sucroseLib).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

function load(file) {
  const context = { window: {} };
  vm.runInNewContext(readFileSync(new URL(file, import.meta.url), "utf8"), context);
  return context;
}
const lib = load("./static/sucrose.js").sucroseLib;

test("ranges default to the consensus limits; 180 is in range, 250 is high", () => {
  assert.deepEqual({ ...lib.LIM }, { vlow: 54, low: 70, target: 100, high: 180, vhigh: 250 });
  const cases = [[53, "very-low"], [54, "low"], [69, "low"], [70, "target"], [180, "target"],
    [181, "high"], [250, "high"], [251, "very-high"]];
  for (const [v, want] of cases) assert.equal(lib.level(v), want, String(v));
});

test("statistics: mean, SD, CV, GMI and time in ranges", () => {
  // 10 readings: 2 very low, 1 low, 5 in range, 1 high, 1 very high
  const g = [50, 52, 65, 100, 120, 140, 160, 180, 200, 300].map((v, i) => [i * 300, v]);
  const s = lib.stats(g);
  const mean = 136.7;
  assert.equal(s.n, 10);
  assert.ok(Math.abs(s.mean - mean) < 1e-9);
  const sd = Math.sqrt(g.reduce((a, p) => a + (p[1] - mean) ** 2, 0) / 10); // population SD, as Tidepool/AGP
  assert.ok(Math.abs(s.sd - sd) < 1e-9);
  assert.ok(Math.abs(s.cv - (sd / mean) * 100) < 1e-9);
  assert.ok(Math.abs(s.gmi - (3.31 + 0.02392 * mean)) < 1e-9);
  assert.deepEqual(Object.fromEntries(Object.entries(s.share).map(([k, v]) => [k, Math.round(v)])),
    { "very-low": 20, low: 10, target: 50, high: 10, "very-high": 10 });
  assert.equal(s.lo[1], 50);
  assert.equal(s.hi[1], 300);
  assert.equal(lib.stats([]), null);
});

test("percentiles interpolate between readings", () => {
  const a = [1, 2, 3, 4, 5];
  assert.equal(lib.quantile(a, 0.5), 3);
  assert.equal(lib.quantile(a, 0.25), 2);
  assert.equal(lib.quantile([10, 20], 0.5), 15);
});

test("trend from the last 15 minutes: 1, 2, 3 mg/dL per minute are the steps", () => {
  const two = (rise) => [[0, 100], [900, 100 + rise * 15]];
  assert.equal(lib.trendOf(two(0.5)), "Flat");
  assert.equal(lib.trendOf(two(1.5)), "FortyFiveUp");
  assert.equal(lib.trendOf(two(-2.5)), "SingleDown");
  assert.equal(lib.trendOf(two(3.5)), "DoubleUp");
  assert.equal(lib.trendOf([[0, 100], [300, 105]]), null); // no reading 15 minutes back
});

test("the date chooser's month: weeks from Sunday, padded; each day has data, is empty, or is off", () => {
  const has = new Set(["2026-12-03", "2026-12-29"]), first = new Date(2026, 11, 3), today = new Date(2026, 11, 29);
  const weeks = lib.monthGrid(2026, 11, d => lib.dayState(d, has, first, today));
  assert.equal(weeks.length, 5); // 1 December 2026 is a Tuesday: 2 + 31 days fill five weeks
  assert.ok(weeks.every(w => w.length === 7));
  assert.equal(weeks[0][0], null); // Sunday 29 and Monday 30 November are not shown
  assert.equal(weeks[0][1], null);
  const state = day => weeks.flat().find(c => c && c.date.getDate() === day).state;
  assert.equal(state(1), "off");   // before the first stored day: can't be chosen
  assert.equal(state(2), "off");
  assert.equal(state(3), "data");  // the first stored day
  assert.equal(state(4), "empty"); // nothing stored, but inside the stored span: gray, can be chosen
  assert.equal(state(28), "empty");
  assert.equal(state(29), "data"); // today
  assert.equal(state(30), "off");  // to come
  assert.equal(weeks[4][4].date.getDate(), 31);
  assert.equal(weeks[4][5], null);
  assert.equal(lib.monthGrid(2026, 1, () => "data").length, 4); // February 2026 starts on a Sunday: exactly four weeks
  // Unknown (GET /days failed): every past day can be chosen, none is marked empty.
  assert.equal(lib.dayState(new Date(2020, 0, 1), null, null, today), "data");
  assert.equal(lib.dayState(new Date(2026, 11, 30), null, null, today), "off");
  // An empty database: nothing can be chosen.
  assert.equal(lib.dayState(new Date(2026, 11, 28), new Set(), null, today), "off");
});

test("forecast: a third of the view after now, at most 4 hours", () => {
  const h = 3600;
  for (const [view, ahead] of [[3, 1], [6, 2], [12, 4], [24, 4], [48, 4], [168, 4]]) assert.equal(lib.aheadOf(view * h), ahead * h, `${view} h`);
});

// plain: a copy made in this realm (arrays made inside the script's sandbox have another Array).
const plain = v => JSON.parse(JSON.stringify(v));

test("forecast: the curves that are on and sent, in their colors; dark mode uses AAPS's lighter defaults", () => {
  const now = 1798459200, status = {
    forecast: { at: now - 120, iob: [120, 118], cob: [120, 126], zt: [120, 110] },
    curves: { iob: { on: true, color: "#1e88e5" }, cob: { on: true, color: "#123456" }, uam: { on: true, color: "#c9bd60" }, zt: { on: false, color: "#00d2d2" } },
  };
  const light = lib.curvesOf(status, false, now);
  assert.deepEqual(plain(light.map(c => [c.key, c.color])), [["iob", "#1e88e5"], ["cob", "#123456"]]); // UAM is on but not sent; ZT is off
  assert.deepEqual(light[0].values, [120, 118]);
  assert.equal(light[0].at, now - 120);
  assert.deepEqual(plain(lib.curvesOf(status, true, now).map(c => c.color)), ["#64b5f6", "#123456"]); // a chosen color stays
  assert.deepEqual(plain(lib.curvesOf(status, false, now - 120 + 15 * 60 + 1)), []); // older than 15 minutes
  assert.deepEqual(plain(lib.curvesOf({}, false, now)), []);
});

test("forecast: a curve's value at a moment, from its 5-minute steps", () => {
  const c = { at: 1000, values: [100, 110, 120] };
  assert.equal(lib.forecastAt(c, 1000), 100);
  assert.equal(lib.forecastAt(c, 1000 + 290), 110); // nearest step
  assert.equal(lib.forecastAt(c, 1000 + 600), 120);
  assert.equal(lib.forecastAt(c, 1000 + 900), null); // after the end
  assert.equal(lib.forecastAt(c, 800), null);        // before it starts
});

test("forecast: its end is the last step of the longest curve", () => {
  assert.equal(lib.forecastEnd([{ at: 1000, values: [1, 2, 3] }, { at: 1000, values: Array(48).fill(1) }]), 1000 + 47 * 300);
  assert.equal(lib.forecastEnd([]), 0);
});

test("a range change keeps the picked time at its place, moved left only past the end", () => {
  const h = 3600, end = 100 * h;
  // 50 h picked a third of the way across; 3 h → 12 h: still a third across.
  assert.deepEqual(plain(lib.keepAt(50 * h, 1 / 3, 12 * h, end)), { from: 46 * h, to: 58 * h });
  // The middle stays the middle.
  assert.deepEqual(plain(lib.keepAt(50 * h, 0.5, 24 * h, end)), { from: 38 * h, to: 62 * h });
  // Near the end: the window stops at the end, the time stays inside it.
  const w = lib.keepAt(99 * h, 0.9, 24 * h, end);
  assert.deepEqual(plain(w), { from: 76 * h, to: 100 * h });
  assert.ok(w.from <= 99 * h && 99 * h <= w.to);
});

test("basal segments are cut at a day's edges and add up to units", () => {
  const h = 3600, d = { glucose: [], carbs: [], bolus: [], smb: [],
    basal: [[0, 2 * h, 1, 1, 0], [2 * h, 3 * h, 2, 1, 1], [3 * h, 30 * h, 0.5, 0.5, 0]] };
  const day = lib.within(d, h, 25 * h); // 01:00 to 01:00 the next day
  assert.deepEqual(plain(day.basal), [[h, 2 * h, 1, 1, 0], [2 * h, 3 * h, 2, 1, 1], [3 * h, 25 * h, 0.5, 0.5, 0]]);
  assert.equal(lib.basalUnits(day.basal), 1 + 2 + 22 * 0.5);
  assert.equal(lib.basalUnits([]), 0);
});
