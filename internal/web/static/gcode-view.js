// printherd 3D G-code view. One module draws every model on every page:
//   - the model that cross-fades in on a printing card (hover / phone swap),
//   - the viewer in the printer panel (printed part solid, the rest a ghost),
//   - the preview on the Upload and Library pages (with a layer slider).
// The server only serves bytes; gcode-worker.js parses them off the main
// thread and three.js draws line segments.
//
// Pi-friendly: one parse at a time in one worker, a cap on segments (big
// files are thinned), ONE shared WebGL context for everything (each view
// copies the picture into its own 2D canvas), and nothing is drawn unless
// something changed: no idle loop. The only loop is the slow turn while a
// card is hovered.
//
//   const v = pfView.mount(hostElement, {
//     url,                  // the G-code to load (same origin)
//     cap,                  // most line segments to keep (default 60000)
//     interactive,          // drag to turn, wheel / pinch to zoom
//     acked,                // bytes the printer acknowledged: drawn solid
//     onload(v),            // called once the model is drawn
//   });
//   v.setAcked(bytes)       // move the printed/ghost split to a byte offset
//   v.setLayer(n)           // ... or to layer n (1 based, Infinity = all)
//   v.layers                // layer count (after onload)
//   v.layerAt(bytes)        // the layer a byte offset is in
//   v.spin(true|false)      // slow turn
//   v.destroy()
import * as THREE from "./vendor/three-0.170.0/three.module.min.js";

const TILE = 0xf4f4f5;      // the page's tile grey: the background of every view
const SOLID = new THREE.Color("#ff8f2e");
const SOLID_LOW = new THREE.Color("#b94d0b");
const GHOST = new THREE.Color("#f0dccd"); // the part still to print
const VIEW_DIR = new THREE.Vector3(0.9, -1.5, 1.1);
const SPIN_RAD_PER_S = 0.45;
const SPIN_MIN_MS = 33;

// ---- worker: one parse at a time ------------------------------------------
let worker = null;
let jobSeq = 0;
const queue = [];
let busy = null;

function parse(url, cap) {
  return new Promise((resolve) => {
    queue.push({ job: ++jobSeq, url, cap, resolve });
    pump();
  });
}

function pump() {
  if (busy || !queue.length) return;
  if (!worker) {
    try {
      worker = new Worker("/static/gcode-worker.js");
    } catch (e) {
      for (const q of queue.splice(0)) q.resolve({ ok: false, error: "no worker" });
      return;
    }
    worker.onmessage = (ev) => {
      const done = busy;
      busy = null;
      if (done && done.job === ev.data.job) done.resolve(ev.data);
      pump();
    };
    worker.onerror = () => {
      const done = busy;
      busy = null;
      worker.terminate();
      worker = null;
      if (done) done.resolve({ ok: false, error: "parser failed" });
      pump();
    };
  }
  busy = queue.shift();
  worker.postMessage({ job: busy.job, url: busy.url, cap: busy.cap });
}

