// sucrose settings page: shows the range limits in this browser's unit (the
// one chosen on the main page, stored as "units"); the form sends the unit
// along and the server converts back to mg/dL.
"use strict";
(() => {
  const MMOL = 18.0182; // mg/dL per mmol/L, as Nightscout
  const toMmol = (mgdl) => (Math.round((mgdl / MMOL) * 10) / 10).toFixed(1);
  globalThis.sucroseSettings = { toMmol };
  if (typeof document === "undefined") return; // loaded by the Node tests

  let units = "mgdl";
  try {
    units = localStorage.getItem("units") === "mmol" ? "mmol" : "mgdl";
  } catch {
    // storage blocked: mg/dL
  }
  document.querySelector("input[name=unit]").value = units;
  for (const el of document.querySelectorAll(".unitname")) el.textContent = units === "mmol" ? "mmol/L" : "mg/dL";
  if (units !== "mmol") return;
  for (const input of document.querySelectorAll("input[data-mgdl]")) {
    input.step = "0.1";
    input.value = toMmol(Number(input.dataset.mgdl));
  }
})();
