// printherd dashboard: live printer cards, the filter row, the detail panel
// and the start flow's entry points. Plain JS, no framework. The server
// formats every value (cardView in dashboard.go); this file only places
// text, toggles elements and moves cards.
"use strict";

(function () {
  const { esc, icon, toast, post, getJSON, baseName, duration } = window.PF;
  const $ = (sel, root) => (root || document).querySelector(sel);
  const $$ = (sel, root) => Array.from((root || document).querySelectorAll(sel));
  const reduced = () => window.PF.reduced();

  // ---- alerts --------------------------------------------------------------
  // A card's alert number is new each time one fires. Numbers already on the
  // page when it loads are old news: no sound, no notification.
  const seenAlerts = new Set();
  const NOTIFY_ASKED = "printherd.notifyAsked";
  let audio = null;

  function storageGet(k) { try { return localStorage.getItem(k); } catch (e) { return null; } }
  function storageSet(k, v) { try { localStorage.setItem(k, v); } catch (e) { /* private mode */ } }

  const alertsBtn = $("#enable-alerts");
  function updateAlertsButton() {
    alertsBtn.hidden = !("Notification" in window) || Notification.permission !== "default";
  }
  function askNotifications() {
    if (!("Notification" in window) || Notification.permission !== "default") return;
    storageSet(NOTIFY_ASKED, "1");
    Promise.resolve(Notification.requestPermission()).then(updateAlertsButton, updateAlertsButton);
  }
  function unlockAudio() {
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return;
    if (!audio) audio = new AC();
    if (audio.state === "suspended") audio.resume();
  }
  document.addEventListener("click", () => {
    unlockAudio();
    if (!storageGet(NOTIFY_ASKED)) askNotifications();
  }, { capture: true });
  alertsBtn.addEventListener("click", askNotifications);
  updateAlertsButton();

  // A short generated chime: rising for a finished print, a low double
  // buzz for anything that went wrong. No audio files.
  function chime(good) {
    if (!audio || audio.state !== "running") return;
    const notes = good ? [[660, 0], [880, 0.16]] : [[330, 0], [330, 0.26]];
    const t0 = audio.currentTime;
    for (const [freq, at] of notes) {
      const osc = audio.createOscillator();
      const gain = audio.createGain();
      osc.type = good ? "sine" : "square";
      osc.frequency.value = freq;
      gain.gain.setValueAtTime(0.0001, t0 + at);
      gain.gain.exponentialRampToValueAtTime(good ? 0.3 : 0.12, t0 + at + 0.02);
      gain.gain.exponentialRampToValueAtTime(0.0001, t0 + at + 0.22);
      osc.connect(gain).connect(audio.destination);
      osc.start(t0 + at);
      osc.stop(t0 + at + 0.25);
    }
  }
  function fireAlert(v) {
    chime(v.alert === "finished");
    if ("Notification" in window && Notification.permission === "granted") {
      try {
        new Notification("printherd: " + v.name, {
          body: v.alertText, tag: "printherd-" + v.id + "-" + v.alertId,
          requireInteraction: v.alert === "needs_attention",
        });
      } catch (e) { /* some mobile browsers only notify from a service worker */ }
    }
  }

  // ---- cards -----------------------------------------------------------------
  const cards = new Map(); // id -> latest card view
  const list = $("#cards");
  let filter = "all";

  for (const el of $$(".card", list)) {
    const n = Number(el.dataset.alertId);
    if (n) seenAlerts.add(n);
  }
  window.PFlive = () => $$(".card", list).map((el) => cards.get(el.dataset.id)).filter(Boolean);

  const natural = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

  function newCard(v) {
    const el = $("#card-template").content.firstElementChild.cloneNode(true);
    el.id = "card-" + v.id;
    el.dataset.id = v.id;
    const none = $("#no-printers");
    if (none) none.remove();
    const after = $$(".card", list).find((c) => {
      const cv = cards.get(c.dataset.id);
      return cv && natural.compare(cv.name, v.name) > 0;
    });
    list.insertBefore(el, after || null);
    return el;
  }

  // setArt swaps the printer picture with a cross-fade.
  function setArt(el, v) {
    const pic = $(".pic", el);
    pic.classList.toggle("dim", !!v.dim);
    const bi = $(".badge-icon", pic);
    bi.hidden = !v.badge;
    if (v.badge) $("use", bi).setAttribute("href", "/static/icons.svg#" + v.badge);
    const src = "/static/img/" + (v.pic || "idle") + ".webp";
    const cur = $("img.on", pic);
    if (cur.getAttribute("src") === src) return;
    if (!el.dataset.drawn) { cur.src = src; return; }
    const img = new Image(240, 320);
    img.alt = "";
    img.src = src;
    pic.insertBefore(img, cur.nextSibling);
    const go = () => requestAnimationFrame(() => {
      img.classList.add("on");
      cur.classList.remove("on");
      setTimeout(() => cur.remove(), 280);
    });
    img.decode().then(go, go);
  }

  function applyCard(v) {
    const prev = cards.get(v.id);
    cards.set(v.id, v);
    let el = document.getElementById("card-" + v.id);
    if (!el) el = newCard(v);
    const keep = ["flip", "show-model"].filter((c) => el.classList.contains(c));
    el.className = "card state-" + v.state + (v.alert ? " alert alert-" + v.alert : "") + (v.model ? " has-model" : "") +
      ([...v.name].length > 6 ? " long-name" : "") +
      (keep.length ? " " + keep.join(" ") : "");
    el.dataset.alertId = v.alertId;
    for (const f of $$("[data-f]", el)) {
      const key = f.dataset.f;
      if (key in v) f.textContent = v[key];
    }
    $("[data-show=pi]", el).hidden = !v.pi;
    $("[data-show=clash]", el).hidden = !v.clash;
    $$("[data-show=job]", el).forEach((n) => { n.hidden = !v.hasJob; });
    $("[data-show=free]", el).hidden = !v.free;
    $("[data-show=doneAt]", el).hidden = !v.doneAt || v.alert === "finished";
    $("[data-show=note]", el).hidden = !v.note;
    $("[data-show=hint]", el).hidden = !v.hint;
    $("[data-show=file]", el).hidden = !v.hasJob || !!v.note;
    $(".card-file", el).title = v.file;
    $(".progress .bar", el).style.transform = "scaleX(" + v.percent / 100 + ")";
    $(".progress", el).setAttribute("aria-valuenow", v.percent);
    const pick = $("[data-pick]", el);
    pick.disabled = !v.canStart;
    if (!v.canStart) pick.checked = false;
    pick.setAttribute("aria-label", "Select printer " + v.name);
    el.setAttribute("aria-label", "Printer " + v.name + ", " + v.stateLabel + (v.hasJob ? ", " + v.pct : ""));
    setArt(el, v);
    el.dataset.drawn = "1";

    // The model of the job: a new job drops the old one; progress moves it.
    if (!v.model) {
      el.classList.remove("show-model");
      destroyModel(el);
    } else if (el._view && el._url !== v.gcodeUrl) {
      destroyModel(el);
    } else if (el._view) {
      el._acked = v.acked;
      if (modelShowing(el)) el._view.setAcked(v.acked);
    }

    if (v.alert && v.alertId && !seenAlerts.has(v.alertId)) {
      seenAlerts.add(v.alertId);
      fireAlert(v);
    }
    if (panelId === v.id) updatePanel(v, prev);
  }

  // ---- model on the card: hover on a computer, a slow swap on phones --------
  // The G-code is fetched and parsed only the first time a card shows it.
  const modelShowing = (el) => el.classList.contains("show-model") || el.matches(":hover");
  function destroyModel(el) {
    if (el._view) { el._view.destroy(); el._view = null; el._url = ""; }
  }
  function viewFor(el) {
    const v = cards.get(el.dataset.id);
    if (!window.pfView || !v || !v.gcodeUrl) return null;
    if (!el._view) {
      el._url = v.gcodeUrl;
      el._acked = v.acked;
      el._view = window.pfView.mount($(".model", el), { url: v.gcodeUrl, cap: 40000, acked: v.acked, label: "Model of " + v.file });
    } else if (el._acked !== undefined) {
      el._view.setAcked(el._acked);
    }
    return el._view;
  }
  list.addEventListener("pointerover", (e) => {
    const el = e.target.closest(".card.has-model");
    if (!el || e.pointerType !== "mouse" || el.contains(e.relatedTarget)) return;
    const vw = viewFor(el);
    if (vw && !reduced()) vw.spin(true);
  });
  list.addEventListener("pointerout", (e) => {
    const el = e.target.closest(".card.has-model");
    if (!el || el.contains(e.relatedTarget)) return;
    if (el._view) el._view.spin(false);
  });
  if (matchMedia("(hover: none)").matches && !reduced()) {
    setInterval(() => {
      if (document.hidden) return;
      for (const el of $$(".card.has-model", list)) {
        if (el.hidden) continue;
        el.classList.toggle("show-model");
        if (el.classList.contains("show-model")) viewFor(el);
      }
    }, 5000);
  }

  // ---- order, filter and FLIP -------------------------------------------------
  // Free printers first, then the rest; each group keeps the server's order.
  // A card that changes place slides there (transform only).
  let order = [];
  function arrange() {
    const els = $$(".card", list);
    const known = els.filter((e) => cards.has(e.dataset.id));
    const before = new Map(known.map((e) => [e, e.getBoundingClientRect()]));
    // the server's order is the page's order at load; later cards were put in by name
    if (!order.length) order = known.map((e) => e.dataset.id);
    for (const e of known) if (!order.includes(e.dataset.id)) order.push(e.dataset.id);
    const byId = new Map(known.map((e) => [e.dataset.id, e]));
    const seq = order.map((id) => byId.get(id)).filter(Boolean);
    const sorted = [...seq.filter((e) => cards.get(e.dataset.id).free), ...seq.filter((e) => !cards.get(e.dataset.id).free)];
    for (const e of sorted) e.hidden = filter !== "all" && cards.get(e.dataset.id).group !== filter;
    const changed = sorted.some((e, i) => $$(".card", list)[i] !== e);
    if (changed) sorted.forEach((e) => list.append(e));
    let empty = $(".empty", list);
    if (sorted.length && !sorted.some((e) => !e.hidden)) {
      if (!empty) { empty = document.createElement("p"); empty.className = "empty"; list.append(empty); }
      empty.textContent = filter === "free" ? "No printer is free right now." : "Nothing here right now.";
    } else if (empty && empty.id !== "no-printers") empty.remove();
    renderFilter();
    updateSelected();
    if (!changed || reduced()) return;
    for (const e of sorted) {
      const a = before.get(e), b = e.getBoundingClientRect();
      if (!a || !a.width || !b.width) continue;
      const dx = a.left - b.left, dy = a.top - b.top;
      if (!dx && !dy) continue;
      e.classList.remove("flip");
      e.style.transform = `translate(${dx}px, ${dy}px)`;
      requestAnimationFrame(() => requestAnimationFrame(() => {
        e.classList.add("flip");
        e.style.transform = "";
        e.addEventListener("transitionend", () => e.classList.remove("flip"), { once: true });
      }));
    }
  }
  let arrangeQueued = false;
  function arrangeSoon() {
    if (arrangeQueued) return;
    arrangeQueued = true;
    queueMicrotask(() => { arrangeQueued = false; arrange(); });
  }

  function renderFilter() {
    const all = [...cards.values()];
    const n = (g) => all.filter((v) => v.group === g).length;
    const opts = [["all", "All", all.length], ["free", "Free", n("free")], ["printing", "Printing", n("printing")], ["needs", "Needs you", n("needs")], ["offline", "Offline", n("offline")]];
    $("#filter").innerHTML = opts.map(([k, l, c]) => `<button type="button" data-filter="${k}" aria-pressed="${filter === k}">${l} <span class="n">${c}</span></button>`).join("");
  }
  $("#filter").addEventListener("click", (e) => {
    const b = e.target.closest("[data-filter]");
    if (b) { filter = b.dataset.filter; arrange(); }
  });

  // ---- multi-start ------------------------------------------------------------
  const selectedIDs = () => $$(".card [data-pick]:checked", list).map((c) => c.closest(".card").dataset.id);
  function updateSelected() {
    const ids = selectedIDs(), btn = $("#primary-action");
    $("span", btn).textContent = ids.length ? "Start on " + ids.length + " selected" : "Upload a file";
    $("use", btn).setAttribute("href", "/static/icons.svg#" + (ids.length ? "play" : "upload"));
  }
  $("#primary-action").addEventListener("click", (e) => {
    const ids = selectedIDs();
    if (ids.length) { e.preventDefault(); PFStart.open({ ids }); }
  });
  list.addEventListener("change", (e) => { if (e.target.matches("[data-pick]")) updateSelected(); });

  // ---- card taps ---------------------------------------------------------------
  list.addEventListener("click", (e) => {
    if (e.target.closest(".pick")) return;
    const el = e.target.closest(".card");
    if (el) openCard(el.dataset.id);
  });
  list.addEventListener("keydown", (e) => {
    if ((e.key === "Enter" || e.key === " ") && e.target.matches(".card")) { e.preventDefault(); openCard(e.target.dataset.id); }
  });
  function openCard(id) {
    const v = cards.get(id);
    if (!v) return;
    if (v.free && v.canStart) PFStart.open(v.ready ? { ids: [id], file: v.ready, fromCard: true } : { ids: [id] });
    else openPanel(id);
  }

  // ---- detail panel ---------------------------------------------------------------
  const panel = $("#panel");
  // The admin-only buttons come from the page itself: the server leaves
  // this template out for guests (and refuses the requests anyway).
  const adminTools = $("#admin-tools");
  function tool(name, confirmText) {
    const src = adminTools && adminTools.content.querySelector(`[data-tool=${name}]`);
    if (!src) return "";
    const el = src.cloneNode(true);
    if (confirmText !== undefined) el.setAttribute("data-confirm", confirmText);
    return el.outerHTML;
  }
  let panelId = null, panelSigNow = "", pview = null, panelTab = "now";
  const pillStyle = {
    printing: "--p-bg:var(--busy-bg);--p-fg:var(--busy-fg);--c:var(--busy)",
    free: "--p-bg:var(--free-bg);--p-fg:var(--free-fg);--c:var(--free)",
    offline: "--p-bg:var(--off-bg);--p-fg:var(--off-fg);--c:var(--off)",
    act: "--p-bg:var(--act-bg);--p-fg:var(--act-fg);--c:var(--act)",
    fail: "--p-bg:var(--fail-bg);--p-fg:var(--fail-fg);--c:var(--fail)",
    done: "--p-bg:var(--done-bg);--p-fg:var(--done-fg);--c:var(--done)",
    hold: "--p-bg:var(--hold-bg);--p-fg:var(--hold-fg);--c:var(--hold)",
  };
  function pillFor(v) {
    if (v.group === "free") return pillStyle.free;
    if (v.group === "printing") return pillStyle.printing;
    if (v.group === "offline") return pillStyle.offline;
    if (v.state === "error" || v.alert === "interrupted" || v.alert === "failed" || v.state === "connection_lost") return pillStyle.fail;
    if (v.alert === "finished") return pillStyle.done;
    if (v.state === "paused") return pillStyle.hold;
    return pillStyle.act;
  }
  // value is always text: on a linked Pi's card it comes from another computer.
  const stat = (label, value, cls = "", key = "") => `<div class="${cls}"><dt>${label}</dt><dd${key ? ` data-pf="${key}"` : ""}>${esc(value)}</dd></div>`;
  const viewerBlock = () => `<div class="viewer"><span class="hint">Drag to turn, pinch to zoom</span><span class="legend"><span><i></i>Printed</span><span><i class="g"></i>Still to print</span></span></div>`;
  const btn = (action, label, ic, cls = "") => `<button type="button"${cls ? ` class="${cls}"` : ""} data-action="${action}">${ic ? icon(ic) : ""}${label}</button>`;

  // panelSig changes when the panel has to be built again; anything else
  // is a number moving and is placed in the existing panel.
  function panelSig(v) {
    return [v.state, v.alert, v.alertId, v.file, v.gcodeUrl, v.canPause, v.canResume, v.canCancel, v.canClear, v.canRestart, v.canSpeed, v.canIdentify, v.attention, v.lastError, v.cause, v.cancelling, v.sdPrinting, v.sdHeld].join("|");
  }

  function openPanel(id, tab) {
    panelId = id;
    const v = cards.get(id);
    $("#panel-title").textContent = "Printer " + v.name;
    renderPanel(v);
    setTab(tab || "now");
    renderHistory(v);
    if (!panel.open) panel.showModal();
    $("#panel-title").focus();
  }

  function renderPanel(v) {
    panelSigNow = panelSig(v);
    const pill = $("#panel-state");
    pill.className = "pill";
    pill.style.cssText = pillFor(v);
    $("span:last-child", pill).textContent = v.stateLabel;
    if (pview) { pview.destroy(); pview = null; }
    let body = "", foot = "";
    const jobStats = `<dl class="stats">${stat("Progress", v.pct, "lead", "pct")}${stat("Done at", v.doneAt || "—", "lead", "doneAt")}${stat("Time left", v.timeLeft, "", "timeLeft")}` +
      `${stat("Layer", "—", "", "layer")}${stat("Nozzle", v.nozzle, "", "nozzle")}${stat("Bed", v.bed, "", "bed")}${stat("File", v.file, "wide")}</dl>`;
    const speed = v.canSpeed ? `<div class="row" style="display:flex;align-items:center;justify-content:space-between;gap:12px"><span class="muted" data-pf="speed">${esc(v.speed)}</span><span class="speed">` +
      `<button type="button" data-action="speed" data-change="down" aria-label="Slower by 10%">${icon("minus")}</button>` +
      `<button type="button" data-action="speed" data-change="reset" aria-label="Back to 100% speed">100%</button>` +
      `<button type="button" data-action="speed" data-change="up" aria-label="Faster by 10%">${icon("plus")}</button></span></div>` : "";
    const cancel = v.canCancel ? `<span class="spacer"></span>${btn("cancel", "Cancel print", "square", "danger")}` : "";
    const wantView = !!v.gcodeUrl;
    const admin = !!adminTools;
    const tools = [];
    if (v.canClear) tools.push(tool("clear-error"));
    if (v.canRestart) tools.push(tool("restart", v.restartConfirm));
    switch (true) {
      case v.cancelling:
        body = `<div class="callout act">${icon("alert")}<span><b>Cancelling</b>${v.attention ? "First: " + esc(v.attention) + " " : ""}The printer must finish its current command first. During a heat-up this can take minutes, and the heaters stay on until then. To stop it now, use the printer's power switch.</span></div>` + jobStats;
        break;
      case v.state === "printing" || v.state === "pausing":
        body = (wantView ? viewerBlock() : "") + jobStats + speed;
        foot = (v.canPause ? btn("pause", "Pause", "pause") : "") + cancel;
        break;
      case v.state === "sd_printing":
        body = `<div class="callout off">${icon("info")}<span><b>Printing from the printer's own SD card</b>The dashboard can only show progress. Use the printer's knob to pause or stop it.</span></div>` +
          `<dl class="stats">${stat("Progress", v.pct, "lead", "pct")}${stat("Nozzle", v.nozzle, "", "nozzle")}${stat("Bed", v.bed, "", "bed")}</dl>`;
        break;
      case v.state === "paused" || v.state === "needs_attention":
        body = `<div class="callout ${v.state === "paused" ? "off" : "act"}">${icon(v.state === "paused" ? "pause" : "alert")}<span><b>${v.state === "paused" ? "Paused" : "Someone is needed at the printer"}</b>${esc(v.attention || "")}${v.state === "needs_attention" ? " Then press the knob on the printer; it carries on by itself." : ""}</span></div>` +
          (wantView ? viewerBlock() : "") + jobStats + speed;
        foot = (v.canResume ? btn("resume", "Resume", "play", "primary") : "") + cancel;
        break;
      case v.alert === "finished":
        body = `<div class="callout done">${icon("check")}<span><b>Finished${v.file && v.file !== "–" ? ": " + esc(baseName(v.file)) : ""}</b>Take the part off the bed, then press Part removed. The printer is free again after that.</span></div>`;
        foot = btn("dismiss", "Part removed", "check", "primary") + `<span class="spacer"></span>` +
          (v.file && v.file !== "–" ? `<button type="button" data-print-again>${icon("refresh")}Print again</button>` : "");
        break;
      case v.state === "error":
        body = `<div class="callout fail">${icon("alert")}<span><b>${esc(v.lastError || "Error")}</b>${esc(v.why)}<ol>${v.steps.split("\n").map((s) => `<li>${esc(s)}</li>`).join("")}${v.clearStep ? `<li>${admin ? "Press Clear error here." : "Ask the farm admin to clear the error."}</li>` : ""}</ol></span></div>` +
          `<dl class="stats">${stat("Nozzle", v.nozzle, "", "nozzle")}${stat("Bed", v.bed, "", "bed")}</dl>`;
        foot = tools.join("");
        break;
      case v.state === "connection_lost" && v.sdHeld:
        // Clear error and Restart reopen the port, which resets the printer.
        body = `<div class="callout fail">${icon("unplug")}<span><b>The connection was lost during an SD card print</b>The printer may still be printing. Do not press Clear error or Restart while it is printing: that ends the print.<ol><li>Look at the printer. Wait until it has finished.</li><li>Check the USB cable between the printer and the Pi.</li><li>${admin ? "Then press Clear error here." : "Then ask the farm admin to clear the error."}</li></ol></span></div>`;
        foot = tools.join("");
        break;
      case v.state === "connection_lost":
        body = `<div class="callout fail">${icon("unplug")}<span><b>The printer stopped answering</b>${esc(v.alertText || "")}<ol><li>Check the USB cable between the printer and the Pi.</li><li>Check that the printer is switched on.</li><li>${admin ? "Press Clear error, then start the print again." : "Ask the farm admin to clear the error, then start the print again."}</li></ol></span></div>` +
          `<dl class="stats">${stat("Progress when lost", v.pct, "", "pct")}${stat("File", v.file, "wide")}</dl>`;
        foot = tools.join("");
        break;
      case v.state === "offline":
        body = `<div class="callout off">${icon("server-off")}<span><b>${esc(v.pi || "The linked Pi")} isn't answering</b>Its printers keep printing on their own. This is the last thing it reported.<ol><li>Check that ${esc(v.pi || "it")} has power and its network cable.</li></ol></span></div>`;
        foot = admin ? `<a class="btn" href="/settings#linked">${icon("link")}Linked Pis</a>` : "";
        break;
      default:
        body = `<div class="callout off">${icon("info")}<span><b>${esc(v.stateLabel)}</b>${esc(v.note || "")}</span></div>`;
        if (v.alert && v.alertText) body = `<div class="callout fail">${icon("alert")}<span><b>${esc(v.stateLabel)}</b>${esc(v.alertText)}</span></div>`;
        foot = (v.alert ? btn("dismiss", "Dismiss", "check") : "") + (tools.length ? `<span class="spacer"></span>` + tools.join("") : "");
    }
    if (admin) {
      const extra = [];
      if (v.canIdentify) extra.push(tool("identify"));
      extra.push(tool("name"));
      foot += `<span class="spacer"></span>` + extra.join("");
    }
    $("#panel-now").innerHTML = body;
    $("#panel-foot").innerHTML = foot;
    const vh = $("#panel-now .viewer");
    if (vh && wantView && window.pfView) {
      pview = window.pfView.mount(vh, {
        url: v.gcodeUrl, cap: 150000, interactive: true, acked: v.acked, label: "3D view of " + v.file,
        onload: (vw) => { fillLayer(v.id, vw); },
      });
    }
    applyTab();
  }

  function fillLayer(id, vw) {
    if (panelId !== id) return;
    const v = cards.get(id), el = $("[data-pf=layer]", panel);
    if (!el || !v) return;
    el.textContent = "layer " + (vw.layerAt(v.acked) || 1) + " of " + vw.layers;
  }

  // updatePanel keeps the open panel current: rebuilt when something
  // structural changed, otherwise the numbers move.
  function updatePanel(v) {
    if (!panel.open) return;
    if (panelSig(v) !== panelSigNow) {
      $("#panel-title").textContent = "Printer " + v.name;
      renderPanel(v);
      return;
    }
    for (const [k, val] of Object.entries({ pct: v.pct, doneAt: v.doneAt || "—", timeLeft: v.timeLeft, nozzle: v.nozzle, bed: v.bed, speed: v.speed })) {
      const el = $(`[data-pf=${k}]`, panel);
      if (el) el.textContent = val;
    }
    if (pview) { pview.setAcked(v.acked); fillLayer(v.id, pview); }
  }

  const OUTCOME = { finished: "Finished", cancelled: "Cancelled", failed: "Failed", interrupted: "Interrupted" };
  const when = (iso) => new Date(iso).toLocaleString([], { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  async function renderHistory(v) {
    const box = $("#panel-history");
    box.innerHTML = `<p class="muted">Loading…</p>`;
    try {
      const r = await getJSON("/api/history?limit=8&printer=" + encodeURIComponent(v.id));
      if (panelId !== v.id) return;
      box.innerHTML = r.records.length ? `<ul class="hist">${r.records.map((h) => {
        const took = duration((new Date(h.ended) - new Date(h.started)) / 1000);
        const src = h.source === "browser" ? "monitor" : h.source === "sd" ? "file" : "layers";
        return `<li><span class="thumb ph">${icon("box")}</span><span style="min-width:0"><span class="t" style="display:block">${esc(h.file ? baseName(h.file) : "SD card print")}</span>` +
          `<span class="m"><span>${esc(when(h.started))}</span><span>${took}</span><span class="src">${icon(src)}${h.source === "browser" ? "Browser" : h.source === "sd" ? "SD card" : "PrusaSlicer"}</span></span></span>` +
          `<span class="pill o-${esc(h.outcome)}"><span class="dot"></span>${esc(OUTCOME[h.outcome] || h.outcome)}</span></li>`;
      }).join("")}</ul><a class="btn ghost-btn hist-more" href="/history?printer=${encodeURIComponent(v.id)}">All history for printer ${esc(v.name)}</a>`
        : `<p class="muted">No prints yet on this printer.</p>`;
    } catch (e) {
      box.innerHTML = `<p class="muted">Cannot read the history: ${esc(e.message)}</p>`;
    }
  }

  function setTab(t) { panelTab = t; applyTab(); }
  function applyTab() {
    $$("#panel [data-tab]").forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.tab === panelTab)));
    $("#panel-now").hidden = panelTab !== "now";
    $("#panel-history").hidden = panelTab !== "history";
    $("#panel-foot").hidden = panelTab !== "now" || !$("#panel-foot").innerHTML;
    if (panelTab === "now" && pview) pview.redraw();
  }

  panel.addEventListener("click", async (e) => {
    if (e.target === panel || e.target.closest("[data-close-panel]")) return closePanel();
    const tab = e.target.closest("[data-tab]");
    if (tab) return setTab(tab.dataset.tab);
    const v = cards.get(panelId);
    if (!v) return;
    if (e.target.closest("[data-print-again]")) {
      closePanel();
      // The card keeps saying "Finished" until the new print starts: after
      // "No, not yet" the part is still on the bed.
      PFStart.open({ ids: [v.id], file: v.file, fromCard: true });
      return;
    }
    const b = e.target.closest("button[data-action]");
    if (!b) return;
    const action = b.dataset.action;
    let body;
    if (action === "cancel") {
      const file = v.file && v.file !== "–" ? " (" + v.file + ")" : "";
      if (!confirm("Cancel the print on " + v.name + file + "?\n\nThe print stops for good: heaters off, nozzle lifted 10 mm. It cannot be resumed.\n\nDuring a heat-up this can take minutes, and the heaters stay on until then.")) return;
    }
    if (action === "restart" && !confirm(b.dataset.confirm)) return;
    if (action === "speed") body = new URLSearchParams({ change: b.dataset.change });
    b.disabled = true;
    try {
      await post("/printers/" + encodeURIComponent(v.id) + "/" + action, body);
      if (action === "identify") toast(v.name + " shows its name on its screen" + (v.canPause ? "." : " and beeps."));
      if (action === "dismiss" || action === "clear-error") closePanel();
    } catch (err) {
      toast(err.message, true);
    } finally {
      b.disabled = false;
    }
  });
  panel.addEventListener("cancel", (e) => { e.preventDefault(); closePanel(); });
  function closePanel() {
    const done = () => {
      panel.classList.remove("closing");
      panel.close();
      panelId = null;
      if (pview) { pview.destroy(); pview = null; }
    };
    if (reduced()) return done();
    panel.classList.add("closing");
    setTimeout(done, 190);
  }

  // ---- library events (the offline banners) ------------------------------------
  function renderLibrary(lib) {
    $("#offline-banner").hidden = !lib.offline;
    $("#settings-banner").hidden = !lib.settingsMissing;
    $("#disk-banner").hidden = !lib.warn;
    $("#disk-banner span:last-child").textContent = "Disk is " + lib.usedPct + "% full: delete old files.";
  }

  // ---- live updates ---------------------------------------------------------------
  const live = $("#live"), liveText = $("#live-text");
  function connect() {
    const es = new EventSource("/events");
    es.onopen = () => { liveText.textContent = "Live updates on"; live.classList.remove("off"); };
    es.onerror = () => {
      liveText.textContent = "Reconnecting…";
      live.classList.add("off");
      // EventSource retries by itself unless the server refused outright
      // (for example a login that expired); then reload to reach /login.
      if (es.readyState === EventSource.CLOSED) setTimeout(() => location.reload(), 5000);
    };
    es.addEventListener("printer", (ev) => { applyCard(JSON.parse(ev.data)); arrangeSoon(); });
    es.addEventListener("library", (ev) => renderLibrary(JSON.parse(ev.data)));
  }
  connect();
})();
