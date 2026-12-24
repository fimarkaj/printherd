// The start flow, shared by the dashboard, Upload and Library.
//   PFStart.open({ ids })        a printer is chosen: pick a file, then bed clear?
//   PFStart.open({ file })       a file is chosen: pick free printers, then bed clear?
//   PFStart.open({ ids, file, fromCard: true })
//                                both known ("Ready to start", Print again): bed clear?
//                                fromCard: the file is the one named on the printer's
//                                card, which for a linked Pi is in that Pi's library
// Every start goes through the server's bed-clear question: /start/prepare
// asks it and issues a one-time token, and only "Yes, start" spends it
// (POST /start). Nothing here starts a print any other way.
// Fires a "pf:started" event with the server's answer when it is done.
"use strict";
window.PFStart = (() => {
  const { esc, icon, toast, post, getJSON, baseName, dirName } = window.PF;
  const dlg = document.getElementById("start-dialog");
  if (!dlg) return { open() {} };
  const $ = (s) => dlg.querySelector(s);
  const next = $("#start-next");
  let st = { ids: [], file: "", flow: [], step: "", token: "" };
  let files = [];
  let printers = [];

  const nameOf = (id) => (printers.find((p) => p.id === id) || {}).name || id;

  async function loadPrinters() {
    try {
      printers = window.PFlive ? window.PFlive() : await getJSON("/api/printers");
    } catch (e) {
      printers = [];
      toast("Cannot read the printers: " + e.message, true);
    }
  }

  function show(step) {
    st.step = step;
    for (const s of dlg.querySelectorAll("[data-step]")) s.hidden = s.dataset.step !== step;
    const order = st.flow;
    const dots = $(".steps-dots");
    dots.innerHTML = order.map((s) => `<span class="${order.indexOf(s) <= order.indexOf(step) ? "on" : ""}"></span>`).join("");
    dots.hidden = order.length < 2;
    $("#start-back").hidden = order.indexOf(step) <= 0;
    const close = $("[data-close]");
    if (step === "confirm") {
      next.textContent = "Yes, start";
      next.disabled = !st.token;
      close.textContent = "No, not yet";
      close.focus();
    } else {
      next.textContent = "Next";
      close.textContent = "Cancel";
      next.disabled = step === "file" ? !st.file : !st.ids.length;
    }
  }

  function renderFiles() {
    const q = $("#start-search").value.toLowerCase();
    const list = files.filter((f) => f.name.toLowerCase().includes(q));
    $("#start-files").innerHTML = list.map((f) => {
      const dir = dirName(f.name);
      return `<label><input type="radio" name="sf" value="${esc(f.name)}"${st.file === f.name ? " checked" : ""}>` +
        `<span class="thumb ph">${icon("box")}</span>` +
        `<span style="min-width:0"><span class="t" style="display:block">${esc(baseName(f.name))}</span>` +
        `<span class="m">${dir ? esc(dir) + ", " : ""}${esc(f.modified)}</span></span><span class="m">${esc(f.size)}</span></label>`;
    }).join("") || `<p class="faint" style="padding:12px">${files.length ? "No file matches." : ""}</p>`;
    $("#start-nofiles").hidden = files.length > 0;
  }

  function renderPrinters() {
    const free = printers.filter((p) => p.canStart);
    $("#start-none").hidden = free.length > 0;
    $("#start-file-1").textContent = st.file;
    $("#start-printers").innerHTML = free.map((p) =>
      `<label><input type="checkbox" value="${esc(p.id)}"${st.ids.includes(p.id) ? " checked" : ""} aria-label="Printer ${esc(p.name)}">` +
      `<img src="/static/img/idle.webp" alt="" width="54" height="72"><span class="n">${esc(p.name)}</span>` +
      `${p.pi ? `<span class="faint" style="font-size:12px">${esc(p.pi)}</span>` : ""}</label>`).join("");
  }

  // ask sends /start/prepare and shows the server's bed-clear question.
  async function ask() {
    next.disabled = true;
    let q;
    try {
      const body = new URLSearchParams();
      body.set("file", st.file);
      if (st.fromCard) body.set("from", "card");
      for (const id of st.ids) body.append("printer", id);
      q = await (await post("/start/prepare", body)).json();
    } catch (e) {
      toast(e.message, true);
      close();
      return;
    }
    st.token = q.token;
    $("#start-question").textContent = q.question;
    const warn = $("#start-warning");
    warn.textContent = q.warning || "";
    warn.hidden = !q.warning;
    $("#start-file-name").textContent = q.file;
    show("confirm");
  }

  dlg.addEventListener("change", (e) => {
    if (e.target.name === "sf") st.file = e.target.value;
    if (e.target.closest("#start-printers")) st.ids = [...dlg.querySelectorAll("#start-printers input:checked")].map((i) => i.value);
    show(st.step);
  });
  $("#start-search").addEventListener("input", renderFiles);
  $("#start-back").addEventListener("click", () => {
    st.token = "";
    show(st.flow[st.flow.indexOf(st.step) - 1]);
  });

  next.addEventListener("click", async () => {
    if (st.step === "confirm") {
      const tok = st.token;
      if (!tok) return;
      st.token = "";
      next.disabled = true;
      try {
        const res = await fetch("/start", { method: "POST", credentials: "same-origin", body: new URLSearchParams({ token: tok }) });
        const isJSON = (res.headers.get("Content-Type") || "").startsWith("application/json");
        if (!isJSON) throw new Error(await window.PF.failText(res));
        const r = await res.json();
        const parts = [];
        if (r.started.length) parts.push("Started " + baseName(st.file) + " on printer " + r.started.join(", ") + ".");
        for (const f of r.failed) parts.push(f.error);
        toast(parts.join(" "), r.failed.length > 0);
        document.dispatchEvent(new CustomEvent("pf:started", { detail: r }));
      } catch (e) {
        toast(e.message, true);
      } finally {
        close();
      }
      return;
    }
    const i = st.flow.indexOf(st.step);
    if (st.flow[i + 1] === "confirm") ask(); else show(st.flow[i + 1]);
  });
  dlg.addEventListener("click", (e) => { if (e.target.closest("[data-close]") || e.target === dlg) close(); });
  dlg.addEventListener("close", () => { st.token = ""; });
  function close() { st.token = ""; if (dlg.open) dlg.close(); }

  async function open({ ids, file, fromCard } = {}) {
    st = { ids: ids || [], file: file || "", fromCard: !!fromCard, token: "", step: "", flow: [] };
    st.flow = ids && file ? ["confirm"] : ids ? ["file", "confirm"] : ["printers", "confirm"];
    await loadPrinters();
    $("#start-on").textContent = st.ids.map(nameOf).join(", ");
    $("#start-search").value = "";
    if (st.flow[0] === "file") {
      try {
        const lib = await getJSON("/library");
        if (lib.offline) {
          toast(lib.offlineText + " No file can be printed.", true);
          return;
        }
        files = lib.files;
      } catch (e) {
        toast("Cannot read the library: " + e.message, true);
        return;
      }
      renderFiles();
    }
    if (st.flow[0] === "printers") renderPrinters();
    if (!dlg.open) dlg.showModal();
    if (st.flow[0] === "confirm") { show("confirm"); ask(); return; }
    show(st.flow[0]);
    const first = $("input:checked") || $("[data-step]:not([hidden]) input");
    if (first) first.focus();
  }
  return { open };
})();
