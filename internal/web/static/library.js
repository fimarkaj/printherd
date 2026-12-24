// The Library page: the library's G-code files as a table (GET
// /library), with print time and material read lazily from each file's
// PrusaSlicer comments (GET /api/files/info). A file opens in the same 3D
// preview as Upload. Deleting is admin-only: the buttons come from a
// template the server leaves out for guests (and refuses the request).
"use strict";
(() => {
  const { esc, icon, toast, getJSON, post, failText, baseName, libraryURL } = window.PF;
  const $ = (s) => document.querySelector(s);
  const adminTools = $("#admin-tools");
  // tool is the HTML of a delete button for the file name. The name is set as
  // an attribute value, so no name can become part of the page's HTML.
  function tool(n, name) {
    const src = adminTools && adminTools.content.querySelector(`[data-tool=${n}]`);
    if (!src) return "";
    const el = src.cloneNode(true);
    el.setAttribute("data-delete", name);
    if (el.hasAttribute("aria-label")) el.setAttribute("aria-label", "Delete " + name);
    return el.outerHTML;
  }

  let files = [];      // from /library
  let dir = "";        // "" or "alice/"
  const infos = new Map(); // path -> info object, or null when none
  let offline = false;

  async function load() {
    try {
      const lib = await getJSON("/library");
      offline = lib.offline;
      files = lib.files || [];
      $("#offline-banner").hidden = !lib.offline;
      const line = $("#space-line");
      line.hidden = !lib.space;
      $("#space").textContent = lib.space || "";
      $("#space-bar").style.transform = "scaleX(" + Math.min(1, (lib.usedPct || 0) / 100) + ")";
      $("#space-bar").style.transformOrigin = "left center";
    } catch (e) {
      toast("Cannot read the library: " + e.message, true);
    }
    render();
  }

  const secs = (f) => (infos.get(f.name) || {}).printTimeSeconds || 0;
  const MAX_ROWS = 200;

  function render() {
    const q = $("#q").value.toLowerCase(), sort = $("#sort").value;
    const crumbs = $("#crumbs");
    const parts = dir.split("/").filter(Boolean);
    crumbs.hidden = !dir;
    crumbs.innerHTML = dir ? `<button type="button" data-dir="">Library</button>` + parts.map((p, i) =>
      `${icon("chevron-right")}` + (i === parts.length - 1 ? `<span style="color:var(--text)">${esc(p)}</span>` : `<button type="button" data-dir="${esc(parts.slice(0, i + 1).join("/") + "/")}">${esc(p)}</button>`)).join("") : "";
    let list = files.filter((f) => (q ? f.name.toLowerCase().includes(q) : f.name.startsWith(dir) && !f.name.slice(dir.length).includes("/")));
    const folders = new Map();
    if (!q) {
      for (const f of files) {
        if (!f.name.startsWith(dir)) continue;
        const rest = f.name.slice(dir.length), i = rest.indexOf("/");
        if (i > 0) folders.set(rest.slice(0, i), (folders.get(rest.slice(0, i)) || 0) + 1);
      }
    }
    if (sort === "name") list.sort((a, b) => baseName(a.name).localeCompare(baseName(b.name)));
    if (sort === "time") list.sort((a, b) => secs(b) - secs(a));
    if (sort === "size") list.sort((a, b) => b.bytes - a.bytes);
    if (sort === "new") list.sort((a, b) => b.mtime - a.mtime);
    const shown = list.slice(0, MAX_ROWS);
    const folderRows = [...folders].sort((a, b) => a[0].localeCompare(b[0])).map(([d, n]) =>
      `<tr class="folder-row" data-dir="${esc(dir + d + "/")}"><td><span class="fcell"><span class="thumb ph">${icon("folder")}</span><span><span class="fname">${esc(d)}</span><span class="sub">${n} ${n === 1 ? "file" : "files"}</span></span></span></td><td class="hide-phone"></td><td class="hide-phone"></td><td class="hide-phone"></td><td class="hide-phone"></td><td class="acts">${icon("chevron-right")}</td></tr>`).join("");
    const fileRows = shown.map((f) => {
      const i = infos.get(f.name);
      const time = i && i.printTime ? i.printTime : "", mat = i && i.filamentType ? i.filamentType : "";
      return `<tr class="file-row" data-open="${esc(f.name)}"><td><span class="fcell"><span class="thumb ph">${icon("box")}</span><span style="min-width:0"><span class="fname" title="${esc(f.name)}">${esc(baseName(f.name))}</span>` +
        `${q && f.name.includes("/") ? `<span class="sub">${esc(f.name.slice(0, f.name.lastIndexOf("/")))}</span>` : ""}<span class="sub phone-only">${[time, mat, f.size].filter(Boolean).map(esc).join(", ")}</span></span></span></td>` +
        `<td class="hide-phone">${esc(time) || "—"}</td><td class="hide-phone">${esc(mat) || "—"}</td><td class="hide-phone">${esc(f.size)}</td><td class="hide-phone">${esc(f.modified)}</td>` +
        `<td class="acts"><button type="button" data-open="${esc(f.name)}">${icon("box")}3D</button> ${tool("delete-row", f.name)}</td></tr>`;
    }).join("");
    $("#rows").innerHTML = folderRows + fileRows ||
      `<tr><td colspan="6" class="empty-row">${offline ? "Library offline." : q ? "No file matches “" + esc(q) + "”." : "No files yet. Upload a .gcode file first."}</td></tr>`;
    fetchInfos(shown);
  }

  // Print time and material come from the file's own comments, a few at a
  // time, only for the rows on screen.
  let running = 0, gen = 0;
  function fetchInfos(list) {
    const myGen = ++gen;
    const todo = list.filter((f) => !infos.has(f.name));
    const pump = () => {
      while (running < 3 && todo.length && myGen === gen) {
        const f = todo.shift();
        infos.set(f.name, null);
        running++;
        getJSON("/api/files/info?name=" + encodeURIComponent(f.name)).then((i) => infos.set(f.name, i), () => {}).finally(() => {
          running--;
          if (!todo.length && running === 0) patch(); else pump();
        });
      }
    };
    pump();
  }
  let patchQueued = false;
  function patch() {
    if (patchQueued) return;
    patchQueued = true;
    requestAnimationFrame(() => { patchQueued = false; if (!$("#list-view").hidden) render(); });
  }

  document.addEventListener("click", async (e) => {
    const del = e.target.closest("[data-delete]");
    if (del) {
      e.stopPropagation();
      const name = del.dataset.delete;
      if (!confirm("Delete " + name + " from the library? This removes it for everyone.")) return;
      del.disabled = true;
      try {
        const res = await fetch(libraryURL(name), { method: "DELETE", credentials: "same-origin" });
        if (!res.ok) throw new Error(await failText(res));
        toast("Deleted " + name + ".");
        $("#preview-view").hidden = true;
        $("#list-view").hidden = false;
        await load();
      } catch (err) {
        toast(err.message, true);
        del.disabled = false;
      }
      return;
    }
    const d = e.target.closest("[data-dir]");
    if (d) { dir = d.dataset.dir; render(); return; }
    const o = e.target.closest("[data-open]");
    if (o) openPreview(o.dataset.open);
  });

  function openPreview(name) {
    $("#list-view").hidden = true;
    $("#preview-view").hidden = false;
    const del = tool("delete-file", name);
    PFPreview.render($("#preview"), name, { secondary: del });
    scrollTo(0, 0);
  }
  $("#back").addEventListener("click", () => { $("#preview-view").hidden = true; $("#list-view").hidden = false; });
  $("#q").addEventListener("input", render);
  $("#sort").addEventListener("change", render);
  load();
  const m = location.search.match(/open=([^&]+)/);
  if (m) load().then(() => openPreview(decodeURIComponent(m[1])));
})();
