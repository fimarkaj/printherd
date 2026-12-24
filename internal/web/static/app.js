// printherd shared helpers for every page: toast, escaping, icons, fetch.
// Plain JS, no framework.
"use strict";
(() => {
  const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const icon = (id) => `<svg class="i" aria-hidden="true"><use href="/static/icons.svg#${id}"/></svg>`;

  let toastTimer;
  function toast(msg, bad) {
    let el = document.getElementById("toast");
    if (!el) {
      el = document.createElement("div");
      el.id = "toast";
      el.setAttribute("role", "status");
      document.body.append(el);
    }
    el.className = "toast" + (bad ? " bad" : "");
    el.innerHTML = icon(bad ? "alert" : "check") + "<span></span>";
    el.lastChild.textContent = msg;
    el.hidden = false;
    el.style.animation = "none";
    void el.offsetWidth;
    el.style.animation = "";
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.hidden = true; }, bad ? 7000 : 3500);
  }

  async function failText(res) {
    const txt = (await res.text()).trim();
    try {
      const j = JSON.parse(txt);
      if (j && j.error) return j.error;
    } catch (e) { /* plain text */ }
    return txt || res.status + " " + res.statusText;
  }

  // post sends a form POST and throws the server's own message on failure.
  async function post(url, body) {
    const opts = { method: "POST", credentials: "same-origin" };
    if (body) opts.body = body;
    const res = await fetch(url, opts);
    if (!res.ok) throw new Error(await failText(res));
    return res;
  }

  async function getJSON(url) {
    const res = await fetch(url, { credentials: "same-origin", headers: { Accept: "application/json" } });
    if (!res.ok) throw new Error(await failText(res));
    return res.json();
  }

  const libraryURL = (name) => "/library/files/" + name.split("/").map(encodeURIComponent).join("/");
  const baseName = (p) => p.slice(p.lastIndexOf("/") + 1);
  const dirName = (p) => p.slice(0, Math.max(0, p.lastIndexOf("/")));

  // "3 h 30 min" from seconds
  function duration(sec) {
    const m = Math.round(sec / 60);
    if (m < 60) return m + " min";
    return Math.floor(m / 60) + " h " + String(m % 60).padStart(2, "0") + " min";
  }

  // The sheet and dialogs close without a hard cut unless motion is reduced.
  const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

  window.PF = { esc, icon, toast, failText, post, getJSON, libraryURL, baseName, dirName, duration, reduced };
})();
