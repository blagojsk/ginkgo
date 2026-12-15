// ginkgo web UI helpers, shared by the operator UI (/admin) and the user view (/app).
// No framework, no build step, no third-party code: a classic script loaded before each page's own.
// SECURITY: memory content, tags, metadata and names are written by agents.
// Everything here builds DOM with createElement/textContent; never innerHTML.
"use strict";

// Each page sets how it signs in again after a 401, and how that 401 reads.
const page = { signIn() {}, unauthorized: "Not signed in, or the session has ended" };

// ---------------------------------------------------------------- helpers --
const $ = (sel, root = document) => root.querySelector(sel);

function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k === "text") el.textContent = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "dataset") Object.assign(el.dataset, v);
    else if (k in el && typeof v !== "string") el[k] = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  append(el, kids);
  return el;
}
function append(el, kids) {
  for (const k of kids.flat(Infinity)) {
    if (k == null || k === false) continue;
    el.append(k instanceof Node ? k : document.createTextNode(String(k)));
  }
  return el;
}
const SVGNS = "http://www.w3.org/2000/svg";
function s(tag, attrs, ...kids) {
  const el = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs || {})) if (v != null) el.setAttribute(k, v);
  for (const k of kids.flat()) if (k != null) el.append(k instanceof Node ? k : document.createTextNode(String(k)));
  return el;
}

const nf = new Intl.NumberFormat();
const compact = new Intl.NumberFormat(undefined, { notation: "compact", maximumFractionDigits: 1 });
const fmtN = (n) => (n >= 10000 ? compact.format(n) : nf.format(n));
const dateFmt = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" });
const dateTimeFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
const parseDay = (d) => new Date(d + "T00:00:00");

function ago(iso) {
  const sec = (Date.now() - new Date(iso).getTime()) / 1000;
  if (sec < 60) return "just now";
  const units = [[60, "m"], [60, "h"], [24, "d"], [30, "mo"], [12, "y"]];
  let v = sec, label = "s";
  for (const [div, l] of units) { if (v < div) break; v /= div; label = l; }
  return `${Math.floor(v)}${label} ago`;
}
function debounce(fn, ms) { let t; return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); }; }
function cssVar(name) { return getComputedStyle(document.documentElement).getPropertyValue(name).trim(); }

function toast(msg) {
  const t = $("#toast");
  t.textContent = msg;
  t.hidden = false;
  clearTimeout(toast.t);
  toast.t = setTimeout(() => (t.hidden = true), 2400);
}

// Tooltip: rows = [{key: layer kind or null, value, label}], plus optional text.
const tip = {
  show(x, y, title, rows, text) {
    const el = $("#tooltip");
    el.replaceChildren();
    if (title) el.append(h("div", { class: "tt-title", text: title }));
    for (const r of rows || []) {
      el.append(h("div", { class: "tt-row" },
        r.key ? h("i", { class: `key key-line k-${r.key}` }) : null,
        h("b", { text: r.value }), h("span", { class: "muted", text: r.label })));
    }
    if (text) el.append(h("div", { class: "tt-text", text }));
    el.hidden = false;
    const pad = 14, w = el.offsetWidth, ht = el.offsetHeight;
    let left = x + pad, top = y + pad;
    if (left + w > innerWidth - 8) left = x - w - pad;
    if (top + ht > innerHeight - 8) top = y - ht - pad;
    el.style.left = Math.max(8, left) + "px";
    el.style.top = Math.max(8, top) + "px";
  },
  hide() { $("#tooltip").hidden = true; },
};

