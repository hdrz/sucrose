// Tests for the pure helpers of web/static/app.js. Run: node --test web/js_test.mjs
// The page script is loaded into an empty context (no document), where it only
// defines its helpers.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const context = {};
vm.runInNewContext(readFileSync(new URL("./static/app.js", import.meta.url), "utf8"), context);
const lib = context.sucroseLib;
const ranges = { veryLow: 54, low: 70, high: 180, veryHigh: 250 };

test("mg/dL to mmol/L, one decimal, as Nightscout", () => {
  assert.equal(lib.toUnit(120, "mmol"), 6.7);
  assert.equal(lib.toUnit(180, "mmol"), 10.0);
  assert.equal(lib.toUnit(54, "mmol"), 3.0);
  assert.equal(lib.toUnit(120.6, "mgdl"), 121);
  assert.equal(lib.formatBG(180, "mmol"), "10.0");
  assert.equal(lib.formatBG(99.5, "mgdl"), "100");
  assert.equal(lib.formatBG(null, "mgdl"), "–");
});

test("ranges, limits included in the target", () => {
  const cases = [[53, "veryLow"], [54, "low"], [69, "low"], [70, "target"], [180, "target"],
    [181, "high"], [250, "high"], [251, "veryHigh"]];
  for (const [v, want] of cases) assert.equal(lib.rangeOf(v, ranges), want, String(v));
});

test("arrows and deltas", () => {
  assert.equal(lib.arrowOf("Flat"), "→");
  assert.equal(lib.arrowOf("DoubleDown"), "⇊");
  assert.equal(lib.arrowOf("unknown"), "");
  assert.equal(lib.formatDelta(3, "mgdl"), "+3");
  assert.equal(lib.formatDelta(-4.4, "mgdl"), "−4");
  assert.equal(lib.formatDelta(9, "mmol"), "+0.5");
  assert.equal(lib.formatDelta(0, "mmol"), "+0.0");
  assert.equal(lib.formatDelta(null, "mgdl"), "");
});

test("age text", () => {
  const now = 10 * 24 * 3600 * 1000;
  assert.equal(lib.ageText(now - 20 * 1000, now), "just now");
  assert.equal(lib.ageText(now - 5 * 60000, now), "5 min ago");
  assert.equal(lib.ageText(now - 3 * 3600000, now), "3 h ago");
  assert.equal(lib.ageText(now - 3 * 86400000, now), "3 days ago");
});

test("at least a day is fetched", () => {
  assert.equal(lib.fetchHours(3), 24);
  assert.equal(lib.fetchHours(24), 24);
  assert.equal(lib.fetchHours(168), 168);
});

test("the shown window and dragging it", () => {
  const to = 100000;
  const bounds = { min: to - 24 * 3600, max: to };
  const view = lib.liveView(to, 3);
  assert.deepEqual({ ...view }, { min: to - 3 * 3600, max: to });
  // back one hour
  assert.deepEqual({ ...lib.panView(view, -3600, bounds) }, { min: to - 4 * 3600, max: to - 3600 });
  // not past now
  assert.deepEqual({ ...lib.panView(view, 600, bounds) }, { ...view });
  // not before the fetched data
  assert.deepEqual({ ...lib.panView(view, -48 * 3600, bounds) }, { min: bounds.min, max: bounds.min + 3 * 3600 });
});

test("the hover readout names glucose, carbs, bolus and SMB nearby", () => {
  const carbs = { t: [1000, 5000], g: [45, 10] };
  const bolus = { t: [1030, 2000], u: [4.5, 0.25], smb: [false, true] };
  assert.equal(lib.readoutText(1000, 121, carbs, bolus, "mgdl", 150, "14:05"),
    "14:05 · 121 mg/dL · carbs 45 g · bolus 4.5 U");
  assert.equal(lib.readoutText(2000, 180, carbs, bolus, "mmol", 150, "14:22"),
    "14:22 · 10.0 mmol/L · SMB 0.25 U");
  assert.equal(lib.readoutText(3000, null, carbs, bolus, "mgdl", 150, "14:39"), "14:39");
  assert.deepEqual([...lib.near([1, 5, 9], 6, 1)], [1]);
});
