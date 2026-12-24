// Settings (admin only: the server leaves this script out for guests):
// the questions before a risky change, the Identify grid, and showing /
// copying the API key.
"use strict";
(() => {
  const { esc, toast, post, getJSON } = window.PF;
  const $ = (s) => document.querySelector(s);

  document.addEventListener("submit", (e) => {
    const q = e.target.dataset.confirm;
    if (q && !confirm(q)) e.preventDefault();
  });

  // The clipboard API needs HTTPS or localhost. On the Pi's plain address
  // the old way, copying a selected field, still works.
  async function copyText(text) {
    try { await navigator.clipboard.writeText(text); return true; } catch (e) { /* the old way below */ }
    const f = document.createElement("textarea");
    f.value = text;
    f.readOnly = true;
    document.body.append(f);
    f.select();
    let ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { /* not allowed */ }
    f.remove();
    return ok;
  }

  const key = $("#key"), show = $("#show-key");
  if (key) {
    const secret = key.dataset.key, hidden = key.textContent;
    show.addEventListener("click", () => {
      const on = key.textContent === hidden;
      key.textContent = on ? secret : hidden;
      show.textContent = on ? "Hide" : "Show";
    });
    $("#copy-key").addEventListener("click", async () => {
      if (await copyText(secret)) return toast("API key copied");
      if (key.textContent === hidden) show.click();
      toast("Select the key and copy it by hand.", true);
    });
  }

  const grid = $("#identify");
  if (grid) {
    getJSON("/api/printers").then((list) => {
      grid.innerHTML = list.map((p) => `<button type="button" data-id="${esc(p.id)}" data-name="${esc(p.name)}"${p.canIdentify ? "" : " disabled"}${p.pi ? ` class="remote" title="On ${esc(p.pi)}"` : ""}>${esc(p.name)}</button>`).join("")
        || `<p class="muted">No printers found yet.</p>`;
    }).catch((e) => { grid.textContent = "Cannot read the printers: " + e.message; });
    grid.addEventListener("click", async (e) => {
      const b = e.target.closest("button[data-id]");
      if (!b) return;
      b.disabled = true;
      try {
        await post("/printers/" + encodeURIComponent(b.dataset.id) + "/identify");
        b.classList.remove("ringing");
        void b.offsetWidth;
        b.classList.add("ringing");
        setTimeout(() => b.classList.remove("ringing"), 2800);
        toast("Printer " + b.dataset.name + " shows its name on its screen.");
      } catch (err) {
        toast(err.message, true);
      } finally {
        b.disabled = false;
      }
    });
  }
})();