// -------------------------------------------------------------------- api --
class Unauthorized extends Error {}
// Error bodies are {"error": {"code", "message", "details"}}. The code is the
// contract; the UI words the common ones itself and falls back to the
// server's hint, which names the field for "invalid" and "forbidden".
function errorText(status, e) {
  if (!e || typeof e !== "object" || !e.code) return `HTTP ${status}`;
  const d = e.details || {};
  switch (e.code) {
    case "conflict": return `That ${d.resource || "name"} already exists`;
    case "not_found": return `No such ${d.resource || "item"}`;
    case "unauthorized": return page.unauthorized;
    case "too_large": return "That is too large to save";
    case "internal": return "The server failed; its log has the details";
  }
  return e.message || e.code;
}
async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    credentials: "same-origin",
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (res.status === 401 && !path.endsWith("/login")) { page.signIn(); throw new Unauthorized(); }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(errorText(res.status, data.error));
  return data;
}
// The providers the server offers; none when sign-in is off (the route is then a 404).
async function providerList() {
  const res = await fetch("/auth/providers", { credentials: "same-origin" }).catch(() => null);
  if (!res || !res.ok) return [];
  const data = await res.json().catch(() => ({}));
  return data.providers || [];
}
// The providers' own marks, drawn from fixed paths; nothing the server sends becomes markup.
const LOGOS = {
  google: ["0 0 48 48", [
    ["#EA4335", "M24 9.5c3.54 0 6.71 1.22 9.21 3.6l6.85-6.85C35.9 2.38 30.47 0 24 0 14.62 0 6.51 5.38 2.56 " +
      "13.22l7.98 6.19C12.43 13.72 17.74 9.5 24 9.5z"],
    ["#4285F4", "M46.98 24.55c0-1.57-.15-3.09-.38-4.55H24v9.02h12.94c-.58 2.96-2.26 5.48-4.78 7.18l7.73 6c4.51-4.18 " +
      "7.09-10.36 7.09-17.65z"],
    ["#FBBC05", "M10.53 28.59c-.48-1.45-.76-2.99-.76-4.59s.27-3.14.76-4.59l-7.98-6.19C.92 16.46 0 20.12 0 24c0 " +
      "3.88.92 7.54 2.56 10.78l7.97-6.19z"],
    ["#34A853", "M24 48c6.48 0 11.93-2.13 15.89-5.81l-7.73-6c-2.15 1.45-4.92 2.3-8.16 2.3-6.26 " +
      "0-11.57-4.22-13.47-9.91l-7.98 6.19C6.51 42.62 14.62 48 24 48z"],
  ]],
  github: ["0 0 16 16", [
    ["currentColor", "M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 " +
      "0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 " +
      "1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 " +
      "0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 " +
      "2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 " +
      "3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.013 8.013 0 0016 " +
      "8c0-4.42-3.58-8-8-8z"],
  ]],
};
const logo = (name) => {
  const l = LOGOS[name];
  return l ? s("svg", { viewBox: l[0], "aria-hidden": "true" }, l[1].map(([fill, d]) => s("path", { fill, d }))) : null;
};
// Sign-in links, one per provider the server offers.
async function providerButtons(to) {
  return (await providerList()).map((p) => h("a", {
    class: "btn btn-provider", href: `/auth/${encodeURIComponent(p.name)}/start?to=${to}`,
  }, logo(p.name), h("span", { text: "Continue with " + p.title })));
}
// Puts the sign-in links first and folds the key or token form behind a link, as the other way in.
async function showProviders(to, other) {
  const buttons = await providerButtons(to);
  if (!buttons.length) return;
  $("#providers").replaceChildren(...buttons);
  const fields = $("#key-login");
  fields.hidden = true;
  const reveal = h("button", { class: "linklike", type: "button", text: other, onclick: () => {
    reveal.hidden = true;
    fields.hidden = false;
    fields.querySelector("input").focus();
  } });
  $("#login-alt").replaceChildren(h("div", { class: "divider", text: "or" }), reveal);
}
// A button that copies text, saying so.
function copyBtn(text) {
  return h("button", { class: "btn btn-sm", type: "button", text: "Copy", onclick: async (e) => {
    try { await navigator.clipboard.writeText(text); e.target.textContent = "Copied"; }
    catch { toast("Copy failed; select the text instead"); }
  } });
}
const copyBox = (text) => h("div", { class: "keybox" }, h("code", { text }), copyBtn(text));
const qs = (o) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== "" && v != null && v !== false) p.set(k, v);
  const str = p.toString();
  return str ? "?" + str : "";
};

