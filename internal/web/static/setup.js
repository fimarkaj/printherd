// The setup page (/setup). The server writes everything; this script fetches
// the page again every few seconds and replaces the parts marked data-live,
// so printers appear by themselves. It never opens or closes a step, and it
// keeps what is chosen in the PrusaSlicer form.
(() => {
  "use strict";
  const $ = (s, root) => (root || document).querySelector(s);
  const $$ = (s, root) => Array.from((root || document).querySelectorAll(s));
  const EVERY_MS = 3000;

  const form = $("#slicer-form");
  const same = $("#same-all");
  const sameBox = $("fieldset.same");

  // With one choice for all, the rows for single printers are not needed;
  // without it, the common choice is not.
  function showRows() {
    form.classList.toggle("use-same", !sameBox.disabled && same.checked);
    form.classList.toggle("use-each", !sameBox.disabled && !same.checked);
  }
  // The rows follow the common choice, so unticking the box starts from it.
  function copyDown() {
    for (const name of ["model", "nozzle"]) {
      for (const s of $$(`select[name^="${name}:"]`, form)) s.value = $(`select[name="${name}"]`, form).value;
    }
  }
  same.addEventListener("change", showRows);
  $("#same-choice").addEventListener("change", copyDown);
  showRows();

  // replace puts the new content into old, keeping the keyboard where it was
  // and the values picked in any list.
  function replace(old, fresh) {
    if (old.innerHTML === fresh.innerHTML) return;
    const picked = new Map($$("select", old).map((s) => [s.name, s.value]));
    const focus = old.contains(document.activeElement) ? document.activeElement : null;
    const name = focus && focus.getAttribute("name");
    const href = focus && focus.getAttribute("href");
    old.replaceChildren(...Array.from(fresh.childNodes, (n) => document.importNode(n, true)));
    for (const s of $$("select", old)) if (picked.has(s.name)) s.value = picked.get(s.name);
    if (focus) {
      const again = name ? $(`[name="${CSS.escape(name)}"]`, old) : href ? $(`[href="${CSS.escape(href)}"]`, old) : null;
      (again || old.closest("details").querySelector("summary")).focus();
    }
  }

  let said = $('[data-live="find"]').dataset.announce;

  function update(doc) {
    const at = (document.activeElement && document.activeElement.getAttribute("name")) || "";
    for (const old of $$("[data-live]")) {
      const fresh = $(`[data-live="${old.dataset.live}"]`, doc);
      if (!fresh) continue;
      // The rows change only with the list of printers or a name.
      if (old.dataset.live === "rows") {
        if (old.dataset.sig === fresh.dataset.sig) continue;
        replace(old, fresh);
        old.dataset.sig = fresh.dataset.sig;
      } else {
        replace(old, fresh);
      }
    }
    // A new login, in another tab say, has a new form token. The old one
    // would be refused, and the forms are not replaced as a whole.
    const token = $('input[name="csrf"]', doc);
    if (token) for (const i of $$('input[name="csrf"]')) i.value = token.value;
    const wasOne = sameBox.disabled;
    $$("[data-toggle]").forEach((old, i) => {
      const fresh = $$("[data-toggle]", doc)[i];
      old.hidden = fresh.hidden;
      if (old === sameBox) old.disabled = fresh.disabled;
    });
    // A second printer appeared: start from what was picked for the first.
    if (wasOne && !sameBox.disabled) {
      for (const name of ["model", "nozzle"]) {
        const first = $(`select[name^="${name}:"]`, form);
        if (first) $(`select[name="${name}"]`, form).value = first.value;
      }
    }
    showRows();
    // The keyboard was on the one printer's list, which the common choice
    // has just replaced.
    if (wasOne && !sameBox.disabled && same.checked && at.includes(":")) {
      $(`select[name="${at.split(":")[0]}"]`, form).focus();
    }
    for (const d of $$("details.setup-step")) {
      d.classList.toggle("done", doc.getElementById(d.id).classList.contains("done"));
    }
    // Only a change in what was found is read out.
    const now = $('[data-live="find"]', doc).dataset.announce;
    if (now !== said) {
      said = now;
      $("#setup-announce").textContent = now + ".";
    }
  }

  let failures = 0;
  async function poll() {
    if (!document.hidden) {
      try {
        const res = await fetch(location.pathname + location.search, { credentials: "same-origin", cache: "no-store", redirect: "manual" });
        if (!res.ok) throw new Error("not the page"); // logged out, or an error
        const doc = new DOMParser().parseFromString(await res.text(), "text/html");
        if (!$("#slicer-form", doc)) throw new Error("not the page");
        update(doc);
        failures = 0;
      } catch (e) {
        failures++;
      }
      $("#setup-stale").hidden = failures < 3;
    }
    setTimeout(poll, EVERY_MS);
  }
  setTimeout(poll, EVERY_MS);
})();
