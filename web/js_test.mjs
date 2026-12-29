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

test("the date chooser's month: weeks from Sunday, padded, days without data off", () => {
  const has = new Set(["2026-12-01", "2026-12-29"]);
  const weeks = lib.monthGrid(2026, 11, d => has.has(lib.iso(d)));
  assert.equal(weeks.length, 5); // 1 December 2026 is a Tuesday: 2 + 31 days fill five weeks
  assert.ok(weeks.every(w => w.length === 7));
  assert.equal(weeks[0][0], null); // Sunday 29 and Monday 30 November are not shown
  assert.equal(weeks[0][1], null);
  assert.equal(lib.iso(weeks[0][2].date), "2026-12-01");
  assert.equal(weeks[0][2].on, true);
  assert.equal(weeks[0][3].on, false); // 2 December: no data
  assert.equal(lib.iso(weeks[4][2].date), "2026-12-29");
  assert.equal(weeks[4][2].on, true);
  assert.equal(weeks[4][4].date.getDate(), 31);
  assert.equal(weeks[4][5], null);
  assert.equal(lib.monthGrid(2026, 1, () => true).length, 4); // February 2026 starts on a Sunday: exactly four weeks
});