// ----------------------------------------------------------------- layers --
// Precedence order (lowest first); kind is the CSS/class suffix.
const LAYERS = [
  { id: "org", kind: "org", label: "Org", desc: "shared with the whole organization" },
  { id: "user", kind: "user", label: "User", desc: "a person's global memory" },
  { id: "workspace", kind: "workspace", label: "Workspace", desc: "shared with a workspace's members" },
  { id: "user@workspace", kind: "user_workspace", label: "User @ workspace",
    desc: "a person's notes in one workspace" },
];
const layerOf = (id) => LAYERS.find((l) => l.id === id) || LAYERS[0];
const PERSONAL = new Set(["user", "user_workspace"]);

// ----------------------------------------------------------------- charts --
function segbar(parts, cls = "") {
  const total = parts.reduce((a, [v]) => a + v, 0);
  const bar = h("div", { class: "segbar " + cls, role: "img",
    "aria-label": parts.map(([v, k]) => `${k} ${v}`).join(", ") });
  for (const [v, k] of parts) {
    if (!v) continue;
    const seg = h("i", { class: "k-" + k });
    seg.style.flex = String(v / total);
    bar.append(seg);
  }
  return bar;
}

const dayTotal = (d) => LAYERS.reduce((a, l) => a + d[l.kind], 0);

function dailyTable(daily) {
  return h("details", { class: "table-view" }, h("summary", { text: "Show as table" }),
    h("table", {},
      h("thead", {}, h("tr", {}, h("th", { text: "Day" }), LAYERS.map((l) => h("th", { class: "num", text: l.label })),
        h("th", { class: "num", text: "Total" }))),
      h("tbody", {}, daily.slice().reverse().map((d) => h("tr", {},
        h("td", { text: dateFmt.format(parseDay(d.day)) }),
        LAYERS.map((l) => h("td", { class: "num", text: d[l.kind] })),
        h("td", { class: "num", text: dayTotal(d) }))))));
}

function niceTicks(max, count = 4) {
  if (max <= 0) return [0, 1];
  const raw = max / count;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw) || 10 * mag;
  const stepI = Math.max(1, Math.round(step));
  const ticks = [];
  for (let v = 0; v <= max + stepI * 0.001; v += stepI) ticks.push(v);
  if (ticks[ticks.length - 1] < max) ticks.push(ticks[ticks.length - 1] + stepI);
  return ticks;
}

// Rect with 4px rounded top corners, square at the bottom (baseline side).
function topRounded(x, y, w, hgt, r) {
  r = Math.min(r, w / 2, hgt);
  return `M${x},${y + hgt}V${y + r}Q${x},${y} ${x + r},${y}H${x + w - r}Q${x + w},${y} ${x + w},${y + r}V${y + hgt}Z`;
}

// Rect with r-rounded right corners, square at the left (baseline side).
function rightRounded(x, y, w, hgt, r) {
  r = Math.min(r, w / 2, hgt / 2);
  const xr = x + w, yb = y + hgt;
  return `M${x},${y}H${xr - r}Q${xr},${y} ${xr},${y + r}V${yb - r}Q${xr},${yb} ${xr - r},${yb}H${x}Z`;
}

