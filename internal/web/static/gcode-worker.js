// printherd G-code parser for the 3D view. It runs in a Web Worker so a
// big file never freezes the page.
//
// In:  {job, url, cap}   fetch url (same origin, with the login cookie)
//                        and parse it, keeping at most cap line segments.
// Out: {job, ok: true, positions, ends, min, max, partMin, partMax, frameMin, frameMax,
//       bytes, segments, thinned}
//      positions: Float32Array, 6 floats per segment (x0 y0 z0 x1 y1 z1)
//      ends:      Float64Array, the file offset just past the line that
//                 finished each segment; ascending, so the page can find
//                 the segments the printer has acknowledged by bisection
//      min, max:  the bounding box; partMin/partMax leave out the prime
//                 line in front of the bed (Y < 0), and frameMin/frameMax
//                 stray moves too, for aiming the camera
//      {job, ok: false, error}
//
// Only extruding moves are kept (G0/G1 and G2/G3 arcs with E going up and
// X or Y moving); travel moves are skipped. When a file has more segments
// than cap, runs of joined segments are merged into one, so the outline
// stays and the line count is bounded.
"use strict";

const MIN_CAP = 1000;

self.onmessage = async (ev) => {
  const { job, url, cap } = ev.data;
  try {
    const res = await fetch(url, { credentials: "same-origin" });
    if (!res.ok) throw new Error("HTTP " + res.status);
    const out = await parse(res, Math.max(MIN_CAP, cap | 0));
    if (!out.segments) throw new Error("no printed moves found");
    self.postMessage(Object.assign({ job, ok: true }, out),
      [out.positions.buffer, out.ends.buffer]);
  } catch (e) {
    self.postMessage({ job, ok: false, error: String(e && e.message || e) });
  }
};

// Segments is a growable store with merge-on-overflow thinning.
class Segments {
  constructor(cap) {
    this.cap = cap;
    this.n = 0;
    this.pos = new Float32Array(Math.min(cap, 4096) * 6);
    this.ends = new Float64Array(Math.min(cap, 4096));
    // level: how many original segments one kept segment may stand for.
    this.level = 1;
    this.thinned = false;
    // The segment being built from merged pieces.
    this.has = false;
    this.p = new Float64Array(6);
    this.pEnd = 0;
    this.pCount = 0;
    this.min = [Infinity, Infinity, Infinity];
    this.max = [-Infinity, -Infinity, -Infinity];
    // The box to aim the camera at: without the MK3's prime line, which
    // PrusaSlicer draws in front of the bed (Y < 0).
    this.fmin = [Infinity, Infinity, Infinity];
    this.fmax = [-Infinity, -Infinity, -Infinity];
  }

  add(x0, y0, z0, x1, y1, z1, end) {
    grow(this.min, this.max, x0, y0, z0, x1, y1, z1);
    if (y0 >= 0 && y1 >= 0) grow(this.fmin, this.fmax, x0, y0, z0, x1, y1, z1);
    const p = this.p;
    if (this.has && this.pCount < this.level && p[3] === x0 && p[4] === y0 && p[5] === z0) {
      p[3] = x1; p[4] = y1; p[5] = z1;
      this.pEnd = end;
      this.pCount++;
      return;
    }
    this.flush();
    p[0] = x0; p[1] = y0; p[2] = z0; p[3] = x1; p[4] = y1; p[5] = z1;
    this.pEnd = end;
    this.pCount = 1;
    this.has = true;
  }

  flush() {
    if (!this.has) return;
    this.has = false;
    if (this.n === this.cap) this.compact();
    if (this.n * 6 >= this.pos.length) this.grow();
    this.pos.set(this.p, this.n * 6);
    this.ends[this.n] = this.pEnd;
    this.n++;
  }

  grow() {
    const size = Math.min(this.cap, this.ends.length * 2);
    const pos = new Float32Array(size * 6);
    pos.set(this.pos);
    const ends = new Float64Array(size);
    ends.set(this.ends);
    this.pos = pos;
    this.ends = ends;
  }

