// ginkgo admin UI. No framework, no build step, no third-party code.
// SECURITY: memory content, tags, metadata and names are written by agents.
// Everything here builds DOM with createElement/textContent; never innerHTML.
"use strict";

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

// Tooltip: rows = [{key: "private"|"public"|null, value, label}] or a text node.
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
async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    credentials: "same-origin",
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (res.status === 401 && !path.endsWith("/login")) { showLogin(); throw new Unauthorized(); }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  return data;
}
const qs = (o) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== "" && v != null && v !== false) p.set(k, v);
  const str = p.toString();
  return str ? "?" + str : "";
};

// ------------------------------------------------------------------ state --
const state = {
  space: localStorage.getItem("ginkgo.space") || "",
  days: 30,
  spaces: [],
  agents: [],
  mem: { q: "", visibility: "", agent: "", tag: "" },
  graph: { visibility: "", agent: "", n: 300 },
};

async function loadDirectory() {
  const [sp, ag] = await Promise.all([api("GET", "/admin/api/spaces"), api("GET", "/admin/api/agents")]);
  state.spaces = sp.spaces;
  state.agents = ag.agents;
  if (state.space && !state.spaces.some((x) => x.id === state.space)) state.space = "";
  const sel = $("#space-filter");
  sel.replaceChildren(h("option", { value: "", text: "All spaces" }),
    ...state.spaces.map((x) => h("option", { value: x.id, text: x.name })));
  sel.value = state.space;
}
const agentsInScope = () => state.agents.filter((a) => !state.space || a.space_id === state.space);

// ----------------------------------------------------------------- shell ---
function showLogin() {
  $("#app").hidden = true;
  $("#login").hidden = false;
  $("#token").focus();
}

async function start() {
  try {
    const sess = await api("GET", "/admin/api/session");
    $("#version").textContent = sess.version;
  } catch (e) {
    if (e instanceof Unauthorized) return;
    throw e;
  }
  $("#login").hidden = true;
  $("#app").hidden = false;
  await loadDirectory();
  route();
}

$("#login-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const btn = ev.target.querySelector("button");
  btn.disabled = true;
  $("#login-error").textContent = "";
  try {
    await api("POST", "/admin/login", { token: $("#token").value });
    $("#token").value = "";
    await start();
  } catch (e) {
    $("#login-error").textContent = e.message;
  } finally {
    btn.disabled = false;
  }
});

$("#logout").addEventListener("click", async () => {
  await api("POST", "/admin/logout").catch(() => {});
  showLogin();
});

$("#space-filter").addEventListener("change", (ev) => {
  state.space = ev.target.value;
  localStorage.setItem("ginkgo.space", state.space);
  state.mem.agent = state.graph.agent = "";
  route();
});

const views = { overview, memories, graph, agents, spaces };
const titles = { overview: "Overview", memories: "Memories", graph: "Memory graph", agents: "Agents", spaces: "Spaces" };
let teardown = null;

function route() {
  const [path, query] = location.hash.slice(2).split("?");
  const name = views[path] ? path : "overview";
  if (name === "memories" && query) {
    const p = new URLSearchParams(query);
    if (p.has("tag")) state.mem.tag = p.get("tag");
  }
  document.querySelectorAll(".sidebar nav a").forEach((a) => a.classList.toggle("active", a.dataset.view === name));
  $("#view-title").textContent = titles[name];
  if (teardown) { teardown(); teardown = null; }
  tip.hide();
  const view = $("#view");
  view.classList.add("loading");
  views[name](view)
    .catch((e) => { if (!(e instanceof Unauthorized)) view.replaceChildren(h("div", { class: "card error", text: e.message })); })
    .finally(() => view.classList.remove("loading"));
}
addEventListener("hashchange", route);
addEventListener("keydown", (e) => { if (e.key === "Escape") { closeDrawer(); closeModal(); } });