function columnChart(host, daily) {
  const W = host.clientWidth || 600, H = 240;
  const m = { l: 34, r: 6, t: 10, b: 24 };
  const iw = W - m.l - m.r, ih = H - m.t - m.b;
  const totals = daily.map(dayTotal);
  const ticks = niceTicks(Math.max(...totals, 1));
  const ymax = ticks[ticks.length - 1];
  const y = (v) => m.t + ih - (v / ymax) * ih;
  const band = iw / daily.length;
  const bw = Math.max(2, Math.min(24, band * 0.68));
  const GAP = 2;

  const svgEl = s("svg", { class: "chart", width: W, height: H, viewBox: `0 0 ${W} ${H}`, role: "img",
    "aria-label": `Memories per day by layer; total ${totals.reduce((a, b) => a + b, 0)}` });
  for (const t of ticks) {
    const ly = Math.round(y(t)) + 0.5;
    svgEl.append(s("line", { class: t === 0 ? "baseline" : "grid", x1: m.l, x2: W - m.r, y1: ly, y2: ly }));
    svgEl.append(s("text", { x: m.l - 8, y: y(t) + 4, "text-anchor": "end" }, fmtN(t)));
  }
  const every = Math.ceil(daily.length / Math.max(2, Math.floor(iw / 64)));
  daily.forEach((d, i) => {
    const cx = m.l + band * i + band / 2;
    if ((daily.length - 1 - i) % every === 0) {
      svgEl.append(s("text", { x: cx, y: H - 6, "text-anchor": "middle" }, dateFmt.format(parseDay(d.day))));
    }
    const g = s("g", { class: "col" });
    const x = cx - bw / 2;
    const segs = LAYERS.map((l) => [l.kind, d[l.kind]]).filter(([, v]) => v > 0);
    let base = 0;
    segs.forEach(([k, v], j) => {
      const top = j === segs.length - 1;
      const y0 = y(base + v);
      let hgt = y(base) - y0;
      if (j > 0) hgt -= GAP; // surface gap between stacked segments
      if (hgt > 0.5) {
        g.append(top ? s("path", { class: `seg m-${k}`, d: topRounded(x, y0, bw, hgt, 4) })
                     : s("rect", { class: `seg m-${k}`, x, y: y0, width: bw, height: hgt }));
      }
      base += v;
    });
    const hit = s("rect", { class: "hit", x: m.l + band * i, y: m.t, width: band, height: ih, tabindex: 0,
      "aria-label": `${d.day}: ` + LAYERS.map((l) => `${d[l.kind]} ${l.label}`).join(", ") });
    const show = (ev) => {
      g.classList.add("hover");
      const r = hit.getBoundingClientRect();
      const px = ev.clientX ?? r.left + r.width / 2, py = ev.clientY ?? r.top + 20;
      tip.show(px, py, dateFmt.format(parseDay(d.day)), [
        ...LAYERS.slice().reverse().map((l) => ({ key: l.kind, value: nf.format(d[l.kind]), label: l.label })),
        { key: null, value: nf.format(dayTotal(d)), label: "total" },
      ]);
    };
    const hide = () => { g.classList.remove("hover"); tip.hide(); };
    hit.addEventListener("pointermove", show);
    hit.addEventListener("pointerleave", hide);
    hit.addEventListener("focus", show);
    hit.addEventListener("blur", hide);
    g.append(hit);
    svgEl.append(g);
  });
  host.replaceChildren(svgEl);
}

// Horizontal bars, one per row {label, count, kind}; kind (a layer kind) colors the bar. Clicking one calls onPick.
function barList(host, rows, onPick, emptyText) {
  if (!rows.length) { host.replaceChildren(h("div", { class: "empty", text: emptyText })); return; }
  const W = host.clientWidth || 300, row = 26, H = rows.length * row;
  const labelW = Math.min(170, W * 0.45), valW = 44;
  const iw = W - labelW - valW;
  const max = Math.max(...rows.map((r) => r.count));
  const svgEl = s("svg", { class: "chart", width: W, height: H, viewBox: `0 0 ${W} ${H}` });
  rows.forEach((r, i) => {
    const y = i * row;
    const bw = Math.max(2, (r.count / max) * iw);
    const label = r.label.length > 24 ? r.label.slice(0, 23) + "…" : r.label;
    const g = s("g", { class: "bar-row", tabindex: 0, role: "link", "aria-label": `${r.label}: ${r.count}` },
      s("rect", { class: "hit", x: 0, y, width: W, height: row }),
      s("text", { class: "bar-label", x: labelW - 10, y: y + row / 2 + 4, "text-anchor": "end" }, label),
      // horizontal bar: rounded at the data end (right), square at the baseline (left)
      s("path", { class: "bar" + (r.kind ? " m-" + r.kind : ""), d: rightRounded(labelW, y + 6, bw, row - 12, 4) }),
      s("text", { class: "bar-value", x: labelW + bw + 6, y: y + row / 2 + 4 }, nf.format(r.count)));
    const go = () => onPick(r);
    g.addEventListener("click", go);
    g.addEventListener("keydown", (e) => { if (e.key === "Enter") go(); });
    svgEl.append(g);
  });
  host.replaceChildren(svgEl);
}