  // compact merges neighbouring segments that join end to start, halving
  // the count where the path is continuous, and doubles the merge level
  // for what follows.
  compact() {
    const pos = this.pos, ends = this.ends;
    let w = 0;
    for (let r = 0; r < this.n; w++) {
      const a = r * 6;
      const b = a + 6;
      let o = w * 6;
      if (r + 1 < this.n && pos[a + 3] === pos[b] && pos[a + 4] === pos[b + 1] && pos[a + 5] === pos[b + 2]) {
        pos[o] = pos[a]; pos[o + 1] = pos[a + 1]; pos[o + 2] = pos[a + 2];
        pos[o + 3] = pos[b + 3]; pos[o + 4] = pos[b + 4]; pos[o + 5] = pos[b + 5];
        ends[w] = ends[r + 1];
        r += 2;
      } else {
        for (let k = 0; k < 6; k++) pos[o + k] = pos[a + k];
        ends[w] = ends[r];
        r += 1;
      }
    }
    // A path with no joins at all cannot shrink by merging: keep every
    // other segment instead.
    if (w > this.cap * 0.9) {
      let k = 0;
      for (let r = 0; r < w; r += 2, k++) {
        pos.copyWithin(k * 6, r * 6, r * 6 + 6);
        ends[k] = ends[Math.min(r + 1, w - 1)];
      }
      w = k;
    }
    this.n = w;
    this.level *= 2;
    this.thinned = true;
  }

  // robustBox is the box holding all but the outer 1% of segment
  // midpoints on each axis (from a sample), leaving out the prime line
  // (Y < 0) and stray moves, so the camera aims at the part.
  robustBox() {
    const step = Math.max(1, Math.floor(this.n / 20000));
    const xs = [], ys = [], zs = [];
    for (let i = 0; i < this.n; i += step) {
      const o = i * 6;
      const y = (this.pos[o + 1] + this.pos[o + 4]) / 2;
      if (y < 0) continue;
      xs.push((this.pos[o] + this.pos[o + 3]) / 2);
      ys.push(y);
      zs.push((this.pos[o + 2] + this.pos[o + 5]) / 2);
    }
    if (xs.length < 20) return null;
    const q = (a) => {
      a.sort((u, v) => u - v);
      return [a[Math.floor(a.length * 0.01)], a[Math.ceil(a.length * 0.99) - 1]];
    };
    const [x0, x1] = q(xs), [y0, y1] = q(ys);
    // Z: the whole height, so the top layers are never cut off.
    let z0 = Infinity, z1 = -Infinity;
    for (const z of zs) { if (z < z0) z0 = z; if (z > z1) z1 = z; }
    return [[x0, y0, z0], [x1, y1, z1]];
  }

  result(bytes) {
    this.flush();
    const framed = this.fmin[0] <= this.fmax[0];
    const box = this.robustBox();
    return {
      positions: this.pos.slice(0, this.n * 6),
      ends: this.ends.slice(0, this.n),
      min: this.min, max: this.max, bytes,
      partMin: framed ? this.fmin : this.min, partMax: framed ? this.fmax : this.max,
      frameMin: box ? box[0] : framed ? this.fmin : this.min,
      frameMax: box ? box[1] : framed ? this.fmax : this.max,
      segments: this.n, thinned: this.thinned,
    };
  }
}

function grow(mn, mx, x0, y0, z0, x1, y1, z1) {
  if (x0 < mn[0]) mn[0] = x0; if (x0 > mx[0]) mx[0] = x0;
  if (y0 < mn[1]) mn[1] = y0; if (y0 > mx[1]) mx[1] = y0;
  if (z0 < mn[2]) mn[2] = z0; if (z0 > mx[2]) mx[2] = z0;
  if (x1 < mn[0]) mn[0] = x1; if (x1 > mx[0]) mx[0] = x1;
  if (y1 < mn[1]) mn[1] = y1; if (y1 > mx[1]) mx[1] = y1;
  if (z1 < mn[2]) mn[2] = z1; if (z1 > mx[2]) mx[2] = z1;
}

async function parse(res, cap) {
  const segs = new Segments(cap);
  // windows-1252 maps every byte to one character, so string indexes are
  // byte offsets. Non-ASCII only appears in comments, which are skipped.
  const dec = new TextDecoder("windows-1252");
  const st = { x: 0, y: 0, z: 0, e: 0, absXYZ: true, absE: true, mm: 1 };
  const reader = res.body.getReader();
  let carry = "";
  let base = 0; // file offset of carry[0]
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    const text = carry + dec.decode(value, { stream: true });
    let start = 0;
    for (;;) {
      const nl = text.indexOf("\n", start);
      if (nl < 0) break;
      line(text, start, nl, base + nl + 1, st, segs);
      start = nl + 1;
    }
    base += start;
    carry = text.slice(start);
  }
  if (carry) line(carry, 0, carry.length, base + carry.length, st, segs);
  return segs.result(base + carry.length);
}

