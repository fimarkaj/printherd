// The file preview shared by Upload and Library: a 3D view with a layer
// slider, the file's PrusaSlicer info (GET /api/files/info) and "Send to
// printer", which opens the start flow (and so the bed-clear question).
"use strict";
window.PFPreview = (() => {
  const { esc, icon, libraryURL, baseName, dirName, getJSON, toast } = window.PF;

  const human = (n) => (n < 1e6 ? (n / 1e3).toFixed(1) + " kB" : n < 1e9 ? (n / 1e6).toFixed(1) + " MB" : (n / 1e9).toFixed(1) + " GB");

  // info rows: only what the file says
  function rows(i) {
    const out = [];
    const add = (k, v) => { if (v !== undefined && v !== null && v !== "") out.push(`<dt>${k}</dt><dd>${esc(v)}</dd>`); };
    add("Print time", i.printTime);
    if (i.filamentG !== undefined || i.filamentMm !== undefined) {
      const parts = [];
      if (i.filamentG !== undefined) parts.push(i.filamentG.toFixed(1) + " g");
      if (i.filamentMm !== undefined) parts.push((i.filamentMm / 1000).toFixed(2) + " m");
      add("Filament", parts.join(", "));
    }
    add("Material", i.filamentType);
    add("Layer height", i.layerHeight !== undefined ? i.layerHeight + " mm" : "");
    add("Nozzle", i.nozzleDiameter !== undefined ? i.nozzleDiameter + " mm" : "");
    add("Temperatures", i.nozzleTemp !== undefined ? i.nozzleTemp + " °C nozzle" + (i.bedTemp !== undefined ? ", " + i.bedTemp + " °C bed" : "") : "");
    add("Sliced for", i.printerModel);
    add("Slicer", i.slicer);
    return out.join("");
  }

  // render fills el for the library file path. opts: note (text under the
  // name), secondary (extra button html), onSecondary(button, name).
  async function render(el, path, opts = {}) {
    el.innerHTML = `
      <div class="preview">
        <div class="stage">
          <div class="viewer"><span class="hint">Drag to turn, scroll or pinch to zoom</span></div>
          <div class="slider"><span>Layer</span><input type="range" min="1" max="1" value="1" aria-label="Show up to layer" disabled><output>—</output></div>
        </div>
        <aside class="info">
          <div>
            <h2>${esc(baseName(path)).replace(/_/g, "_<wbr>")}</h2>
            <p class="from" id="pv-note" style="margin-top:4px">${esc(opts.note || dirName(path))}</p>
          </div>
          <dl id="pv-rows"></dl>
          <p class="from" id="pv-from" hidden>From the comments PrusaSlicer writes into the file.</p>
          <div class="actions">
            <button type="button" class="primary" data-send>${icon("send")}Send to printer</button>
            ${opts.secondary || ""}
          </div>
        </aside>
      </div>`;
    const range = $(el, "input[type=range]"), out = $(el, "output");
    const setOut = (k, n) => { out.textContent = k + " of " + n; };
    let info = {};
    const view = window.pfView && window.pfView.mount($(el, ".viewer"), {
      url: libraryURL(path), cap: 200000, interactive: true, label: "3D view of " + baseName(path),
      onload: (vw) => {
        const n = vw.layers;
        range.max = n; range.value = n; range.disabled = false;
        setOut(n, n);
        if (vw.size && !info.size) {
          const p = $(el, "#pv-note");
          p.textContent += (p.textContent ? ", " : "") + vw.size.x.toFixed(0) + " × " + vw.size.y.toFixed(0) + " × " + vw.size.z.toFixed(1) + " mm";
        }
      },
    });
    range.addEventListener("input", () => {
      if (!view) return;
      view.setLayer(+range.value);
      setOut(range.value, range.max);
    });
    $(el, "[data-send]").addEventListener("click", () => PFStart.open({ file: path }));
    if (opts.secondary && opts.onSecondary) opts.onSecondary($(el, ".actions"), path);

    try {
      info = await getJSON("/api/files/info?name=" + encodeURIComponent(path));
      const html = rows(info);
      $(el, "#pv-rows").innerHTML = html;
      $(el, "#pv-from").hidden = !html;
      if (!opts.note) $(el, "#pv-note").textContent = (dirName(path) ? dirName(path) + ", " : "") + human(info.size);
    } catch (e) {
      if (!/offline/i.test(e.message)) toast("No file info: " + e.message, true);
    }
  }
  function $(root, sel) { return root.querySelector(sel); }
  return { render };
})();