function tagBars(host, tags, onTag) {
  barList(host, tags.map((t) => ({ label: t.tag, count: t.count })), (r) => onTag(r.label), "No tags yet");
}

// ------------------------------------------------------------------ graph --
// Bipartite force layout: tags are hubs, memories are leaves linked to each of their tags, colored by layer.
// data is {memories: [{id, layer, scope, tags, snippet, created_at}], tags: [{tag, count}]}; clicking a memory
// calls on.memory(m), clicking a tag on.tag(tag).
function forceGraph(canvas, data, on) {
  const ctx = canvas.getContext("2d");
  const colors = {
    org: cssVar("--l-org"), user: cssVar("--l-user"), workspace: cssVar("--l-ws"), "user@workspace": cssVar("--l-uws"),
    hub: cssVar("--hub"),
    surface: cssVar("--surface"), ink: cssVar("--ink"), ink2: cssVar("--ink-2"), edge: cssVar("--axis"),
    muted: cssVar("--muted"),
  };

  // Nodes
  const nodes = [], links = [];
  const hubIndex = new Map();
  const addHub = (tag, count, untagged) => {
    hubIndex.set(tag, nodes.length);
    nodes.push({ kind: "hub", tag, count, untagged, r: 6 + Math.sqrt(count) * 2.2, x: 0, y: 0, vx: 0, vy: 0, deg: 0 });
  };
  data.tags.sort((a, b) => b.count - a.count).forEach((t) => addHub(t.tag, t.count, false));
  const untagged = data.memories.filter((m) => !m.tags.length).length;
  if (untagged) addHub("untagged", untagged, true);

  nodes.forEach((n, i) => { // hubs on a phyllotaxis spiral: big tags near the middle
    const a = i * 2.39996, rad = 70 * Math.sqrt(i + 0.5);
    n.x = Math.cos(a) * rad; n.y = Math.sin(a) * rad;
  });
  for (const m of data.memories) {
    const idx = nodes.length;
    const tagIdx = m.tags.length ? m.tags.map((t) => hubIndex.get(t)) : [hubIndex.get("untagged")];
    const home = nodes[tagIdx[0]];
    const jitter = () => (Math.random() - 0.5) * 30;
    nodes.push({ kind: "mem", m, r: 4.5, x: home.x + jitter(), y: home.y + jitter(), vx: 0, vy: 0,
      deg: tagIdx.length });
    for (const t of tagIdx) { links.push([idx, t]); nodes[t].deg++; }
  }
  const neighbors = nodes.map(() => new Set());
  for (const [a, b] of links) { neighbors[a].add(b); neighbors[b].add(a); }

  // View transform
  let scale = 1, tx = 0, ty = 0, W = 0, H = 0, dpr = 1;
  let hover = -1, alpha = 1, raf = 0, fitted = false;

  function resize() {
    const r = canvas.getBoundingClientRect();
    dpr = devicePixelRatio || 1;
    W = r.width; H = r.height;
    canvas.width = Math.round(W * dpr); canvas.height = Math.round(H * dpr);
    if (!fitted) { tx = W / 2; ty = H / 2; }
    kick(0.05);
  }

  function tick() {
    const n = nodes.length;
    // Repulsion (O(n²), fine at ≤ ~700 nodes)
    for (let i = 0; i < n; i++) {
      const a = nodes[i];
      for (let j = i + 1; j < n; j++) {
        const b = nodes[j];
        let dx = b.x - a.x, dy = b.y - a.y;
        let d2 = dx * dx + dy * dy;
        if (d2 < 0.01) { dx = Math.random() - 0.5; dy = Math.random() - 0.5; d2 = 0.25; }
        if (d2 > 160000) continue;
        const hubs = (a.kind === "hub") + (b.kind === "hub");
        const charge = hubs === 2 ? 500 : hubs === 1 ? 90 : 20;
        const d = Math.sqrt(d2);
        let f = (charge / d2) * alpha;
        const minD = a.r + b.r + 5; // collision: dots never overlap
        if (d < minD) f += (minD - d) * 0.25;
        const fx = (dx / d) * f, fy = (dy / d) * f;
        a.vx -= fx; a.vy -= fy; b.vx += fx; b.vy += fy;
      }
    }
    // Springs
    for (const [ia, ib] of links) {
      const a = nodes[ia], b = nodes[ib];
      const dx = b.x - a.x, dy = b.y - a.y;
      const d = Math.sqrt(dx * dx + dy * dy) || 1;
      const rest = 18 + b.r;
      const k = (0.25 / a.deg) * Math.max(alpha, 0.2);
      const f = (d - rest) * k;
      const fx = (dx / d) * f, fy = (dy / d) * f;
      a.vx += fx; a.vy += fy;
      b.vx -= fx * 0.35; b.vy -= fy * 0.35; // hubs drift toward their memories
    }
    // Gravity + integrate
    for (const p of nodes) {
      p.vx -= p.x * 0.004 * alpha; p.vy -= p.y * 0.004 * alpha;
      p.vx *= 0.55; p.vy *= 0.55;
      p.x += p.vx; p.y += p.vy;
    }
    alpha = Math.max(0, alpha * 0.985 - 0.0005);
  }

  function fit() {
    let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
    for (const p of nodes) {
      x0 = Math.min(x0, p.x - p.r); y0 = Math.min(y0, p.y - p.r);
      x1 = Math.max(x1, p.x + p.r); y1 = Math.max(y1, p.y + p.r);
    }
    const pad = 60;
    scale = Math.min(2, (W - pad * 2) / (x1 - x0 || 1), (H - pad * 2) / (y1 - y0 || 1));
    tx = W / 2 - ((x0 + x1) / 2) * scale; ty = H / 2 - ((y0 + y1) / 2) * scale;
  }

  function draw() {
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, W, H);
    ctx.setTransform(dpr * scale, 0, 0, dpr * scale, dpr * tx, dpr * ty);
    const focus = hover >= 0 ? neighbors[hover] : null;
    const dim = (i) => focus && i !== hover && !focus.has(i);

    // Edges
    ctx.lineWidth = 1 / scale;
    for (const [a, b] of links) {
      const on = focus && (a === hover || b === hover);
      ctx.strokeStyle = colors.edge;
      ctx.globalAlpha = focus ? (on ? 0.9 : 0.06) : 0.5;
      ctx.beginPath(); ctx.moveTo(nodes[a].x, nodes[a].y); ctx.lineTo(nodes[b].x, nodes[b].y); ctx.stroke();
    }
    // Memories, then hubs on top
    for (let pass = 0; pass < 2; pass++) {
      nodes.forEach((p, i) => {
        if ((pass === 0) !== (p.kind === "mem")) return;
        ctx.globalAlpha = dim(i) ? 0.15 : 1;
        ctx.beginPath(); ctx.arc(p.x, p.y, p.r + 2, 0, Math.PI * 2); // 2px surface ring
        ctx.fillStyle = colors.surface; ctx.fill();
        ctx.beginPath(); ctx.arc(p.x, p.y, p.r, 0, Math.PI * 2);
        if (p.kind === "mem") {
          ctx.fillStyle = colors[p.m.layer] || colors.org; ctx.fill();
        } else {
          ctx.fillStyle = colors.surface; ctx.fill();
          ctx.lineWidth = i === hover ? 3 : 2; ctx.strokeStyle = colors.hub;
          if (p.untagged) ctx.setLineDash([3, 3]);
          ctx.stroke(); ctx.setLineDash([]);
        }
      });
    }
    // Hub labels (screen-space font size)
    ctx.textAlign = "center"; ctx.textBaseline = "top";
    const fs = 12 / scale;
    ctx.font = `${fs}px system-ui, -apple-system, sans-serif`;
    nodes.forEach((p, i) => {
      if (p.kind !== "hub") return;
      const show = i === hover || (focus && focus.has(i)) ||
        (!focus && (p.count >= 2 || nodes.length < 80 || scale > 1.4));
      if (!show) return;
      ctx.globalAlpha = dim(i) ? 0.2 : 1;
      ctx.fillStyle = p.untagged ? colors.muted : colors.ink2;
      ctx.fillText(p.untagged ? "untagged" : p.tag, p.x, p.y + p.r + 4 / scale);
    });
    ctx.globalAlpha = 1;
  }

  function frame() {
    if (alpha > 0.001) {
      for (let k = 0; k < 2; k++) tick();
      if (!fitted || alpha > 0.3) fit();
      if (alpha < 0.3) fitted = true;
    }
    draw();
    raf = alpha > 0.001 ? requestAnimationFrame(frame) : 0;
  }
  function kick(a) { alpha = Math.max(alpha, a); if (!raf) raf = requestAnimationFrame(frame); }
  function redraw() { if (!raf) raf = requestAnimationFrame(() => { raf = 0; draw(); }); }

  // Interaction
  const toWorld = (cx, cy) => {
    const r = canvas.getBoundingClientRect();
    return [(cx - r.left - tx) / scale, (cy - r.top - ty) / scale];
  };
  function pick(cx, cy) {
    const [x, y] = toWorld(cx, cy);
    let best = -1, bestD = Infinity;
    nodes.forEach((p, i) => {
      const d = Math.hypot(p.x - x, p.y - y) - p.r;
      const reach = 12 / scale; // ≥ 24px hit target in screen space
      if (d < reach && d < bestD) { best = i; bestD = d; }
    });
    return best;
  }
  let drag = null;
  canvas.addEventListener("pointerdown", (e) => {
    drag = { x: e.clientX, y: e.clientY, tx, ty, moved: false };
    canvas.setPointerCapture(e.pointerId);
  });
  canvas.addEventListener("pointermove", (e) => {
    if (drag) {
      const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
      if (Math.abs(dx) + Math.abs(dy) > 3) { drag.moved = true; canvas.classList.add("dragging"); fitted = true; }
      if (drag.moved) { tx = drag.tx + dx; ty = drag.ty + dy; tip.hide(); redraw(); return; }
    }
    const i = pick(e.clientX, e.clientY);
    if (i !== hover) { hover = i; redraw(); }
    if (i < 0) { tip.hide(); canvas.style.cursor = ""; return; }
    canvas.style.cursor = "pointer";
    const p = nodes[i];
    if (p.kind === "hub") {
      tip.show(e.clientX, e.clientY, p.untagged ? "Untagged" : "Tag", [{ key: null, value: nf.format(p.count),
        label: p.untagged ? "memories without tags" : `memories tagged “${p.tag}”` }]);
    } else {
      const m = p.m;
      tip.show(e.clientX, e.clientY, `${m.scope} · ${ago(m.created_at)}`,
        [{ key: layerOf(m.layer).kind, value: "",
          label: layerOf(m.layer).label + (m.tags.length ? " · " + m.tags.join(", ") : "") }],
        m.snippet + (m.snippet.length >= 160 ? "…" : ""));
    }
  });
  canvas.addEventListener("pointerup", (e) => {
    const wasDrag = drag && drag.moved;
    drag = null; canvas.classList.remove("dragging");
    if (wasDrag) return;
    const i = pick(e.clientX, e.clientY);
    if (i < 0) return;
    const p = nodes[i];
    tip.hide();
    if (p.kind === "mem") on.memory(p.m);
    else if (!p.untagged) on.tag(p.tag);
  });
  canvas.addEventListener("pointerleave", () => { hover = -1; tip.hide(); redraw(); });
  canvas.addEventListener("wheel", (e) => {
    e.preventDefault();
    fitted = true;
    const r = canvas.getBoundingClientRect();
    const mx = e.clientX - r.left, my = e.clientY - r.top;
    const k = Math.exp(-e.deltaY * 0.0015);
    const ns = Math.min(6, Math.max(0.15, scale * k));
    tx = mx - ((mx - tx) * ns) / scale; ty = my - ((my - ty) * ns) / scale; scale = ns;
    redraw();
  }, { passive: false });

  const ro = new ResizeObserver(() => resize());
  ro.observe(canvas);
  resize();
  kick(1);
  return () => { ro.disconnect(); cancelAnimationFrame(raf); raf = 0; tip.hide(); };
}
