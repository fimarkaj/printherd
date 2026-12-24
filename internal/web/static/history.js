// The History page: every print on every printer (GET /api/history),
// filtered by printer and outcome. Records hold no names of people.
"use strict";
(() => {
  const { esc, icon, getJSON, baseName, duration } = window.PF;
  const $ = (s) => document.querySelector(s);
  const OUTCOME = { finished: "Finished", cancelled: "Cancelled", failed: "Failed", interrupted: "Interrupted" };
  const SOURCE = { prusaslicer: ["layers", "PrusaSlicer"], browser: ["monitor", "Browser"], sd: ["file", "Printer's SD card"] };
  const PROBLEM = { offline: "is offline", down: "is not answering", key: "refused the API key", oldbuild: "runs an older printherd" };
  let outcome = "";
  let records = [];

  const when = (iso) => new Date(iso).toLocaleString([], { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });

  async function loadPrinters(wanted) {
    try {
      const list = await getJSON("/api/printers");
      $("#printer").insertAdjacentHTML("beforeend", list.map((p) => `<option value="${esc(p.id)}">Printer ${esc(p.name)}</option>`).join(""));
    } catch (e) { /* the filter just stays "All printers" */ }
    if (wanted && ![...$("#printer").options].some((o) => o.value === wanted)) {
      $("#printer").insertAdjacentHTML("beforeend", `<option value="${esc(wanted)}">${esc(wanted)}</option>`);
    }
    $("#printer").value = wanted || "";
  }

  async function load() {
    const pr = $("#printer").value;
    try {
      const r = await getJSON("/api/history?limit=500" + (pr ? "&printer=" + encodeURIComponent(pr) : ""));
      records = r.records;
      const bad = (r.linked || []).filter((l) => !l.ok);
      $("#partial").hidden = !bad.length;
      if (bad.length) $("#partial span:last-child").textContent = bad.map((l) => l.pi + " " + (PROBLEM[l.problem] || "did not answer")).join("; ") + ". Its prints are missing from this list.";
    } catch (e) {
      records = [];
      $("#rows").innerHTML = `<tr><td colspan="6" class="empty-row">Cannot read the history: ${esc(e.message)}</td></tr>`;
      return;
    }
    render();
  }

  function render() {
    const opts = [["", "All"], ["finished", "Finished"], ["cancelled", "Cancelled"], ["failed", "Failed"], ["interrupted", "Interrupted"]];
    $("#outcome").innerHTML = opts.map(([k, l]) =>
      `<button type="button" data-o="${k}" aria-pressed="${outcome === k}">${l} <span class="n">${k ? records.filter((h) => h.outcome === k).length : records.length}</span></button>`).join("");
    const rows = records.filter((h) => !outcome || h.outcome === outcome);
    $("#count").textContent = rows.length + (rows.length === 1 ? " print" : " prints");
    $("#rows").innerHTML = rows.map((h) => {
      const took = duration((new Date(h.ended) - new Date(h.started)) / 1000);
      const [sic, slabel] = Object.hasOwn(SOURCE, h.source) ? SOURCE[h.source] : ["file", h.source];
      const file = h.file ? baseName(h.file) : "SD card print";
      return `<tr>
        <td><span class="fcell"><span class="thumb ph">${icon("box")}</span><span style="min-width:0"><span class="fname" title="${esc(h.file || "")}">${esc(file)}</span><span class="sub phone-only">${esc(when(h.started))}, ${took}, ${esc(slabel)}</span></span></span></td>
        <td class="num-cell">${esc(h.printer)}${h.pi ? `<span class="sub"> ${esc(h.pi)}</span>` : ""}</td>
        <td class="hide-phone">${esc(when(h.started))}</td>
        <td class="hide-phone">${took}</td>
        <td class="hide-phone"><span class="src">${icon(sic)}${esc(slabel)}</span></td>
        <td><span class="pill o-${esc(h.outcome)}"><span class="dot"></span>${esc(OUTCOME[h.outcome] || h.outcome)}</span></td>
      </tr>`;
    }).join("") || `<tr><td colspan="6" class="empty-row">${records.length ? "No prints match." : "No prints yet."}</td></tr>`;
  }

  $("#printer").addEventListener("change", load);
  $("#outcome").addEventListener("click", (e) => { const b = e.target.closest("[data-o]"); if (b) { outcome = b.dataset.o; render(); } });
  loadPrinters(new URLSearchParams(location.search).get("printer") || "").then(load);
})();