// line handles text[from:to], a line ending at file offset end.
function line(text, from, to, end, st, segs) {
  // Skip leading spaces and line numbers; only G and M lines matter.
  while (from < to && (text.charCodeAt(from) === 32 || text.charCodeAt(from) === 9)) from++;
  if (from >= to) return;
  let c = text.charCodeAt(from) | 32; // lower case
  if (c === 110) { // N<n> line number
    const sp = text.indexOf(" ", from);
    if (sp < 0 || sp >= to) return;
    from = sp + 1;
    c = text.charCodeAt(from) | 32;
  }
  if (c !== 103 && c !== 109) return; // g, m
  const semi = text.indexOf(";", from);
  if (semi >= 0 && semi < to) to = semi;
  const words = text.slice(from, to).trim().toUpperCase().split(/\s+/);
  const cmd = words[0];
  if (cmd === "G1" || cmd === "G0" || cmd === "G01" || cmd === "G00") {
    move(words, st, segs, end);
  } else if (cmd === "G2" || cmd === "G3" || cmd === "G02" || cmd === "G03") {
    arc(words, cmd.endsWith("2"), st, segs, end);
  } else if (cmd === "G90") {
    st.absXYZ = true; st.absE = true;
  } else if (cmd === "G91") {
    st.absXYZ = false; st.absE = false;
  } else if (cmd === "M82") {
    st.absE = true;
  } else if (cmd === "M83") {
    st.absE = false;
  } else if (cmd === "G20") {
    st.mm = 25.4;
  } else if (cmd === "G21") {
    st.mm = 1;
  } else if (cmd === "G92") {
    let any = false;
    for (let i = 1; i < words.length; i++) {
      const v = parseFloat(words[i].slice(1));
      if (isNaN(v)) continue;
      any = true;
      switch (words[i][0]) {
        case "X": st.x = v * st.mm; break;
        case "Y": st.y = v * st.mm; break;
        case "Z": st.z = v * st.mm; break;
        case "E": st.e = v * st.mm; break;
      }
    }
    if (!any) { st.x = st.y = st.z = st.e = 0; }
  } else if (cmd === "G28") {
    let axes = "";
    for (let i = 1; i < words.length; i++) axes += words[i][0];
    if (!/[XYZ]/.test(axes)) axes = "XYZ";
    if (axes.includes("X")) st.x = 0;
    if (axes.includes("Y")) st.y = 0;
    if (axes.includes("Z")) st.z = 0;
  }
}

// target reads X Y Z E from words into the new position.
function target(words, st) {
  let x = st.x, y = st.y, z = st.z, de = 0;
  const t = { i: 0, j: 0 };
  for (let k = 1; k < words.length; k++) {
    const w = words[k];
    const v = parseFloat(w.slice(1));
    if (isNaN(v)) continue;
    const mv = v * st.mm;
    switch (w[0]) {
      case "X": x = st.absXYZ ? mv : st.x + mv; break;
      case "Y": y = st.absXYZ ? mv : st.y + mv; break;
      case "Z": z = st.absXYZ ? mv : st.z + mv; break;
      case "E": de = st.absE ? mv - st.e : mv; break;
      case "I": t.i = mv; break;
      case "J": t.j = mv; break;
    }
  }
  t.x = x; t.y = y; t.z = z; t.de = de;
  return t;
}

function move(words, st, segs, end) {
  const t = target(words, st);
  if (t.de > 0 && (t.x !== st.x || t.y !== st.y)) {
    segs.add(st.x, st.y, st.z, t.x, t.y, t.z, end);
  }
  st.x = t.x; st.y = t.y; st.z = t.z; st.e += t.de;
}

// arc draws G2 (clockwise) or G3 as straight pieces about 10 degrees long.
function arc(words, cw, st, segs, end) {
  const t = target(words, st);
  if (t.de > 0) {
    const cx = st.x + t.i, cy = st.y + t.j;
    const r = Math.hypot(t.i, t.j);
    let a0 = Math.atan2(st.y - cy, st.x - cx);
    let a1 = Math.atan2(t.y - cy, t.x - cx);
    let sweep = a1 - a0;
    if (cw && sweep >= 0) sweep -= 2 * Math.PI;
    if (!cw && sweep <= 0) sweep += 2 * Math.PI;
    const n = Math.max(1, Math.min(36, Math.ceil(Math.abs(sweep) / (Math.PI / 18))));
    let px = st.x, py = st.y, pz = st.z;
    for (let k = 1; k <= n; k++) {
      const f = k / n;
      const a = a0 + sweep * f;
      const x = k === n ? t.x : cx + r * Math.cos(a);
      const y = k === n ? t.y : cy + r * Math.sin(a);
      const z = st.z + (t.z - st.z) * f;
      segs.add(px, py, pz, x, y, z, end);
      px = x; py = y; pz = z;
    }
  }
  st.x = t.x; st.y = t.y; st.z = t.z; st.e += t.de;
}