// ---- a parsed file as three.js objects -------------------------------------
// One position attribute is shared by two line objects: solid (segments
// 0..split) and ghost (split..n). Moving the split is two draw ranges.
function model(data) {
  const n = data.segments;
  const pos = new THREE.BufferAttribute(data.positions, 3);
  const col = new Float32Array(n * 6);
  const z0 = data.min[2], dz = Math.max(data.max[2] - z0, 1e-6);
  const c = new THREE.Color();
  for (let i = 0; i < n * 2; i++) {
    c.copy(SOLID_LOW).lerp(SOLID, Math.min(1, Math.max(0, (data.positions[i * 3 + 2] - z0) / dz)));
    col[i * 3] = c.r; col[i * 3 + 1] = c.g; col[i * 3 + 2] = c.b;
  }
  const solidGeo = new THREE.BufferGeometry();
  solidGeo.setAttribute("position", pos);
  solidGeo.setAttribute("color", new THREE.BufferAttribute(col, 3));
  const ghostGeo = new THREE.BufferGeometry();
  ghostGeo.setAttribute("position", pos);
  const solid = new THREE.LineSegments(solidGeo, new THREE.LineBasicMaterial({ vertexColors: true }));
  // The ghost blends with MIN over the light background: hundreds of
  // stacked layers never darken into a block.
  const ghost = new THREE.LineSegments(ghostGeo, new THREE.LineBasicMaterial({
    color: GHOST, transparent: true, depthWrite: false, depthTest: false,
    blending: THREE.CustomBlending, blendEquation: THREE.MinEquation,
  }));
  ghost.renderOrder = 1;
  for (const o of [solid, ghost]) o.frustumCulled = false;
  const group = new THREE.Group();
  group.add(solid, ghost);

  // Layers: the distinct heights of the printed segments, in file order.
  const keys = new Float64Array(n);
  for (let i = 0; i < n; i++) keys[i] = Math.round(data.positions[i * 6 + 2] * 1000);
  const uniq = Array.from(new Set(keys)).sort((a, b) => a - b);
  const rank = new Map(uniq.map((k, i) => [k, i]));
  const layerOf = new Uint32Array(n);
  const layerEnd = new Uint32Array(uniq.length); // segments up to and including layer k
  let top = 0;
  for (let i = 0; i < n; i++) {
    const l = rank.get(keys[i]);
    layerOf[i] = l;
    if (l > top) top = l;
    layerEnd[top] = i + 1;
  }
  for (let k = 1; k < layerEnd.length; k++) if (layerEnd[k] < layerEnd[k - 1]) layerEnd[k] = layerEnd[k - 1];

  const m = {
    group, solid, ghost, n, ends: data.ends, bytes: data.bytes, thinned: data.thinned,
    layers: uniq.length, layerOf, layerEnd,
    min: new THREE.Vector3(...data.frameMin), max: new THREE.Vector3(...data.frameMax),
    dispose() {
      solidGeo.dispose(); ghostGeo.dispose();
      solid.material.dispose(); ghost.material.dispose();
    },
  };
  setCount(m, n);
  return m;
}

function setCount(m, lo) {
  m.solid.geometry.setDrawRange(0, lo * 2);
  m.ghost.geometry.setDrawRange(lo * 2, (m.n - lo) * 2);
  m.ghost.visible = lo < m.n;
  m.count = lo;
}

// segmentsAcked is how many segments end at or before acked bytes.
function segmentsAcked(m, acked) {
  let lo = 0, hi = m.n;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (m.ends[mid] <= acked) lo = mid + 1; else hi = mid;
  }
  return lo;
}

// frame looks at box from dir, then moves in until the box fills ~90%.
function frame(camera, min, max, dir) {
  const center = new THREE.Vector3().addVectors(min, max).multiplyScalar(0.5);
  const radius = Math.max(new THREE.Vector3().subVectors(max, min).length() / 2, 5);
  const fov = THREE.MathUtils.degToRad(camera.fov);
  const fit = Math.min(fov, 2 * Math.atan(Math.tan(fov / 2) * camera.aspect));
  let dist = radius / Math.sin(fit / 2) * 1.02;
  const unit = dir.clone().normalize();
  const place = () => {
    camera.up.set(0, 0, 1);
    camera.position.copy(center).addScaledVector(unit, dist);
    camera.near = dist / 100;
    camera.far = dist * 10;
    camera.lookAt(center);
    camera.updateProjectionMatrix();
    camera.updateMatrixWorld();
  };
  const corner = new THREE.Vector3();
  for (let k = 0; k < 3; k++) {
    place();
    let ext = 0;
    for (let i = 0; i < 8; i++) {
      corner.set(i & 1 ? max.x : min.x, i & 2 ? max.y : min.y, i & 4 ? max.z : min.z).project(camera);
      ext = Math.max(ext, Math.abs(corner.x), Math.abs(corner.y));
    }
    if (!(ext > 0) || Math.abs(ext - 0.9) < 0.02) break;
    dist *= 0.15 + 0.85 * ext / 0.9;
  }
  place();
  return { center, dist };
}