// --------------------------------------------------------------- overview --
async function overview(view) {
  const st = await api("GET", "/admin/api/stats" + qs({ space: state.space, days: state.days }));
  const pct = st.memories ? Math.round((st.public / st.memories) * 100) : 0;

  const range = h("select", { "aria-label": "Date range", onchange: (e) => { state.days = +e.target.value; route(); } },
    [7, 30, 90].map((d) => h("option", { value: d, text: `Last ${d} days`, selected: d === state.days })));

  const tile = (label, value, sub, hero) =>
    h("div", { class: "tile" + (hero ? " hero" : "") },
      h("div", { class: "label", text: label }), h("div", { class: "value", text: fmtN(value) }),
      sub ? h("div", { class: "sub", text: sub }) : null);

  const dailyCard = h("div", { class: "card" },
    h("div", { class: "card-head" },
      h("div", {}, h("h2", { text: "Memories written per day" }),
        h("p", { class: "muted small", text: `Last ${state.days} days, by segment` })),
      h("div", { class: "legend" },
        h("span", {}, h("i", { class: "key k-private" }), "Private"),
        h("span", {}, h("i", { class: "key k-public" }), "Public"))),
    h("div", { class: "chart-host" }),
    dailyTable(st.daily));

  const tagsCard = h("div", { class: "card" },
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "Segments" }))),
    h("div", { class: "split" },
      segbar([[st.private, "private"], [st.public, "public"]]),
      h("div", { class: "legend" },
        h("span", {}, h("i", { class: "key k-private" }), h("b", { text: nf.format(st.private) }), " private"),
        h("span", {}, h("i", { class: "key k-public" }), h("b", { text: nf.format(st.public) }), ` public (${pct}%)`))),
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "Top tags" }),
      h("p", { class: "muted small", text: "Click a tag to browse its memories" }))),
    h("div", { class: "tags-host" }));

  view.replaceChildren(
    h("div", { class: "filters" }, range),
    h("div", { class: "tiles" },
      tile("Memories", st.memories, `${nf.format(st.last_24h)} in the last 24 h`, true),
      tile("Private", st.private, "visible to their author"),
      tile("Public", st.public, "shared within a space"),
      tile("Active agents", st.agents_active, st.agents_revoked ? `${st.agents_revoked} revoked` : null),
      state.space ? null : tile("Spaces", st.spaces)),
    h("div", { class: "grid-2" }, dailyCard, tagsCard));

  const draw = () => {
    columnChart($(".chart-host", dailyCard), st.daily);
    tagBars($(".tags-host", tagsCard), st.top_tags);
  };
  draw();
  const ro = new ResizeObserver(debounce(draw, 60));
  ro.observe(dailyCard);
  teardown = () => ro.disconnect();
}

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

