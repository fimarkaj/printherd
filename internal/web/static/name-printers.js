// The naming wizard (/settings/name-printers): one printer at a time. The
// server shows "Name me" on the printer's screen and, while it is idle,
// beeps about every 2 s; this page keeps that going by asking again every
// few seconds (a lease), and asks it to stop when the printer is named,
// skipped or the page is left. If this page dies the server stops by
// itself.
(() => {
  "use strict";
  const $ = (s) => document.querySelector(s);
  const printers = JSON.parse($("#printers-data").textContent) || [];
  const HEARTBEAT_MS = 3000;

  const isNumber = (n) => /^[0-9]+$/.test(n);
  // Printers with a number already come last, in number order.
  printers.sort((a, b) => {
    const an = isNumber(a.name), bn = isNumber(b.name);
    if (an !== bn) return an ? 1 : -1;
    if (an) return Number(a.name) - Number(b.name);
    return a.name.localeCompare(b.name);
  });
  let queue = printers.filter((p) => !isNumber(p.name));
  if (!queue.length) queue = printers.slice();
  let pos = -1;
  let renamed = [];
  let beat = null;
  let current = null;

  const url = (p, tail) => "/printers/" + encodeURIComponent(p.id) + "/" + tail;

  async function failText(res) {
    const t = (await res.text()).trim();
    return t || "HTTP " + res.status;
  }

  function say(text, ok) {
    const m = $("#msg");
    m.textContent = text || "";
    m.hidden = !text;
    m.classList.toggle("ok", !!ok);
    m.classList.toggle("err", !!text && !ok);
  }

  // call asks the server to show "Name me" (and beep) on the printer. It
  // answers 409 when the printer cannot be reached; that is shown, and
  // tried again at the next beat.
  async function call(p, fresh) {
    try {
      // name lets the server refuse a refresh that arrives after a rename.
      const body = new URLSearchParams({ name: p.name });
      if (fresh) body.set("fresh", "1");
      const res = await fetch(url(p, "name-me"), { method: "POST", credentials: "same-origin", body });
      if (p !== current) return;
      if (res.ok) {
        say("");
      } else {
        say(await failText(res));
      }
    } catch (e) {
      if (p === current) say("Cannot reach printherd: " + e.message);
    }
  }

  function startBeat(p) {
    stopBeat();
    beat = setInterval(() => call(p, false), HEARTBEAT_MS);
  }

  function stopBeat() {
    if (beat) clearInterval(beat);
    beat = null;
  }

  function stopCall(p) {
    stopBeat();
    if (!p) return;
    fetch(url(p, "name-me/stop"), { method: "POST", credentials: "same-origin", keepalive: true }).catch(() => {});
  }

  function show() {
    const p = queue[pos];
    current = p;
    $("#wizard").hidden = false;
    $("#done").hidden = true;
    $("#step").textContent = "Printer " + (pos + 1) + " of " + queue.length;
    $("#current").textContent = p.name;
    $("#state").textContent = p.state === "idle" ? "" : " (" + p.state.replace(/_/g, " ") + ")";
    $("#w-art").src = "/static/img/" + (p.state === "printing" ? "printing" : "idle") + ".webp";
    $("#lcd-sub").textContent = p.state === "idle" ? "Beeping every 2 s. Find the printer that beeps, and type the name you want for it."
      : "Not idle, so no beeps: look for the message on its screen.";
    $("#dots").replaceChildren(...queue.map((_, n) => {
      const d = document.createElement("span");
      d.className = n < pos ? "done" : n === pos ? "now" : "";
      return d;
    }));
    const input = $("#name");
    input.value = "";
    input.focus();
    say("");
    call(p, true);
    startBeat(p);
  }

  function next() {
    stopCall(current);
    current = null;
    pos++;
    if (pos >= queue.length) {
      $("#wizard").hidden = true;
      $("#done").hidden = false;
      $("#summary").textContent = renamed.length
        ? "Named: " + renamed.map((r) => r.from + " is now " + r.to).join(", ") + "."
        : "No printer was renamed.";
      return;
    }
    show();
  }

  $("#name-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const p = current;
    if (!p) return;
    const name = $("#name").value.trim();
    if (!name) return;
    const save = $("#save");
    save.disabled = true;
    // No refresh may land after the rename and call the printer again.
    stopBeat();
    let renamedOK = false;
    try {
      const res = await fetch(url(p, "rename"), {
        method: "POST",
        credentials: "same-origin",
        body: new URLSearchParams({ name }),
      });
      if (!res.ok) {
        say(await failText(res));
        $("#name").select();
        return;
      }
      // The server stops the call when it renames the printer.
      renamedOK = true;
      if (name !== p.name) {
        if (!p.olds.includes(p.name)) p.olds.push(p.name);
        p.olds = p.olds.filter((o) => o.toLowerCase() !== name.toLowerCase());
        renamed.push({ from: p.name, to: name });
        p.name = name;
        drawOlds();
      }
      next();
    } catch (e) {
      say("Cannot reach printherd: " + e.message);
    } finally {
      save.disabled = false;
      if (!renamedOK && current === p) startBeat(p);
    }
  });

  $("#skip").addEventListener("click", next);

  $("#again").addEventListener("click", () => {
    queue = printers.slice();
    pos = -1;
    renamed = [];
    next();
  });

  // Leaving the page ends every call at once; the lease covers the case
  // where this request never arrives.
  function leave() {
    stopBeat();
    if (navigator.sendBeacon) navigator.sendBeacon("/name-me/stop");
  }
  window.addEventListener("pagehide", leave);

  // ---- old names -------------------------------------------------------------
  function drawOlds() {
    const ul = $("#olds");
    ul.replaceChildren();
    let any = false;
    for (const p of printers) {
      for (const o of p.olds) {
        any = true;
        const li = document.createElement("div");
        li.className = "row";
        const text = document.createElement("span");
        text.className = "grow";
        const title = document.createElement("span");
        title.className = "title";
        title.textContent = o;
        const sub = document.createElement("span");
        sub.className = "sub";
        sub.textContent = "now printer " + p.name + "; PrusaSlicer profiles using " + o + " still work";
        text.append(title, sub);
        const b = document.createElement("button");
        b.type = "button";
        b.textContent = "Remove old name";
        b.addEventListener("click", async () => {
          if (!confirm("Remove the old name " + o + "? PrusaSlicer profiles that still use it will stop working.")) return;
          b.disabled = true;
          try {
            const res = await fetch(url(p, "old-names/remove"), {
              method: "POST",
              credentials: "same-origin",
              body: new URLSearchParams({ name: o }),
            });
            if (!res.ok) throw new Error(await failText(res));
            p.olds = p.olds.filter((x) => x !== o);
            drawOlds();
          } catch (e) {
            alert(e.message);
            b.disabled = false;
          }
        });
        li.append(text, b);
        ul.append(li);
      }
    }
    $("#olds-section").hidden = !any;
  }

  drawOlds();
  if (!printers.length) {
    $("#empty").hidden = false;
  } else {
    next();
  }
})();
