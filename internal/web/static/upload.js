// The Upload page: drop or choose .gcode files, they are copied to the
// library (POST /library/upload), then the last one opens in the 3D
// preview with its PrusaSlicer info and "Send to printer".
"use strict";
(() => {
  const { toast } = window.PF;
  const $ = (s) => document.querySelector(s);
  const queue = [];
  let uploading = false, lastSaved = "";

  function enqueue(files) {
    for (const f of files) {
      if (!/\.gcode$/i.test(f.name)) { toast(f.name + " is not a .gcode file.", true); continue; }
      queue.push(f);
    }
    if (!uploading) next();
  }

  function next() {
    const f = queue.shift();
    if (!f) {
      uploading = false;
      $("#uploading").hidden = true;
      if (lastSaved) showPreview(lastSaved);
      else $("#drop").hidden = false;
      return;
    }
    uploading = true;
    $("#drop").hidden = true;
    $("#preview").hidden = true;
    $("#uploading").hidden = false;
    $("#up-name").textContent = f.name + (queue.length ? " (" + queue.length + " more)" : "");
    $("#up-note").textContent = "Copying to the library…";
    const bar = $("#up-bar"), pct = $("#up-pct");
    bar.style.transform = "scaleX(0)";
    pct.textContent = "0%";
    const fd = new FormData();
    fd.append("file", f, f.name);
    const xhr = new XMLHttpRequest();
    xhr.open("POST", "/library/upload");
    xhr.upload.onprogress = (e) => {
      if (!e.lengthComputable) return;
      const p = e.loaded / e.total;
      bar.style.transform = "scaleX(" + p + ")";
      pct.textContent = Math.round(100 * p) + "%";
      if (p >= 1) $("#up-note").textContent = "Checking the file…";
    };
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        let saved = f.name;
        try { saved = JSON.parse(xhr.responseText).saved[0] || f.name; } catch (e) { /* keep f.name */ }
        lastSaved = saved;
        toast(saved === f.name ? "Added " + f.name + " to the library" : "Added as " + saved + ": a file named " + f.name + " already exists.");
      } else {
        toast("Upload of " + f.name + " failed: " + (xhr.responseText.trim() || xhr.status), true);
      }
      next();
    };
    xhr.onerror = () => { toast("Upload of " + f.name + " failed: network error.", true); next(); };
    xhr.send(fd);
  }

  function showPreview(path) {
    $("#preview").hidden = false;
    $("#another").hidden = false;
    $("#up-sub").textContent = "Uploaded. Check it, then send it to a free printer.";
    PFPreview.render($("#preview"), path, { note: "Uploaded just now, in the library" });
  }

  $("#file-input").addEventListener("change", (e) => { enqueue([...e.target.files]); e.target.value = ""; });
  const drop = $("#drop");
  drop.addEventListener("dragover", (e) => { e.preventDefault(); drop.classList.add("over"); });
  drop.addEventListener("dragleave", () => drop.classList.remove("over"));
  drop.addEventListener("drop", (e) => { e.preventDefault(); drop.classList.remove("over"); enqueue([...e.dataTransfer.files]); });
  // a file dropped beside the drop zone must not make the browser open it
  window.addEventListener("dragover", (e) => e.preventDefault());
  window.addEventListener("drop", (e) => { if (!drop.contains(e.target)) { e.preventDefault(); enqueue([...e.dataTransfer.files]); } });
  $("#another").addEventListener("click", () => {
    $("#preview").hidden = true; $("#another").hidden = true; $("#drop").hidden = false; lastSaved = "";
    $("#up-sub").textContent = "Add a G-code file to the library, check it in 3D, then send it to a printer.";
  });
})();