function dailyTable(daily) {
  return h("details", { class: "table-view" }, h("summary", { text: "Show as table" }),
    h("table", {},
      h("thead", {}, h("tr", {}, h("th", { text: "Day" }), h("th", { class: "num", text: "Private" }),
        h("th", { class: "num", text: "Public" }), h("th", { class: "num", text: "Total" }))),
      h("tbody", {}, daily.slice().reverse().map((d) => h("tr", {},
        h("td", { text: dateFmt.format(parseDay(d.day)) }), h("td", { class: "num", text: d.private }),
        h("td", { class: "num", text: d.public }), h("td", { class: "num", text: d.private + d.public }))))));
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

function columnChart(host, daily) {
  const W = host.clientWidth || 600, H = 240;
  const m = { l: 34, r: 6, t: 10, b: 24 };
  const iw = W - m.l - m.r, ih = H - m.t - m.b;
  const totals = daily.map((d) => d.private + d.public);
  const ticks = niceTicks(Math.max(...totals, 1));
  const ymax = ticks[ticks.length - 1];
  const y = (v) => m.t + ih - (v / ymax) * ih;
  const band = iw / daily.length;
  const bw = Math.max(2, Math.min(24, band * 0.68));
  const GAP = 2;

  const svgEl = s("svg", { class: "chart", width: W, height: H, viewBox: `0 0 ${W} ${H}`, role: "img",
    "aria-label": `Memories per day; total ${totals.reduce((a, b) => a + b, 0)}` });
  for (const t of ticks) {
    svgEl.append(s("line", { class: t === 0 ? "baseline" : "grid", x1: m.l, x2: W - m.r, y1: Math.round(y(t)) + 0.5, y2: Math.round(y(t)) + 0.5 }));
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
    const segs = [["private", d.private], ["public", d.public]].filter(([, v]) => v > 0);
    let base = 0;
    segs.forEach(([k, v], j) => {
      const top = j === segs.length - 1;
      let y0 = y(base + v), hgt = y(base) - y0;
      if (j > 0) hgt -= GAP; // surface gap between stacked segments
      if (hgt > 0.5) {
        g.append(top ? s("path", { class: `seg m-${k}`, d: topRounded(x, y0, bw, hgt, 4) })
                     : s("rect", { class: `seg m-${k}`, x, y: y0, width: bw, height: hgt }));
      }
      base += v;
    });
    const hit = s("rect", { class: "hit", x: m.l + band * i, y: m.t, width: band, height: ih, tabindex: 0,
      "aria-label": `${d.day}: ${d.private} private, ${d.public} public` });
    const show = (ev) => {
      g.classList.add("hover");
      const r = hit.getBoundingClientRect();
      const px = ev.clientX ?? r.left + r.width / 2, py = ev.clientY ?? r.top + 20;
      tip.show(px, py, dateFmt.format(parseDay(d.day)), [
        { key: "public", value: nf.format(d.public), label: "public" },
        { key: "private", value: nf.format(d.private), label: "private" },
        { key: null, value: nf.format(d.private + d.public), label: "total" },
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

function tagBars(host, tags) {
  if (!tags.length) { host.replaceChildren(h("div", { class: "empty", text: "No tags yet" })); return; }
  const W = host.clientWidth || 300, row = 26, H = tags.length * row;
  const labelW = Math.min(130, W * 0.4), valW = 44;
  const iw = W - labelW - valW;
  const max = Math.max(...tags.map((t) => t.count));
  const svgEl = s("svg", { class: "chart", width: W, height: H, viewBox: `0 0 ${W} ${H}` });
  tags.forEach((t, i) => {
    const y = i * row;
    const bw = Math.max(2, (t.count / max) * iw);
    const label = t.tag.length > 18 ? t.tag.slice(0, 17) + "…" : t.tag;
    const g = s("g", { class: "bar-row", tabindex: 0, role: "link", "aria-label": `${t.tag}: ${t.count}` },
      s("rect", { class: "hit", x: 0, y, width: W, height: row }),
      s("text", { class: "bar-label", x: labelW - 10, y: y + row / 2 + 4, "text-anchor": "end" }, label),
      // horizontal bar: rounded at the data end (right), square at the baseline (left)
      s("path", { class: "bar", d: `M${labelW},${y + 6}H${labelW + bw - 4}Q${labelW + bw},${y + 6} ${labelW + bw},${y + 10}V${y + row - 10}Q${labelW + bw},${y + row - 6} ${labelW + bw - 4},${y + row - 6}H${labelW}Z` }),
      s("text", { class: "bar-value", x: labelW + bw + 6, y: y + row / 2 + 4 }, nf.format(t.count)));
    const go = () => { state.mem = { q: "", visibility: "", agent: "", tag: t.tag }; goMemories(); };
    g.addEventListener("click", go);
    g.addEventListener("keydown", (e) => { if (e.key === "Enter") go(); });
    svgEl.append(g);
  });
  host.replaceChildren(svgEl);
}

// --------------------------------------------------------------- memories --
async function memories(view) {
  const f = state.mem;
  const search = h("input", { type: "search", placeholder: "Search memories…", value: f.q, "aria-label": "Search" });
  const vis = h("select", { "aria-label": "Segment" },
    [["", "All segments"], ["private", "Private"], ["public", "Public"]].map(([v, l]) => h("option", { value: v, text: l, selected: f.visibility === v })));
  const agentSel = h("select", { "aria-label": "Agent" }, h("option", { value: "", text: "All agents" }),
    agentsInScope().map((a) => h("option", { value: a.id, text: `${a.name} · ${a.space}`, selected: f.agent === a.id })));
  const tag = h("input", { type: "text", placeholder: "Tag", value: f.tag, "aria-label": "Tag", size: 12 });
  const list = h("div", { class: "mem-list" });
  const more = h("div", { class: "more" });
  const count = h("span", { class: "muted small" });

  let cursor = "";
  async function load(reset) {
    if (reset) cursor = "";
    const data = await api("GET", "/admin/api/memories" + qs({
      space: state.space, q: f.q, visibility: f.visibility, agent: f.agent, tag: f.tag, limit: 50, before: f.q ? "" : cursor }));
    if (reset) list.replaceChildren();
    for (const m of data.memories) list.append(memRow(m, () => load(true)));
    if (!list.children.length) list.append(h("div", { class: "empty", text: "No memories match" }));
    count.textContent = `${list.querySelectorAll(".mem").length} shown`;
    cursor = data.memories.length ? data.memories[data.memories.length - 1].id : "";
    more.replaceChildren(!f.q && data.memories.length === 50
      ? h("button", { class: "btn", text: "Load more", onclick: () => load(false) }) : "");
  }
  const reload = () => { view.classList.add("loading"); load(true).finally(() => view.classList.remove("loading")); };
  search.addEventListener("input", debounce(() => { f.q = search.value.trim(); reload(); }, 220));
  vis.addEventListener("change", () => { f.visibility = vis.value; reload(); });
  agentSel.addEventListener("change", () => { f.agent = agentSel.value; reload(); });
  tag.addEventListener("input", debounce(() => { f.tag = tag.value.trim(); reload(); }, 300));

  view.replaceChildren(h("div", { class: "filters" }, search, vis, agentSel, tag, count),
    h("div", { class: "card" }, list, more));
  await load(true);
}

function memRow(m, onChange) {
  const tags = m.tags.map((t) => h("span", { class: "chip", text: t, onclick: (e) => {
    e.stopPropagation(); state.mem.tag = t; goMemories(); } }));
  return h("div", { class: "mem", tabindex: 0, onclick: () => openDrawer(m, onChange),
    onkeydown: (e) => { if (e.key === "Enter") openDrawer(m, onChange); } },
    h("div", { class: "mem-text", text: m.content }),
    h("div", { class: "mem-time", title: dateTimeFmt.format(new Date(m.created_at)), text: ago(m.created_at) }),
    h("div", { class: "mem-meta" },
      h("span", { class: `badge ${m.visibility}`, text: m.visibility }),
      h("span", { text: `${m.agent_name} · ${m.space_name}` }), tags));
}

function goMemories() {
  if (location.hash === "#/memories") route(); else location.hash = "#/memories";
}

// ----------------------------------------------------------------- drawer --
function closeDrawer() { $("#drawer").hidden = true; $("#drawer-scrim").hidden = true; }
$("#drawer-scrim").addEventListener("click", closeDrawer);

async function openDrawerById(id, onChange) {
  const data = await api("GET", "/admin/api/memories/" + encodeURIComponent(id));
  openDrawer(data, onChange);
}

function openDrawer(m, onChange) {
  const d = $("#drawer");
  const content = h("textarea", { "aria-label": "Content" });
  content.value = m.content;
  const vis = h("select", {}, ["private", "public"].map((v) => h("option", { value: v, text: v, selected: m.visibility === v })));
  const tags = h("input", { type: "text", value: m.tags.join(", ") });
  let meta = m.metadata;
  try { meta = JSON.stringify(m.metadata, null, 2); } catch { /* keep raw */ }

  const save = h("button", { class: "btn btn-primary", text: "Save" });
  save.addEventListener("click", async () => {
    save.disabled = true;
    try {
      await api("PATCH", "/admin/api/memories/" + m.id, {
        content: content.value, visibility: vis.value,
        tags: tags.value.split(",").map((t) => t.trim()).filter(Boolean) });
      toast("Memory saved"); closeDrawer(); onChange && onChange();
    } catch (e) { toast(e.message); } finally { save.disabled = false; }
  });
  const del = h("button", { class: "btn btn-danger", text: "Delete" });
  del.addEventListener("click", async () => {
    if (!confirm("Delete this memory permanently? This cannot be undone.")) return;
    try { await api("DELETE", "/admin/api/memories/" + m.id); toast("Memory deleted"); closeDrawer(); onChange && onChange(); }
    catch (e) { toast(e.message); }
  });

  d.replaceChildren(
    h("div", { class: "drawer-head" }, h("h2", { text: "Memory" }),
      h("button", { class: "btn btn-ghost btn-sm", text: "Close", onclick: closeDrawer })),
    h("dl", { class: "kv" },
      h("dt", { text: "Agent" }), h("dd", { text: m.agent_name || "" }),
      h("dt", { text: "Space" }), h("dd", { text: m.space_name || "" }),
      h("dt", { text: "Created" }), h("dd", { text: dateTimeFmt.format(new Date(m.created_at)) }),
      h("dt", { text: "Updated" }), h("dd", { text: dateTimeFmt.format(new Date(m.updated_at)) }),
      h("dt", { text: "ID" }), h("dd", { class: "mono", text: m.id })),
    h("label", { class: "field" }, h("span", { text: "Content" }), content),
    h("label", { class: "field" }, h("span", { text: "Segment" }), vis),
    h("label", { class: "field" }, h("span", { text: "Tags (comma separated)" }), tags),
    h("div", { class: "field" }, h("span", { text: "Metadata" }), h("pre", { class: "json", text: meta })),
    h("div", { class: "actions" }, del, save));
  d.hidden = false;
  $("#drawer-scrim").hidden = false;
  content.focus();
}

// ------------------------------------------------------------------ modal --
function closeModal() { $("#modal").hidden = true; $("#modal-scrim").hidden = true; }
function openModal(...kids) {
  $("#modal").replaceChildren(...kids);
  $("#modal").hidden = false;
  $("#modal-scrim").hidden = false;
}
function copyBtn(text) {
  return h("button", { class: "btn btn-sm", text: "Copy", onclick: async (e) => {
    try { await navigator.clipboard.writeText(text); e.target.textContent = "Copied"; }
    catch { toast("Copy failed; select the text instead"); }
  } });
}

// ----------------------------------------------------------------- agents --
async function agents(view) {
  await loadDirectory();
  const current = state.spaces.find((x) => x.id === state.space);
  const spaceIn = h("input", { type: "text", placeholder: "Space", list: "space-list", required: true, value: current ? current.name : "", "aria-label": "Space" });
  const nameIn = h("input", { type: "text", placeholder: "Agent name", required: true, "aria-label": "Agent name" });
  const form = h("form", { class: "inline-form" },
    h("datalist", { id: "space-list" }, state.spaces.map((x) => h("option", { value: x.name }))),
    spaceIn, nameIn, h("button", { class: "btn btn-primary", type: "submit", text: "Create agent" }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      const res = await api("POST", "/admin/api/agents", { space: spaceIn.value, name: nameIn.value });
      showKey(res.agent, res.key, spaceIn.value);
      nameIn.value = "";
      await agents(view);
    } catch (err) { toast(err.message); }
  });

  const rows = agentsInScope();
  const table = rows.length ? h("table", {},
    h("thead", {}, h("tr", {}, h("th", { text: "Agent" }), h("th", { text: "Space" }),
      h("th", { class: "num", text: "Memories" }), h("th", { text: "Private / public" }),
      h("th", { text: "Created" }), h("th", { text: "Status" }), h("th", {}))),
    h("tbody", {}, rows.map((a) => {
      const revoke = a.revoked_at ? null : h("button", { class: "btn btn-sm btn-danger", text: "Revoke", onclick: async () => {
        if (!confirm(`Revoke ${a.name}'s API key? The agent loses access immediately; its memories stay.`)) return;
        try { await api("POST", `/admin/api/agents/${a.id}/revoke`); toast("Key revoked"); await agents(view); }
        catch (e) { toast(e.message); }
      } });
      return h("tr", {},
        h("td", {}, h("a", { href: "#/memories", text: a.name, onclick: () => { state.mem = { q: "", visibility: "", agent: a.id, tag: "" }; } })),
        h("td", { text: a.space }),
        h("td", { class: "num", text: nf.format(a.memories) }),
        h("td", {}, segbar([[a.memories - a.public, "private"], [a.public, "public"]], "thin")),
        h("td", { class: "muted", text: dateFmt.format(new Date(a.created_at)) }),
        h("td", {}, h("span", { class: "badge " + (a.revoked_at ? "revoked" : "active"), text: a.revoked_at ? "revoked" : "active" })),
        h("td", { class: "num" }, revoke));
    }))) : h("div", { class: "empty", text: "No agents yet. Create one above." });

  view.replaceChildren(
    h("div", { class: "card" }, h("div", { class: "card-head" },
      h("div", {}, h("h2", { text: "New agent" }), h("p", { class: "muted small", text: "Creates the space if it doesn't exist. The API key is shown once." }))), form),
    h("div", { class: "card" }, table));
}

function showKey(agent, key, space) {
  const origin = location.origin;
  const mcp = `claude mcp add --transport http ginkgo ${origin}/mcp --header "Authorization: Bearer ${key}"`;
  openModal(
    h("h2", { text: `API key for ${agent.name}` }),
    h("div", { class: "warn", text: "Copy it now. Only a hash is stored, so it can't be shown again." }),
    h("div", { class: "keybox" }, h("code", { text: key }), copyBtn(key)),
    h("div", { class: "field" }, h("span", { text: "Add to Claude Code (MCP)" }),
      h("div", { class: "keybox" }, h("code", { text: mcp }), copyBtn(mcp))),
    h("p", { class: "muted small", text: `Space: ${space}. Private memories stay with this agent; public ones are shared with every agent in the space.` }),
    h("div", { class: "actions" }, h("span"), h("button", { class: "btn btn-primary", text: "Done", onclick: closeModal })));
}

// ----------------------------------------------------------------- spaces --
async function spaces(view) {
  await loadDirectory();
  const nameIn = h("input", { type: "text", placeholder: "Space name", required: true, "aria-label": "Space name" });
  const form = h("form", { class: "inline-form" }, nameIn, h("button", { class: "btn btn-primary", type: "submit", text: "Create space" }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    try { await api("POST", "/admin/api/spaces", { name: nameIn.value }); toast("Space created"); await spaces(view); }
    catch (err) { toast(err.message); }
  });
  const table = state.spaces.length ? h("table", {},
    h("thead", {}, h("tr", {}, h("th", { text: "Space" }), h("th", { class: "num", text: "Agents" }),
      h("th", { class: "num", text: "Memories" }), h("th", { text: "Private / public" }), h("th", { text: "Created" }))),
    h("tbody", {}, state.spaces.map((x) => h("tr", {},
      h("td", {}, h("a", { href: "#/overview", text: x.name, onclick: () => {
        state.space = x.id; localStorage.setItem("ginkgo.space", x.id); $("#space-filter").value = x.id; } })),
      h("td", { class: "num", text: nf.format(x.agents) }),
      h("td", { class: "num", text: nf.format(x.memories) }),
      h("td", {}, segbar([[x.memories - x.public, "private"], [x.public, "public"]], "thin")),
      h("td", { class: "muted", text: dateFmt.format(new Date(x.created_at)) })))))
    : h("div", { class: "empty", text: "No spaces yet." });
  view.replaceChildren(
    h("div", { class: "card" }, h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "New space" }),
      h("p", { class: "muted small", text: "A space is a group of agents that share public memories." }))), form),
    h("div", { class: "card" }, table));
}

// ------------------------------------------------------------------ graph --
// Bipartite force layout: tags are hubs, memories are leaves linked to each
// of their tags. Memory color = segment (private/public).
async function graph(view) {
  const f = state.graph;
  const vis = h("select", { "aria-label": "Segment" },
    [["", "All segments"], ["private", "Private"], ["public", "Public"]].map(([v, l]) => h("option", { value: v, text: l, selected: f.visibility === v })));
  const agentSel = h("select", { "aria-label": "Agent" }, h("option", { value: "", text: "All agents" }),
    agentsInScope().map((a) => h("option", { value: a.id, text: `${a.name} · ${a.space}`, selected: f.agent === a.id })));
  const nSel = h("select", { "aria-label": "How many" },
    [100, 300, 600].map((n) => h("option", { value: n, text: `Newest ${n}`, selected: f.n === n })));
  vis.onchange = () => { f.visibility = vis.value; route(); };
  agentSel.onchange = () => { f.agent = agentSel.value; route(); };
  nSel.onchange = () => { f.n = +nSel.value; route(); };

  const data = await api("GET", "/admin/api/graph" + qs({ space: state.space, visibility: f.visibility, agent: f.agent, n: f.n }));
  const canvas = h("canvas", { "aria-label": "Memory graph" });
  const nPriv = data.memories.filter((m) => m.visibility === "private").length;
  const overlay = h("div", { class: "graph-overlay legend" },
    h("span", {}, h("i", { class: "key key-dot k-private" }), `Private memory (${nPriv})`),
    h("span", {}, h("i", { class: "key key-dot k-public" }), `Public memory (${data.memories.length - nPriv})`),
    h("span", {}, h("i", { class: "key k-hub" }), `Tag (${data.tags.length})`));
  const wrap = h("div", { class: "card graph-wrap" }, canvas, overlay,
    h("div", { class: "graph-hint", text: "Drag to pan · scroll to zoom · click a memory to open it, a tag to list its memories" }));
  view.replaceChildren(h("div", { class: "filters" }, vis, agentSel, nSel,
    data.truncated ? h("span", { class: "muted small", text: "Showing the newest memories only" }) : null), wrap);

  if (!data.memories.length) {
    wrap.replaceChildren(h("div", { class: "empty", text: "No memories to draw" }));
    return;
  }
  teardown = forceGraph(canvas, data);
}

function forceGraph(canvas, data) {
  const ctx = canvas.getContext("2d");
  const colors = {
    private: cssVar("--private"), public: cssVar("--public"), hub: cssVar("--hub"),
    surface: cssVar("--surface"), ink: cssVar("--ink"), ink2: cssVar("--ink-2"), edge: cssVar("--axis"), muted: cssVar("--muted"),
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
    nodes.push({ kind: "mem", m, r: 4.5, x: home.x + (Math.random() - 0.5) * 30, y: home.y + (Math.random() - 0.5) * 30, vx: 0, vy: 0, deg: tagIdx.length });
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
        const charge = hubs === 2 ? 900 : hubs === 1 ? 120 : 25;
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
      b.vx -= fx * 0.05; b.vy -= fy * 0.05;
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
    for (const p of nodes) { x0 = Math.min(x0, p.x - p.r); y0 = Math.min(y0, p.y - p.r); x1 = Math.max(x1, p.x + p.r); y1 = Math.max(y1, p.y + p.r); }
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
          ctx.fillStyle = colors[p.m.visibility]; ctx.fill();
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
      const show = i === hover || (focus && focus.has(i)) || (!focus && (p.count >= 2 || nodes.length < 80 || scale > 1.4));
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
  const toWorld = (cx, cy) => { const r = canvas.getBoundingClientRect(); return [(cx - r.left - tx) / scale, (cy - r.top - ty) / scale]; };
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
  canvas.addEventListener("pointerdown", (e) => { drag = { x: e.clientX, y: e.clientY, tx, ty, moved: false }; canvas.setPointerCapture(e.pointerId); });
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
      tip.show(e.clientX, e.clientY, p.untagged ? "Untagged" : "Tag", [{ key: null, value: nf.format(p.count), label: p.untagged ? "memories without tags" : `memories tagged “${p.tag}”` }]);
    } else {
      const m = p.m;
      tip.show(e.clientX, e.clientY, `${m.agent_name} · ${m.space_name} · ${ago(m.created_at)}`,
        [{ key: m.visibility, value: "", label: m.visibility + (m.tags.length ? " · " + m.tags.join(", ") : "") }],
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
    if (p.kind === "mem") openDrawerById(p.m.id, () => route()).catch((err) => toast(err.message));
    else if (!p.untagged) { state.mem = { q: "", visibility: "", agent: "", tag: p.tag }; goMemories(); }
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

// ------------------------------------------------------------------- boot --
start().catch((e) => { if (!(e instanceof Unauthorized)) console.error(e); });