// The MK3 bed, a light 25 mm grid under the part.
let bed = null;
function bedGrid() {
  if (!bed) {
    const p = [];
    for (let x = 0; x <= 250; x += 25) p.push(x, 0, 0, x, 210, 0);
    for (let y = 0; y <= 210; y += 25) p.push(0, y, 0, 250, y, 0);
    const g = new THREE.BufferGeometry();
    g.setAttribute("position", new THREE.Float32BufferAttribute(p, 3));
    bed = new THREE.LineSegments(g, new THREE.LineBasicMaterial({ color: 0xdcdce1 }));
    bed.frustumCulled = false;
  }
  return bed;
}

// ---- the one WebGL context -----------------------------------------------
let shared = null;
function sharedRenderer() {
  if (shared === null) {
    try {
      const r = new THREE.WebGLRenderer({ antialias: true, preserveDrawingBuffer: true });
      r.setClearColor(TILE, 1);
      shared = { r, scene: new THREE.Scene(), camera: new THREE.PerspectiveCamera(35, 1, 1, 1000) };
    } catch (e) {
      shared = false;
    }
  }
  return shared;
}

// ---- a view -------------------------------------------------------------
function mount(host, opts = {}) {
  const canvas = document.createElement("canvas");
  canvas.setAttribute("role", "img");
  canvas.setAttribute("aria-label", opts.label || "3D view of the print");
  const note = document.createElement("div");
  note.className = "vmsg";
  note.hidden = true;
  host.prepend(canvas, note);
  const st = {
    model: null, dead: false, framed: false, raf: 0, spinning: false, lastSpin: 0, pending: false,
    target: new THREE.Vector3(), yaw: 0, pitch: 0, dist: 100,
  };
  const say = (t) => { note.textContent = t || ""; note.hidden = !t; };

  const view = {
    layers: 0,
    get loaded() { return !!st.model; },
    setAcked(bytes) {
      if (!st.model) { opts.acked = bytes; return; }
      setCount(st.model, segmentsAcked(st.model, bytes));
      draw();
    },
    setLayer(k) {
      const m = st.model;
      if (!m) { opts.layer = k; return; }
      setCount(m, k >= m.layers ? m.n : m.layerEnd[Math.max(0, k - 1)]);
      draw();
    },
    layerAt(bytes) {
      const m = st.model;
      if (!m) return 0;
      const lo = segmentsAcked(m, bytes);
      return lo ? m.layerOf[lo - 1] + 1 : 0;
    },
    spin(on) {
      if (on === st.spinning) return;
      st.spinning = on;
      if (on && st.model) loop();
    },
    redraw: () => draw(),
    destroy() {
      st.dead = true;
      st.spinning = false;
      cancelAnimationFrame(st.raf);
      ro.disconnect();
      if (st.model) { st.model.dispose(); st.model = null; }
      canvas.remove(); note.remove();
    },
  };

  function draw() {
    if (st.dead || !st.model || st.pending) return;
    st.pending = true;
    requestAnimationFrame(paint);
  }

  function paint() {
    st.pending = false;
    const r = sharedRenderer();
    if (st.dead || !r || !st.model) return;
    const w = canvas.clientWidth, h = canvas.clientHeight;
    if (!w || !h) return;
    const dpr = Math.min(window.devicePixelRatio || 1, 2);
    const pw = Math.round(w * dpr), ph = Math.round(h * dpr);
    if (canvas.width !== pw || canvas.height !== ph) { canvas.width = pw; canvas.height = ph; }
    r.r.setSize(pw, ph, false);
    r.camera.aspect = w / h;
    if (!st.framed) {
      const f = frame(r.camera, st.model.min, st.model.max, VIEW_DIR);
      st.target.copy(f.center);
      st.dist = f.dist;
      st.yaw = Math.atan2(VIEW_DIR.x, -VIEW_DIR.y);
      st.pitch = Math.atan2(VIEW_DIR.z, Math.hypot(VIEW_DIR.x, VIEW_DIR.y));
      st.framed = true;
    }
    const cp = Math.cos(st.pitch);
    r.camera.position.set(
      st.target.x + st.dist * cp * Math.sin(st.yaw),
      st.target.y - st.dist * cp * Math.cos(st.yaw),
      st.target.z + st.dist * Math.sin(st.pitch));
    r.camera.up.set(0, 0, 1);
    r.camera.near = st.dist / 100;
    r.camera.far = st.dist * 20;
    r.camera.lookAt(st.target);
    r.camera.updateProjectionMatrix();
    const extra = opts.interactive ? [bedGrid(), st.model.group] : [st.model.group];
    r.scene.add(...extra);
    r.r.render(r.scene, r.camera);
    r.scene.remove(...extra);
    const ctx = canvas.getContext("2d");
    ctx.drawImage(r.r.domElement, 0, 0);
  }

  // The slow turn runs only while spin(true) is on (a hovered card).
  function loop() {
    cancelAnimationFrame(st.raf);
    st.lastSpin = performance.now();
    const tick = (now) => {
      if (!st.spinning || st.dead) return;
      st.raf = requestAnimationFrame(tick);
      if (now - st.lastSpin < SPIN_MIN_MS || document.hidden) return;
      st.yaw += SPIN_RAD_PER_S * (now - st.lastSpin) / 1000;
      st.lastSpin = now;
      st.pending = false;
      paint();
    };
    st.raf = requestAnimationFrame(tick);
  }

  const ro = new ResizeObserver(() => { if (st.model) { st.framed = st.framed && true; draw(); } });
  ro.observe(canvas);

  if (opts.interactive) {
    canvas.style.touchAction = "none";
    const pointers = new Map();
    let pinch = 0;
    canvas.addEventListener("pointerdown", (ev) => {
      canvas.setPointerCapture(ev.pointerId);
      pointers.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    });
    canvas.addEventListener("pointermove", (ev) => {
      const p = pointers.get(ev.pointerId);
      if (!p) return;
      if (pointers.size === 1) {
        st.yaw -= (ev.clientX - p.x) * 0.01;
        st.pitch = Math.min(1.5, Math.max(-0.2, st.pitch + (ev.clientY - p.y) * 0.01));
      }
      p.x = ev.clientX; p.y = ev.clientY;
      if (pointers.size === 2) {
        const [a, b] = Array.from(pointers.values());
        const d = Math.hypot(a.x - b.x, a.y - b.y);
        if (pinch) st.dist = Math.min(3000, Math.max(5, st.dist * pinch / d));
        pinch = d;
      }
      draw();
    });
    const up = (ev) => { pointers.delete(ev.pointerId); pinch = 0; };
    canvas.addEventListener("pointerup", up);
    canvas.addEventListener("pointercancel", up);
    canvas.addEventListener("wheel", (ev) => {
      ev.preventDefault();
      st.dist = Math.min(3000, Math.max(5, st.dist * Math.exp(ev.deltaY * 0.001)));
      draw();
    }, { passive: false });
  }

  (async () => {
    if (!opts.url) return;
    if (!sharedRenderer()) { say("No 3D preview: this browser cannot draw 3D (WebGL)."); return; }
    say("Loading 3D view…");
    const data = await parse(opts.url, opts.cap || 60000);
    if (st.dead) return;
    if (!data.ok) { say("No preview: this file could not be read as G-code."); return; }
    say("");
    st.model = model(data);
    view.layers = st.model.layers;
    view.bytes = data.bytes;
    view.size = new THREE.Vector3(...data.partMax).sub(new THREE.Vector3(...data.partMin));
    if (opts.layer !== undefined) view.setLayer(opts.layer);
    else if (opts.acked !== undefined) setCount(st.model, segmentsAcked(st.model, opts.acked));
    draw();
    if (st.spinning) loop();
    if (opts.onload) opts.onload(view);
  })();
  return view;
}

window.pfView = { mount };
// Pages check this before offering a 3D view.
window.pfGcodeView = true;
document.dispatchEvent(new CustomEvent("pf:view-ready"));
